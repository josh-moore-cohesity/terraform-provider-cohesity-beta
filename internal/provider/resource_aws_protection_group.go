package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"terraform-provider-cohesity/internal/client"
)

var (
	_ resource.Resource                   = &awsProtectionGroup{}
	_ resource.ResourceWithImportState    = &awsProtectionGroup{}
	_ resource.ResourceWithValidateConfig = &awsProtectionGroup{}
)

// awsParamKeys maps protection type -> the nested key under awsParams
// (the PowerShell script's $awsParamName table).
var awsParamKeys = map[string]string{
	"kAgent":           "agentProtectionTypeParams",
	"kNative":          "nativeProtectionTypeParams",
	"kSnapshotManager": "snapshotManagerProtectionTypeParams",
}

// The script's standard file-indexing exclusion list, used for new groups.
var awsDefaultIndexExcludes = []any{
	"/$Recycle.Bin", "/Windows", "/Program Files", "/Program Files (x86)", "/ProgramData",
	"/System Volume Information", "/Users/*/AppData", "/Recovery",
	"/var", "/usr", "/sys", "/proc", "/lib", "/grub", "/grub2", "/opt", "/splunk",
}

var tagGroupsType = types.ListType{ElemType: types.Int64Type}

type awsProtectionGroup struct{ c *client.Client }

func NewAWSProtectionGroupResource() resource.Resource { return &awsProtectionGroup{} }

type awsPGModel struct {
	ID                  types.String `tfsdk:"id"`
	Name                types.String `tfsdk:"name"`
	PolicyID            types.String `tfsdk:"policy_id"`
	StorageDomainID     types.Int64  `tfsdk:"storage_domain_id"`
	Description         types.String `tfsdk:"description"`
	IsPaused            types.Bool   `tfsdk:"is_paused"`
	Priority            types.String `tfsdk:"priority"`
	QosPolicy           types.String `tfsdk:"qos_policy"`
	StartHour           types.Int64  `tfsdk:"start_hour"`
	StartMinute         types.Int64  `tfsdk:"start_minute"`
	TimeZone            types.String `tfsdk:"time_zone"`
	SLAFullMinutes      types.Int64  `tfsdk:"sla_full_minutes"`
	SLAIncrMinutes      types.Int64  `tfsdk:"sla_incremental_minutes"`
	EnableIndexing      types.Bool   `tfsdk:"enable_indexing"`
	DeleteSnapshotsOnRM types.Bool   `tfsdk:"delete_snapshots_on_destroy"`
	SourceID            types.Int64  `tfsdk:"source_id"`
	ProtectionType      types.String `tfsdk:"protection_type"`
	VMObjectIDs         types.Set    `tfsdk:"vm_object_ids"`
	IncludeTagIDs       types.List   `tfsdk:"include_tag_ids"`
	ExcludeTagIDs       types.List   `tfsdk:"exclude_tag_ids"`
}

func (m awsPGModel) common() pgCommon {
	c := pgCommon{
		Name: m.Name.ValueString(), PolicyID: m.PolicyID.ValueString(), Description: m.Description.ValueString(),
		Priority: m.Priority.ValueString(), QosPolicy: m.QosPolicy.ValueString(), TimeZone: m.TimeZone.ValueString(),
		IsPaused: m.IsPaused.ValueBool(), StartHour: m.StartHour.ValueInt64(), StartMinute: m.StartMinute.ValueInt64(),
		SLAFull: m.SLAFullMinutes.ValueInt64(), SLAIncr: m.SLAIncrMinutes.ValueInt64(),
	}
	if !m.StorageDomainID.IsNull() {
		v := m.StorageDomainID.ValueInt64()
		c.StorageDomainID = &v
	}
	return c
}

func (r *awsProtectionGroup) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_aws_protection_group"
}

func (r *awsProtectionGroup) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	attrs := pgCommonAttributes()
	attrs["source_id"] = schema.Int64Attribute{
		Required:      true,
		PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
		Description:   "ID of the registered AWS protection source (`data.cohesity_aws_source`). Cannot be changed.",
	}
	attrs["protection_type"] = schema.StringAttribute{
		Optional: true, Computed: true, Default: stringdefault.StaticString("kNative"),
		PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
		Description:   "`kNative`, `kAgent` or `kSnapshotManager`. Cannot be changed.",
	}
	attrs["vm_object_ids"] = schema.SetAttribute{
		Optional:    true,
		ElementType: types.Int64Type,
		Description: "Object IDs of the EC2 instances to protect (`data.cohesity_aws_vm`). At least one of this or `include_tag_ids` is required.",
	}
	attrs["include_tag_ids"] = schema.ListAttribute{
		Optional:    true,
		ElementType: tagGroupsType,
		Description: "Auto-protect by tag. A list of groups of tag IDs (`data.cohesity_aws_tag`): an instance is protected if it matches ALL tags in ANY one group (AND within a group, OR across groups). e.g. `[[1, 2], [3]]` = (1 AND 2) OR 3.",
	}
	attrs["exclude_tag_ids"] = schema.ListAttribute{
		Optional:    true,
		ElementType: tagGroupsType,
		Description: "Same shape as `include_tag_ids`; instances matching any group are excluded.",
	}
	resp.Schema = schema.Schema{
		Description: "An AWS EC2 protection group (v2 data-protect/protection-groups, environment kAWS). " +
			"The VM list and tag groups are authoritative: anything added to the group outside Terraform is removed on the next apply.",
		Attributes: attrs,
	}
}

func (r *awsProtectionGroup) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

// ValidateConfig fails at plan time (not apply time) when nothing would be protected.
// Skipped while either value is still unknown.
func (r *awsProtectionGroup) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var vms types.Set
	var tags types.List
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("vm_object_ids"), &vms)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("include_tag_ids"), &tags)...)
	if resp.Diagnostics.HasError() || vms.IsUnknown() || tags.IsUnknown() {
		return
	}
	if (vms.IsNull() || len(vms.Elements()) == 0) && (tags.IsNull() || len(tags.Elements()) == 0) {
		resp.Diagnostics.AddAttributeError(path.Root("vm_object_ids"), "Nothing to protect",
			"Set vm_object_ids and/or include_tag_ids.")
	}
}

func (r *awsProtectionGroup) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

func tagGroupsFrom(ctx context.Context, l types.List) ([][]int64, error) {
	var out [][]int64
	if l.IsNull() || l.IsUnknown() {
		return out, nil
	}
	if d := l.ElementsAs(ctx, &out, false); d.HasError() {
		return nil, fmt.Errorf("%v", d)
	}
	return out, nil
}

// tagGroupsToList: empty -> null if the config had none, so no spurious diff.
func tagGroupsToList(ctx context.Context, groups [][]int64, prior types.List) (types.List, error) {
	if len(groups) == 0 && prior.IsNull() {
		return types.ListNull(tagGroupsType), nil
	}
	if groups == nil {
		groups = [][]int64{}
	}
	l, d := types.ListValueFrom(ctx, tagGroupsType, groups)
	if d.HasError() {
		return l, fmt.Errorf("%v", d)
	}
	return l, nil
}

func parseTagGroups(v any) [][]int64 {
	out := [][]int64{}
	for _, g := range asSlice(v) {
		ids := []int64{}
		for _, t := range asSlice(g) {
			if id, ok := asInt64(t); ok {
				ids = append(ids, id)
			}
		}
		out = append(out, ids)
	}
	return out
}

// applyAWS overlays managed fields onto body. sourceName is only used for a
// new group (the script sends it; the cluster fills it in itself on update).
func applyAWS(ctx context.Context, body map[string]any, m awsPGModel, sourceName string, isNew bool) error {
	ptype := m.ProtectionType.ValueString()
	key, ok := awsParamKeys[ptype]
	if !ok {
		return fmt.Errorf("protection_type must be kNative, kAgent or kSnapshotManager, got %q", ptype)
	}
	var vmIDs []int64
	if !m.VMObjectIDs.IsNull() {
		if d := m.VMObjectIDs.ElementsAs(ctx, &vmIDs, false); d.HasError() {
			return fmt.Errorf("reading vm_object_ids: %v", d)
		}
	}
	incl, err := tagGroupsFrom(ctx, m.IncludeTagIDs)
	if err != nil {
		return fmt.Errorf("reading include_tag_ids: %w", err)
	}
	excl, err := tagGroupsFrom(ctx, m.ExcludeTagIDs)
	if err != nil {
		return fmt.Errorf("reading exclude_tag_ids: %w", err)
	}
	if len(vmIDs) == 0 && len(incl) == 0 {
		return fmt.Errorf("nothing to protect: set vm_object_ids and/or include_tag_ids")
	}
	for _, g := range append(append([][]int64{}, incl...), excl...) {
		if len(g) == 0 {
			return fmt.Errorf("include_tag_ids / exclude_tag_ids must not contain an empty group")
		}
	}

	overlayCommon(body, "kAWS", m.common())
	if isNew { // fields the script sends on create
		body["isActive"] = true
		body["permissions"] = []any{}
		body["missingEntities"] = nil
	}

	aws := ensureMap(body, "awsParams", map[string]any{})
	aws["protectionType"] = ptype
	p := ensureMap(aws, key, map[string]any{"excludeObjectIds": nil})
	p["objects"] = mergeObjects(asSlice(p["objects"]), vmIDs)
	p["sourceId"] = m.SourceID.ValueInt64()
	if isNew && sourceName != "" {
		p["sourceName"] = sourceName
	}
	setTags := func(k string, groups [][]int64) {
		if len(groups) > 0 {
			p[k] = groups
		} else if _, present := p[k]; present {
			p[k] = nil // null, as the script/HCL sent when there are none
		}
	}
	setTags("vmTagIds", incl)
	setTags("excludeVmTagIds", excl)

	idx := ensureMap(p, "indexingPolicy", map[string]any{"includePaths": []any{"/"}, "excludePaths": awsDefaultIndexExcludes})
	idx["enableIndexing"] = m.EnableIndexing.ValueBool()
	return nil
}

func (r *awsProtectionGroup) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan awsPGModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := sourceNameByID(ctx, r.c, "kAWS", plan.SourceID.ValueInt64())
	body := map[string]any{}
	if err := applyAWS(ctx, body, plan, name, true); err != nil {
		resp.Diagnostics.AddError("Building request failed", err.Error())
		return
	}
	var out map[string]any
	if err := r.c.Do(ctx, "POST", "v2", "data-protect/protection-groups", body, &out); err != nil {
		resp.Diagnostics.AddError("Creating protection group failed", err.Error())
		return
	}
	id := asString(out["id"])
	if id == "" {
		resp.Diagnostics.AddError("Create succeeded but response had no id", fmt.Sprintf("%v", out))
		return
	}
	plan.ID = types.StringValue(id)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *awsProtectionGroup) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var st awsPGModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var g map[string]any
	if err := r.c.Do(ctx, "GET", "v2", "data-protect/protection-groups/"+st.ID.ValueString(), nil, &g); err != nil {
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Reading protection group failed", err.Error())
		return
	}

	importing := st.Name.IsNull()
	c := parseCommon(g)
	st.Name = types.StringValue(c.Name)
	st.PolicyID = types.StringValue(c.PolicyID)
	st.Description = types.StringValue(c.Description)
	st.Priority = types.StringValue(c.Priority)
	st.QosPolicy = types.StringValue(c.QosPolicy)
	st.IsPaused = types.BoolValue(c.IsPaused)
	if c.StorageDomainID != nil && (importing || !st.StorageDomainID.IsNull()) {
		st.StorageDomainID = types.Int64Value(*c.StorageDomainID)
	}
	setInt := func(dst *types.Int64, v *int64) {
		if v != nil {
			*dst = types.Int64Value(*v)
		}
	}
	setInt(&st.StartHour, c.StartHour)
	setInt(&st.StartMinute, c.StartMinute)
	setInt(&st.SLAFullMinutes, c.SLAFull)
	setInt(&st.SLAIncrMinutes, c.SLAIncr)
	if c.TimeZone != "" {
		st.TimeZone = types.StringValue(c.TimeZone)
	}

	ptype := asString(dig(g, "awsParams", "protectionType"))
	if ptype == "" {
		ptype = "kNative"
	}
	st.ProtectionType = types.StringValue(ptype)
	p := dig(g, "awsParams", awsParamKeys[ptype])
	if sid, ok := asInt64(dig(p, "sourceId")); ok {
		st.SourceID = types.Int64Value(sid)
	}
	if b, ok := dig(p, "indexingPolicy", "enableIndexing").(bool); ok {
		st.EnableIndexing = types.BoolValue(b)
	}

	ids := idsOf(asSlice(dig(p, "objects")))
	if len(ids) == 0 && st.VMObjectIDs.IsNull() {
		st.VMObjectIDs = types.SetNull(types.Int64Type)
	} else {
		set, d := types.SetValueFrom(ctx, types.Int64Type, ids)
		resp.Diagnostics.Append(d...)
		st.VMObjectIDs = set
	}
	var err error
	if st.IncludeTagIDs, err = tagGroupsToList(ctx, parseTagGroups(dig(p, "vmTagIds")), st.IncludeTagIDs); err != nil {
		resp.Diagnostics.AddError("Reading include tags failed", err.Error())
	}
	if st.ExcludeTagIDs, err = tagGroupsToList(ctx, parseTagGroups(dig(p, "excludeVmTagIds")), st.ExcludeTagIDs); err != nil {
		resp.Diagnostics.AddError("Reading exclude tags failed", err.Error())
	}
	if st.DeleteSnapshotsOnRM.IsNull() {
		st.DeleteSnapshotsOnRM = types.BoolValue(false)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &st)...)
}

func (r *awsProtectionGroup) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, st awsPGModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var body map[string]any
	if err := r.c.Do(ctx, "GET", "v2", "data-protect/protection-groups/"+st.ID.ValueString(), nil, &body); err != nil {
		resp.Diagnostics.AddError("Reading protection group before update failed", err.Error())
		return
	}
	if err := applyAWS(ctx, body, plan, "", false); err != nil {
		resp.Diagnostics.AddError("Building request failed", err.Error())
		return
	}
	if err := r.c.Do(ctx, "PUT", "v2", "data-protect/protection-groups/"+st.ID.ValueString(), body, nil); err != nil {
		resp.Diagnostics.AddError("Updating protection group failed", err.Error())
		return
	}
	plan.ID = st.ID
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *awsProtectionGroup) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var st awsPGModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ep := fmt.Sprintf("data-protect/protection-groups/%s?deleteSnapshots=%t", st.ID.ValueString(), st.DeleteSnapshotsOnRM.ValueBool())
	if err := r.c.Do(ctx, "DELETE", "v2", ep, nil, nil); err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Deleting protection group failed", err.Error())
	}
}

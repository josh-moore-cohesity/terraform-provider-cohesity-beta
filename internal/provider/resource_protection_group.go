package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"terraform-provider-cohesity/internal/client"
)

var (
	_ resource.Resource                = &protectionGroup{}
	_ resource.ResourceWithImportState = &protectionGroup{}
)

type protectionGroup struct{ c *client.Client }

func NewProtectionGroupResource() resource.Resource { return &protectionGroup{} }

type pgModel struct {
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
	AzureVMObjectIDs    types.Set    `tfsdk:"azure_vm_object_ids"`
	DeleteSnapshotsOnRM types.Bool   `tfsdk:"delete_snapshots_on_destroy"`
}

func (r *protectionGroup) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_protection_group"
}

func (r *protectionGroup) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "An Azure (kNative) VM protection group (v2 data-protect/protection-groups). " +
			"The VM list is authoritative: VMs added to the group outside Terraform are removed on the next apply.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name":      schema.StringAttribute{Required: true},
			"policy_id": schema.StringAttribute{Required: true, Description: "Policy ID, e.g. from `data.cohesity_policy`."},
			"storage_domain_id": schema.Int64Attribute{
				Optional:    true,
				Description: "Storage domain (view box) ID. Omit for CloudArchiveDirect policies -- the cluster rejects the key entirely.",
			},
			"description":             schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("")},
			"is_paused":               schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(false)},
			"priority":                schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("kMedium")},
			"qos_policy":              schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("kBackupHDD")},
			"start_hour":              schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(20)},
			"start_minute":            schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(0)},
			"time_zone":               schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("America/New_York")},
			"sla_full_minutes":        schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(120)},
			"sla_incremental_minutes": schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(60)},
			"enable_indexing":         schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true)},
			"azure_vm_object_ids": schema.SetAttribute{
				Required:    true,
				ElementType: types.Int64Type,
				Description: "Object IDs of the VMs to protect, e.g. from `data.cohesity_azure_vm`.",
			},
			"delete_snapshots_on_destroy": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				Description: "Also delete existing snapshots when the group is destroyed. Default false.",
			},
		},
	}
}

func (r *protectionGroup) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *protectionGroup) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// applyManaged overlays Terraform-managed fields onto body (either a fresh
// map or the group as last returned by the cluster). Fields Terraform doesn't
// manage (advancedConfigs, per-object settings, ...) are left alone -- this is
// the "merge" the HCL example had to do by hand.
func applyManaged(ctx context.Context, body map[string]any, m pgModel) error {
	var ids []int64
	if diags := m.AzureVMObjectIDs.ElementsAs(ctx, &ids, false); diags.HasError() {
		return fmt.Errorf("reading azure_vm_object_ids: %v", diags)
	}

	body["name"] = m.Name.ValueString()
	body["environment"] = "kAzure"
	body["policyId"] = m.PolicyID.ValueString()
	body["isPaused"] = m.IsPaused.ValueBool()
	body["priority"] = m.Priority.ValueString()
	body["description"] = m.Description.ValueString()
	body["qosPolicy"] = m.QosPolicy.ValueString()
	body["startTime"] = map[string]any{
		"hour": m.StartHour.ValueInt64(), "minute": m.StartMinute.ValueInt64(), "timeZone": m.TimeZone.ValueString(),
	}
	body["sla"] = []any{
		map[string]any{"backupRunType": "kFull", "slaMinutes": m.SLAFullMinutes.ValueInt64()},
		map[string]any{"backupRunType": "kIncremental", "slaMinutes": m.SLAIncrMinutes.ValueInt64()},
	}
	if _, ok := body["abortInBlackouts"]; !ok {
		body["abortInBlackouts"] = false
	}
	if _, ok := body["alertPolicy"]; !ok {
		body["alertPolicy"] = map[string]any{"backupRunStatus": []any{"kFailure"}, "alertTargets": []any{}}
	}

	// storageDomainId must be absent (not null) for CloudArchiveDirect.
	if m.StorageDomainID.IsNull() {
		delete(body, "storageDomainId")
	} else {
		body["storageDomainId"] = m.StorageDomainID.ValueInt64()
	}

	az, _ := body["azureParams"].(map[string]any)
	if az == nil {
		az = map[string]any{}
		body["azureParams"] = az
	}
	az["protectionType"] = "kNative"
	native, _ := az["nativeProtectionTypeParams"].(map[string]any)
	if native == nil {
		native = map[string]any{"excludeObjectIds": []any{}, "vmTagIds": []any{}, "excludeVmTagIds": []any{}}
		az["nativeProtectionTypeParams"] = native
	}

	// Keep existing per-object entries whose VM is still wanted; add the rest.
	want := map[int64]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var objs []any
	have := map[int64]bool{}
	for _, o := range asSlice(native["objects"]) {
		if id, ok := asInt64(dig(o, "id")); ok && want[id] {
			objs = append(objs, o)
			have[id] = true
		}
	}
	for _, id := range ids {
		if !have[id] {
			objs = append(objs, map[string]any{"id": id})
		}
	}
	if objs == nil {
		objs = []any{}
	}
	native["objects"] = objs

	idx, _ := native["indexingPolicy"].(map[string]any)
	if idx == nil {
		idx = map[string]any{"includePaths": []any{"/"}, "excludePaths": []any{}}
		native["indexingPolicy"] = idx
	}
	idx["enableIndexing"] = m.EnableIndexing.ValueBool()
	return nil
}

func (r *protectionGroup) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan pgModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body := map[string]any{}
	if err := applyManaged(ctx, body, plan); err != nil {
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

func (r *protectionGroup) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var st pgModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var g map[string]any
	if err := r.c.Do(ctx, "GET", "v2", "data-protect/protection-groups/"+st.ID.ValueString(), nil, &g); err != nil {
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx) // deleted out-of-band -> plan will recreate
			return
		}
		resp.Diagnostics.AddError("Reading protection group failed", err.Error())
		return
	}

	importing := st.Name.IsNull()
	st.Name = types.StringValue(asString(g["name"]))
	st.PolicyID = types.StringValue(asString(g["policyId"]))
	st.Description = types.StringValue(asString(g["description"]))
	st.Priority = types.StringValue(asString(g["priority"]))
	st.QosPolicy = types.StringValue(asString(g["qosPolicy"]))
	if b, ok := g["isPaused"].(bool); ok {
		st.IsPaused = types.BoolValue(b)
	} else {
		st.IsPaused = types.BoolValue(false)
	}
	// The cluster keeps returning a stale storageDomainId after a group moves
	// to a CloudArchiveDirect policy, so only trust it if config already has
	// one (or we're importing).
	if sd, ok := asInt64(g["storageDomainId"]); ok && (importing || !st.StorageDomainID.IsNull()) {
		st.StorageDomainID = types.Int64Value(sd)
	}
	if h, ok := asInt64(dig(g, "startTime", "hour")); ok {
		st.StartHour = types.Int64Value(h)
	}
	if mi, ok := asInt64(dig(g, "startTime", "minute")); ok {
		st.StartMinute = types.Int64Value(mi)
	}
	if tz := asString(dig(g, "startTime", "timeZone")); tz != "" {
		st.TimeZone = types.StringValue(tz)
	}
	for _, s := range asSlice(g["sla"]) {
		mins, ok := asInt64(dig(s, "slaMinutes"))
		if !ok {
			continue
		}
		switch asString(dig(s, "backupRunType")) {
		case "kFull":
			st.SLAFullMinutes = types.Int64Value(mins)
		case "kIncremental":
			st.SLAIncrMinutes = types.Int64Value(mins)
		}
	}

	native := dig(g, "azureParams", "nativeProtectionTypeParams")
	if b, ok := dig(native, "indexingPolicy", "enableIndexing").(bool); ok {
		st.EnableIndexing = types.BoolValue(b)
	}
	ids := []int64{}
	for _, o := range asSlice(dig(native, "objects")) {
		if id, ok := asInt64(dig(o, "id")); ok {
			ids = append(ids, id)
		}
	}
	set, diags := types.SetValueFrom(ctx, types.Int64Type, ids)
	resp.Diagnostics.Append(diags...)
	st.AzureVMObjectIDs = set
	if st.DeleteSnapshotsOnRM.IsNull() {
		st.DeleteSnapshotsOnRM = types.BoolValue(false)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &st)...)
}

func (r *protectionGroup) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, st pgModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// PUT replaces the whole object, so start from what the cluster has now.
	var body map[string]any
	if err := r.c.Do(ctx, "GET", "v2", "data-protect/protection-groups/"+st.ID.ValueString(), nil, &body); err != nil {
		resp.Diagnostics.AddError("Reading protection group before update failed", err.Error())
		return
	}
	if err := applyManaged(ctx, body, plan); err != nil {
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

func (r *protectionGroup) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var st pgModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ep := fmt.Sprintf("data-protect/protection-groups/%s?deleteSnapshots=%t", st.ID.ValueString(), st.DeleteSnapshotsOnRM.ValueBool())
	if err := r.c.Do(ctx, "DELETE", "v2", ep, nil, nil); err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Deleting protection group failed", err.Error())
	}
}

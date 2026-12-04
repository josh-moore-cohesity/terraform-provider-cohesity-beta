package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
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

func (m pgModel) common() pgCommon {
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

func (r *protectionGroup) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_protection_group"
}

func (r *protectionGroup) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	attrs := pgCommonAttributes()
	attrs["azure_vm_object_ids"] = schema.SetAttribute{
		Required:    true,
		ElementType: types.Int64Type,
		Description: "Object IDs of the VMs to protect, e.g. from `data.cohesity_azure_vm`.",
	}
	resp.Schema = schema.Schema{
		Description: "An Azure (kNative) VM protection group (v2 data-protect/protection-groups). " +
			"The VM list is authoritative: VMs added to the group outside Terraform are removed on the next apply. " +
			"For AWS use `cohesity_aws_protection_group`.",
		Attributes: attrs,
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
// manage (advancedConfigs, per-object settings, ...) are left alone.
func applyManaged(ctx context.Context, body map[string]any, m pgModel) error {
	var ids []int64
	if diags := m.AzureVMObjectIDs.ElementsAs(ctx, &ids, false); diags.HasError() {
		return fmt.Errorf("reading azure_vm_object_ids: %v", diags)
	}
	overlayCommon(body, "kAzure", m.common())

	az := ensureMap(body, "azureParams", map[string]any{})
	az["protectionType"] = "kNative"
	native := ensureMap(az, "nativeProtectionTypeParams",
		map[string]any{"excludeObjectIds": []any{}, "vmTagIds": []any{}, "excludeVmTagIds": []any{}})
	native["objects"] = mergeObjects(asSlice(native["objects"]), ids)

	idx := ensureMap(native, "indexingPolicy", map[string]any{"includePaths": []any{"/"}, "excludePaths": []any{}})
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
	c := parseCommon(g)
	st.Name = types.StringValue(c.Name)
	st.PolicyID = types.StringValue(c.PolicyID)
	st.Description = types.StringValue(c.Description)
	st.Priority = types.StringValue(c.Priority)
	st.QosPolicy = types.StringValue(c.QosPolicy)
	st.IsPaused = types.BoolValue(c.IsPaused)
	// The cluster keeps returning a stale storageDomainId after a group moves
	// to a CloudArchiveDirect policy, so only trust it if config already has
	// one (or we're importing).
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

	native := dig(g, "azureParams", "nativeProtectionTypeParams")
	if b, ok := dig(native, "indexingPolicy", "enableIndexing").(bool); ok {
		st.EnableIndexing = types.BoolValue(b)
	}
	set, diags := types.SetValueFrom(ctx, types.Int64Type, idsOf(asSlice(dig(native, "objects"))))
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

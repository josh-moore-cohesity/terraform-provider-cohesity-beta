package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"

	"terraform-provider-cohesity/internal/client"
)

var (
	_ resource.Resource                   = &protectionGroup{}
	_ resource.ResourceWithImportState    = &protectionGroup{}
	_ resource.ResourceWithValidateConfig = &protectionGroup{}
	_ resource.ResourceWithModifyPlan     = &protectionGroup{}
)

// One protection group resource over the v2 /data-protect/protection-groups API (create, get by id, update, delete).
// The API puts the settings every group shares at the top level and the environment-specific ones under
// `<environment>Params`; the schema does the same: `environment` plus `azure_params` or `aws_params`.

var pgEnvironments = append([]string{"kAzure", "kAWS"}, awsWorkloadEnvs...)

const initialVMsDescription = "The VMs / instances a NEW group starts with, used only when the group is created (a protection group cannot exist " +
	"with nothing to protect) and ignored afterwards, so later changes to this list do nothing. Not authoritative: further objects are " +
	"added with `cohesity_protection_group_member`. Use this OR `vm_object_ids`, not both."

type protectionGroup struct{ c *client.Client }

func NewProtectionGroupResource() resource.Resource { return &protectionGroup{} }

type pgModel struct {
	ID                  types.String `tfsdk:"id"`
	Name                types.String `tfsdk:"name"`
	Environment         types.String `tfsdk:"environment"`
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
	AzureParams         types.Object `tfsdk:"azure_params"`
	AWSParams           types.Object `tfsdk:"aws_params"`
	S3Params            types.Object `tfsdk:"s3_params"`
	RedshiftParams      types.Object `tfsdk:"redshift_params"`
	RDSParams           types.Object `tfsdk:"rds_params"`
}

type azureParamsModel struct {
	ProtectionType     types.String `tfsdk:"protection_type"`
	VMObjectIDs        types.Set    `tfsdk:"vm_object_ids"`
	InitialVMObjectIDs types.Set    `tfsdk:"initial_vm_object_ids"`
	ExcludeObjectIDs   types.Set    `tfsdk:"exclude_object_ids"`
}

type awsParamsModel struct {
	SourceID           types.Int64  `tfsdk:"source_id"`
	ProtectionType     types.String `tfsdk:"protection_type"`
	VMObjectIDs        types.Set    `tfsdk:"vm_object_ids"`
	InitialVMObjectIDs types.Set    `tfsdk:"initial_vm_object_ids"`
	IncludeTagIDs      types.List   `tfsdk:"include_tag_ids"`
	ExcludeTagIDs      types.List   `tfsdk:"exclude_tag_ids"`

	ExcludeObjectIDs     types.Set    `tfsdk:"exclude_object_ids"`
	RetentionPolicy      types.String `tfsdk:"retention_policy"`
	CreateAMI            types.Bool   `tfsdk:"create_ami"`
	AMICreationFrequency types.Int64  `tfsdk:"ami_creation_frequency"`
	AppConsistent        types.Bool   `tfsdk:"app_consistent_snapshot"`
}

var azureParamsAttrTypes = map[string]attr.Type{
	"protection_type":       types.StringType,
	"vm_object_ids":         types.SetType{ElemType: types.Int64Type},
	"initial_vm_object_ids": types.SetType{ElemType: types.Int64Type},
	"exclude_object_ids":    types.SetType{ElemType: types.Int64Type},
}

var awsParamsAttrTypes = map[string]attr.Type{
	"source_id":             types.Int64Type,
	"protection_type":       types.StringType,
	"vm_object_ids":         types.SetType{ElemType: types.Int64Type},
	"initial_vm_object_ids": types.SetType{ElemType: types.Int64Type},
	"include_tag_ids":       types.ListType{ElemType: tagGroupsType}, // a list of groups, each a list of tag IDs
	"exclude_tag_ids":       types.ListType{ElemType: tagGroupsType},

	"exclude_object_ids":      types.SetType{ElemType: types.Int64Type},
	"retention_policy":        types.StringType,
	"create_ami":              types.BoolType,
	"ami_creation_frequency":  types.Int64Type,
	"app_consistent_snapshot": types.BoolType,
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
	attrs["environment"] = schema.StringAttribute{
		Required:      true,
		PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
		Description: "What the group protects: `kAzure` (Azure VMs; set `azure_params`), `kAWS` (EC2 instances; set `aws_params`), `kAwsS3` (S3 buckets; set `s3_params`), " +
			"`kAWSRedshift` (Redshift clusters; set `redshift_params`) or `kRDSSnapshotManager`, `kRDSPostgresSnapshotManager`, `kAWSMySQL` (RDS databases; set `rds_params`). Cannot be changed.",
	}
	attrs["azure_params"] = schema.SingleNestedAttribute{
		Optional:    true,
		Description: "Azure VM settings (`kNative` or `kSnapshotManager` protection, see `protection_type`). Required when `environment = \"kAzure\"`, not allowed otherwise.",
		Attributes: map[string]schema.Attribute{
			"protection_type": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString("kNative"),
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Description: "`kNative` (default) or `kSnapshotManager`. The API defines more Azure types (kAgent, SQL, blob, Cosmos, ...); only these two are modeled. " +
					"`kSnapshotManager` has no file indexing, so `enable_indexing` has no effect on it. Cannot be changed.",
			},
			"vm_object_ids": schema.SetAttribute{
				Optional: true, ElementType: types.Int64Type,
				Description: "Object IDs of the VMs to protect, e.g. from `data.cohesity_azure_vm`. Authoritative when set: VMs added to the group outside Terraform are removed on the next apply. " +
					"Leave it out to not manage the list after creation: use `initial_vm_object_ids` for the VMs a new group starts with and `cohesity_protection_group_member` for the rest (do not use members together with this).",
			},
			"initial_vm_object_ids": schema.SetAttribute{
				Optional: true, ElementType: types.Int64Type,
				Description: initialVMsDescription,
			},
			"exclude_object_ids": schema.SetAttribute{
				Optional: true, ElementType: types.Int64Type,
				Description: "Object IDs of VMs to exclude from the group (`excludeObjectIds`). Not managed when omitted.",
			},
		},
	}
	attrs["aws_params"] = schema.SingleNestedAttribute{
		Optional:    true,
		Description: "EC2 settings. Required when `environment = \"kAWS\"`, not allowed otherwise. The instance and tag lists are authoritative.",
		Attributes: map[string]schema.Attribute{
			"source_id": schema.Int64Attribute{
				Required:      true,
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
				Description:   "ID of the registered AWS protection source (`cohesity_aws_source.x.id` or `data.cohesity_aws_source`). Cannot be changed.",
			},
			"protection_type": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString("kNative"),
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Description:   "`kNative` (default), `kAgent` or `kSnapshotManager`. The API defines many more protection types (RDS, S3, DynamoDB, ...); only these three are modeled. `kAgent` takes only `vm_object_ids` (no tags); `kSnapshotManager` has no file indexing, so `enable_indexing` has no effect on it. Cannot be changed.",
			},
			"vm_object_ids": schema.SetAttribute{
				Optional: true, ElementType: types.Int64Type,
				Description: "Object IDs of the EC2 instances to protect (`data.cohesity_aws_vm`). Authoritative when set; a set list needs at least one instance unless `include_tag_ids` is set. " +
					"Leave it out to not manage the list after creation: use `initial_vm_object_ids` for the instances a new group starts with and `cohesity_protection_group_member` for the rest (do not use members together with this).",
			},
			"initial_vm_object_ids": schema.SetAttribute{
				Optional: true, ElementType: types.Int64Type,
				Description: initialVMsDescription,
			},
			"include_tag_ids": schema.ListAttribute{
				Optional: true, ElementType: tagGroupsType,
				Description: "Auto-protect by tag. A list of groups of tag IDs (`data.cohesity_aws_tag`): an instance is protected if it matches ALL tags in ANY one group (AND within a group, OR across groups). e.g. `[[1, 2], [3]]` = (1 AND 2) OR 3.",
			},
			"exclude_tag_ids": schema.ListAttribute{
				Optional: true, ElementType: tagGroupsType,
				Description: "Same shape as `include_tag_ids`; instances matching any group are excluded. Not available for `kAgent`.",
			},
			"exclude_object_ids": schema.SetAttribute{
				Optional: true, ElementType: types.Int64Type,
				Description: "Object IDs of instances to exclude from the group (`excludeObjectIds`). Not managed when omitted.",
			},
			"retention_policy": schema.StringAttribute{
				Optional:    true,
				Description: "`kNative` only: `kRetainLastSnapshot` or `kDeleteSnapshotAfterBackup` -- whether to delete the cloud snapshot after the backup completes or keep it until the next run. Not managed when omitted.",
			},
			"create_ami": schema.BoolAttribute{
				Optional:    true,
				Description: "`kSnapshotManager` only: create an AMI after taking the snapshots. Not managed when omitted.",
			},
			"ami_creation_frequency": schema.Int64Attribute{
				Optional:    true,
				Description: "`kSnapshotManager` only, with `create_ami`: create an AMI after every n runs (2 = every other run, starting with the first).",
			},
			"app_consistent_snapshot": schema.BoolAttribute{
				Optional:    true,
				Description: "`kAgent` only: quiesce apps and the file system to take app-consistent snapshots. Not managed when omitted.",
			},
		},
	}
	attrs["s3_params"] = s3ParamsAttribute()
	attrs["redshift_params"] = redshiftParamsAttribute()
	attrs["rds_params"] = rdsParamsAttribute()
	resp.Schema = schema.Schema{
		Description: "A protection group (v2 `/data-protect/protection-groups`: create, get, update, delete). The settings every group shares " +
			"(name, policy, schedule start, SLAs, ...) are top-level attributes; those specific to what it protects go under " +
			"`azure_params` (Azure VMs), `aws_params` (EC2), `s3_params`, `redshift_params` or `rds_params`, selected by `environment`. Settings Terraform doesn't manage are preserved on update.",
		Attributes: attrs,
	}
}

func (r *protectionGroup) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *protectionGroup) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// ValidateConfig fails at plan time (not apply time) on a wrong or missing environment block and when nothing would be
// protected. Anything still unknown is skipped.
func (r *protectionGroup) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m pgModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || m.Environment.IsUnknown() {
		return
	}
	pgValidateCommon(m, resp)
	env := m.Environment.ValueString()
	if !inList(env, pgEnvironments...) {
		resp.Diagnostics.AddAttributeError(path.Root("environment"), "Invalid value",
			fmt.Sprintf("%q is not valid; use one of: %s", env, strings.Join(pgEnvironments, ", ")))
		return
	}
	blocks := []struct {
		name string
		v    types.Object
		envs []string
	}{
		{"azure_params", m.AzureParams, []string{"kAzure"}},
		{"aws_params", m.AWSParams, []string{"kAWS"}},
		{"s3_params", m.S3Params, workloadBlocks["s3_params"]},
		{"redshift_params", m.RedshiftParams, workloadBlocks["redshift_params"]},
		{"rds_params", m.RDSParams, workloadBlocks["rds_params"]},
	}
	for _, b := range blocks {
		switch {
		case inList(env, b.envs...) && b.v.IsNull():
			resp.Diagnostics.AddAttributeError(path.Root(b.name), "Missing settings", fmt.Sprintf("%s is required when environment = %q.", b.name, env))
		case !inList(env, b.envs...) && !b.v.IsNull():
			resp.Diagnostics.AddAttributeError(path.Root(b.name), "Unexpected settings", fmt.Sprintf("%s can't be set when environment = %q.", b.name, env))
		}
	}
	if w, ok := awsWorkloads[env]; ok {
		validateWorkload(ctx, m, w, resp)
	}
	if env == "kAzure" && !m.AzureParams.IsNull() && !m.AzureParams.IsUnknown() {
		var az azureParamsModel
		if !m.AzureParams.As(ctx, &az, basetypes.ObjectAsOptions{}).HasError() {
			if !az.VMObjectIDs.IsNull() && !az.InitialVMObjectIDs.IsNull() {
				resp.Diagnostics.AddAttributeError(path.Root("azure_params"), "Conflicting settings", "Set either vm_object_ids or initial_vm_object_ids, not both.")
			}
			if known(az.ProtectionType) {
				if _, ok := azureParamKeys[az.ProtectionType.ValueString()]; !ok {
					resp.Diagnostics.AddAttributeError(path.Root("azure_params").AtName("protection_type"), "Invalid value",
						fmt.Sprintf("%q is not valid; use kNative or kSnapshotManager", az.ProtectionType.ValueString()))
				}
			}
		}
	}
	if env == "kAWS" && !m.AWSParams.IsNull() && !m.AWSParams.IsUnknown() {
		var a awsParamsModel
		if m.AWSParams.As(ctx, &a, basetypes.ObjectAsOptions{}).HasError() {
			return
		}
		if !a.VMObjectIDs.IsNull() && !a.InitialVMObjectIDs.IsNull() {
			resp.Diagnostics.AddAttributeError(path.Root("aws_params"), "Conflicting settings", "Set either vm_object_ids or initial_vm_object_ids, not both.")
			return
		}
		if a.ProtectionType.IsUnknown() || a.SourceID.IsUnknown() || a.VMObjectIDs.IsUnknown() || a.InitialVMObjectIDs.IsUnknown() || a.IncludeTagIDs.IsUnknown() ||
			a.ExcludeTagIDs.IsUnknown() || a.ExcludeObjectIDs.IsUnknown() || a.RetentionPolicy.IsUnknown() ||
			a.CreateAMI.IsUnknown() || a.AMICreationFrequency.IsUnknown() || a.AppConsistent.IsUnknown() {
			return
		}
		in, err := awsInputsFromModel(ctx, a)
		if err != nil {
			return // elements still unknown; checked again at apply time
		}
		if err := validateAWSInputs(in); err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("aws_params"), "Invalid aws_params", err.Error())
		}
	}
}

// applyManaged overlays Terraform-managed fields onto body (either a fresh map or the group as last returned by
// the cluster). Fields Terraform doesn't manage (advancedConfigs, per-object settings, ...) are left alone.
func (r *protectionGroup) applyManaged(ctx context.Context, body map[string]any, m pgModel, isNew bool) error {
	env := m.Environment.ValueString()
	overlayCommon(body, env, m.common())
	switch env {
	case "kAzure":
		var az azureParamsModel
		if d := m.AzureParams.As(ctx, &az, basetypes.ObjectAsOptions{}); d.HasError() {
			return fmt.Errorf("reading azure_params: %v", d)
		}
		ids, err := pgSeedIDs(ctx, az.VMObjectIDs, az.InitialVMObjectIDs, isNew) // nil: the VM list is not managed
		if err != nil {
			return fmt.Errorf("reading azure_params: %w", err)
		}
		var excl *[]int64
		if !az.ExcludeObjectIDs.IsNull() {
			x := []int64{}
			if d := az.ExcludeObjectIDs.ElementsAs(ctx, &x, false); d.HasError() {
				return fmt.Errorf("reading azure_params.exclude_object_ids: %v", d)
			}
			excl = &x
		}
		ptype := az.ProtectionType.ValueString()
		if az.ProtectionType.IsNull() || ptype == "" {
			ptype = "kNative"
		}
		if _, ok := azureParamKeys[ptype]; !ok {
			return fmt.Errorf("azure_params.protection_type must be kNative or kSnapshotManager, got %q", ptype)
		}
		applyAzureParams(body, ptype, m.EnableIndexing.ValueBool(), ids, excl)
	case "kAWS":
		var a awsParamsModel
		if d := m.AWSParams.As(ctx, &a, basetypes.ObjectAsOptions{}); d.HasError() {
			return fmt.Errorf("reading aws_params: %v", d)
		}
		in, err := awsInputsFromModel(ctx, a)
		if err != nil {
			return err
		}
		if in.VMIDs, err = pgSeedIDs(ctx, a.VMObjectIDs, a.InitialVMObjectIDs, isNew); err != nil {
			return fmt.Errorf("reading aws_params: %w", err)
		}
		name := ""
		if isNew {
			name = sourceNameByID(ctx, r.c, "kAWS", in.SourceID)
		}
		return applyAWSParams(body, m.EnableIndexing.ValueBool(), in, name)
	default:
		w, ok := awsWorkloads[env]
		if !ok {
			return fmt.Errorf("environment must be one of %s, got %q", strings.Join(pgEnvironments, ", "), env)
		}
		in, err := workloadInputs(ctx, m, w, isNew)
		if err != nil {
			return err
		}
		name := ""
		if isNew {
			name = sourceNameByID(ctx, r.c, "kAWS", in.SourceID)
		}
		return applyObjWorkload(body, w, in, name)
	}
	return nil
}

func (r *protectionGroup) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan pgModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body := map[string]any{}
	if err := r.applyManaged(ctx, body, plan, true); err != nil {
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
	// The cluster keeps returning a stale storageDomainId after a group moves to a CloudArchiveDirect policy,
	// so only trust it if config already has one (or we're importing).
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
	if st.DeleteSnapshotsOnRM.IsNull() {
		st.DeleteSnapshotsOnRM = types.BoolValue(false)
	}

	env := asString(g["environment"])
	if env != "" {
		st.Environment = types.StringValue(env)
	}
	switch st.Environment.ValueString() {
	case "kAzure":
		atype := asString(dig(g, "azureParams", "protectionType"))
		if atype == "" {
			atype = "kNative"
		}
		akey, supported := azureParamKeys[atype]
		if !supported {
			resp.Diagnostics.AddError("Unsupported protection group", fmt.Sprintf("group %s is an Azure group of protection type %q, which this provider doesn't manage yet (supported: kNative, kSnapshotManager)",
				st.ID.ValueString(), atype))
			return
		}
		native := dig(g, "azureParams", akey)
		if b, ok := dig(native, "indexingPolicy", "enableIndexing").(bool); ok {
			st.EnableIndexing = types.BoolValue(b)
		}
		priorAz := azureParamsModel{VMObjectIDs: types.SetNull(types.Int64Type), InitialVMObjectIDs: types.SetNull(types.Int64Type), ExcludeObjectIDs: types.SetNull(types.Int64Type)}
		if !st.AzureParams.IsNull() {
			resp.Diagnostics.Append(st.AzureParams.As(ctx, &priorAz, basetypes.ObjectAsOptions{})...)
		}
		// A null vm_object_ids means "not managed" (members own the list): keep it null so it never shows as drift.
		// On import there is no prior state, so the cluster's list is taken.
		set := types.SetNull(types.Int64Type)
		if importing || !priorAz.VMObjectIDs.IsNull() {
			var sd diag.Diagnostics
			set, sd = types.SetValueFrom(ctx, types.Int64Type, idsOf(asSlice(dig(native, "objects"))))
			resp.Diagnostics.Append(sd...)
		}
		excl, err := optIDs(ctx, priorAz.ExcludeObjectIDs, idsOfInts(asSlice(dig(native, "excludeObjectIds"))))
		if err != nil {
			resp.Diagnostics.AddError("Reading exclude_object_ids failed", err.Error())
		}
		obj, d := types.ObjectValueFrom(ctx, azureParamsAttrTypes, azureParamsModel{ProtectionType: types.StringValue(atype), VMObjectIDs: set, InitialVMObjectIDs: priorAz.InitialVMObjectIDs, ExcludeObjectIDs: excl})
		resp.Diagnostics.Append(d...)
		st.AzureParams = obj
		st.AWSParams = types.ObjectNull(awsParamsAttrTypes)
		nullWorkloadBlocks(&st)
	case "kAWS":
		var prior awsParamsModel
		if !st.AWSParams.IsNull() {
			resp.Diagnostics.Append(st.AWSParams.As(ctx, &prior, basetypes.ObjectAsOptions{})...)
		} else {
			prior = awsParamsModel{
				VMObjectIDs: types.SetNull(types.Int64Type), InitialVMObjectIDs: types.SetNull(types.Int64Type), IncludeTagIDs: types.ListNull(tagGroupsType), ExcludeTagIDs: types.ListNull(tagGroupsType),
				ExcludeObjectIDs: types.SetNull(types.Int64Type),
			}
		}
		ptype := asString(dig(g, "awsParams", "protectionType"))
		if ptype == "" {
			ptype = "kNative"
		}
		p := dig(g, "awsParams", awsParamKeys[ptype])
		a := awsParamsModel{SourceID: prior.SourceID, ProtectionType: types.StringValue(ptype), VMObjectIDs: prior.VMObjectIDs, InitialVMObjectIDs: prior.InitialVMObjectIDs}
		if sid, ok := asInt64(dig(p, "sourceId")); ok {
			a.SourceID = types.Int64Value(sid)
		}
		if b, ok := dig(p, "indexingPolicy", "enableIndexing").(bool); ok {
			st.EnableIndexing = types.BoolValue(b)
		}
		ids := idsOf(asSlice(dig(p, "objects")))
		if prior.VMObjectIDs.IsNull() && (len(ids) == 0 || !importing) { // null = not managed; see the Azure case
			a.VMObjectIDs = types.SetNull(types.Int64Type)
		} else {
			set, d := types.SetValueFrom(ctx, types.Int64Type, ids)
			resp.Diagnostics.Append(d...)
			a.VMObjectIDs = set
		}
		var err error
		if a.ExcludeObjectIDs, err = optIDs(ctx, prior.ExcludeObjectIDs, idsOfInts(asSlice(dig(p, "excludeObjectIds")))); err != nil {
			resp.Diagnostics.AddError("Reading exclude_object_ids failed", err.Error())
		}
		a.RetentionPolicy = keepString(prior.RetentionPolicy, dig(p, "retentionPolicy"))
		a.CreateAMI = keepBool(prior.CreateAMI, dig(p, "createAmi"))
		a.AMICreationFrequency = keepInt(prior.AMICreationFrequency, dig(p, "amiCreationFrequency"))
		a.AppConsistent = keepBool(prior.AppConsistent, dig(p, "appConsistentSnapshot"))
		if a.IncludeTagIDs, err = tagGroupsToList(ctx, parseTagGroups(dig(p, "vmTagIds")), prior.IncludeTagIDs); err != nil {
			resp.Diagnostics.AddError("Reading include tags failed", err.Error())
		}
		if a.ExcludeTagIDs, err = tagGroupsToList(ctx, parseTagGroups(dig(p, "excludeVmTagIds")), prior.ExcludeTagIDs); err != nil {
			resp.Diagnostics.AddError("Reading exclude tags failed", err.Error())
		}
		obj, d := types.ObjectValueFrom(ctx, awsParamsAttrTypes, a)
		resp.Diagnostics.Append(d...)
		st.AWSParams = obj
		st.AzureParams = types.ObjectNull(azureParamsAttrTypes)
		nullWorkloadBlocks(&st)
	default:
		w, ok := awsWorkloads[st.Environment.ValueString()]
		if !ok {
			resp.Diagnostics.AddError("Unsupported protection group", fmt.Sprintf("group %s has environment %q, which this provider doesn't manage yet (supported: %s)",
				st.ID.ValueString(), st.Environment.ValueString(), strings.Join(pgEnvironments, ", ")))
			break
		}
		obj, err := readWorkloadBlock(ctx, g, w, st.workloadBlock(w), importing)
		if err != nil {
			resp.Diagnostics.AddError("Reading "+w.Block+" failed", err.Error())
			break
		}
		st.AzureParams = types.ObjectNull(azureParamsAttrTypes)
		st.AWSParams = types.ObjectNull(awsParamsAttrTypes)
		nullWorkloadBlocks(&st)
		if st.EnableIndexing.IsNull() { // these groups have no indexing policy; keep the schema default so an import shows no diff
			st.EnableIndexing = types.BoolValue(true)
		}
		switch w.Block {
		case "s3_params":
			st.S3Params = obj
		case "redshift_params":
			st.RedshiftParams = obj
		default:
			st.RDSParams = obj
		}
	}
	if resp.Diagnostics.HasError() {
		return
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
	// PUT replaces the whole object, so start from what the cluster has now. The lock keeps a concurrent
	// cohesity_protection_group_member from slipping a change in between this GET and the PUT.
	defer lockGroup(st.ID.ValueString())()
	var body map[string]any
	if err := r.c.Do(ctx, "GET", "v2", "data-protect/protection-groups/"+st.ID.ValueString(), nil, &body); err != nil {
		resp.Diagnostics.AddError("Reading protection group before update failed", err.Error())
		return
	}
	if err := r.applyManaged(ctx, body, plan, false); err != nil {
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

// idsOfInts: a JSON array of numbers -> []int64 (not objects: see idsOf).
func idsOfInts(v []any) []int64 {
	out := []int64{}
	for _, x := range v {
		if n, ok := asInt64(x); ok {
			out = append(out, n)
		}
	}
	return out
}

// pgValidateCommon checks the shared attributes against the ranges and enums on the 7.5 createprotectiongroup page
// (priority, qosPolicy, startTime hour 0-23 / minute 0-59, SLA minutes >= 1).
func pgValidateCommon(m pgModel, resp *resource.ValidateConfigResponse) {
	str := func(name string, v types.String, allowed ...string) {
		if known(v) && !inList(v.ValueString(), allowed...) {
			resp.Diagnostics.AddAttributeError(path.Root(name), "Invalid value",
				fmt.Sprintf("%q is not valid; use one of: %s", v.ValueString(), strings.Join(allowed, ", ")))
		}
	}
	num := func(name string, v types.Int64, min, max int64) {
		if !v.IsNull() && !v.IsUnknown() && (v.ValueInt64() < min || v.ValueInt64() > max) {
			resp.Diagnostics.AddAttributeError(path.Root(name), "Out of range",
				fmt.Sprintf("%s must be between %d and %d, got %d.", name, min, max, v.ValueInt64()))
		}
	}
	str("priority", m.Priority, "kLow", "kMedium", "kHigh")
	str("qos_policy", m.QosPolicy, "kBackupHDD", "kBackupSSD", "kTestAndDevHigh", "kBackupAll")
	num("start_hour", m.StartHour, 0, 23)
	num("start_minute", m.StartMinute, 0, 59)
	num("sla_full_minutes", m.SLAFullMinutes, 1, 1<<31)
	num("sla_incremental_minutes", m.SLAIncrMinutes, 1, 1<<31)
}

// pgSeedIDs is the object list to send: vm_object_ids when set (authoritative), else on create only the
// initial_vm_object_ids, else nil (leave the cluster's list alone).
func pgSeedIDs(ctx context.Context, vm, initial types.Set, isNew bool) (*[]int64, error) {
	src := vm
	if src.IsNull() && isNew {
		src = initial
	}
	if src.IsNull() {
		return nil, nil
	}
	ids := []int64{}
	if d := src.ElementsAs(ctx, &ids, false); d.HasError() {
		return nil, fmt.Errorf("%v", d)
	}
	return &ids, nil
}

// ModifyPlan: a group cannot be created with nothing to protect, so on create at least one VM / instance must come from
// vm_object_ids or initial_vm_object_ids (AWS kNative / kSnapshotManager may use include_tag_ids instead).
// Unknown values are skipped; they are checked by the API at apply time.
func (r *protectionGroup) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if !req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return // not a create
	}
	var m pgModel
	if resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...); resp.Diagnostics.HasError() {
		return
	}
	switch {
	case m.Environment.ValueString() == "kAzure" && !m.AzureParams.IsNull() && !m.AzureParams.IsUnknown():
		var az azureParamsModel
		if m.AzureParams.As(ctx, &az, basetypes.ObjectAsOptions{}).HasError() || az.VMObjectIDs.IsUnknown() || az.InitialVMObjectIDs.IsUnknown() {
			return
		}
		if len(az.VMObjectIDs.Elements())+len(az.InitialVMObjectIDs.Elements()) == 0 {
			resp.Diagnostics.AddAttributeError(path.Root("azure_params"), "Nothing to protect",
				"A protection group cannot be created without at least one VM: set vm_object_ids, or initial_vm_object_ids if cohesity_protection_group_member resources add the rest.")
		}
	case m.Environment.ValueString() == "kAWS" && !m.AWSParams.IsNull() && !m.AWSParams.IsUnknown():
		var a awsParamsModel
		if m.AWSParams.As(ctx, &a, basetypes.ObjectAsOptions{}).HasError() || a.VMObjectIDs.IsUnknown() || a.InitialVMObjectIDs.IsUnknown() ||
			a.IncludeTagIDs.IsUnknown() || a.ProtectionType.IsUnknown() {
			return
		}
		n := len(a.VMObjectIDs.Elements()) + len(a.InitialVMObjectIDs.Elements())
		if n == 0 && (a.ProtectionType.ValueString() == "kAgent" || len(a.IncludeTagIDs.Elements()) == 0) {
			resp.Diagnostics.AddAttributeError(path.Root("aws_params"), "Nothing to protect",
				"A protection group cannot be created without at least one instance: set vm_object_ids, or initial_vm_object_ids if cohesity_protection_group_member resources add the rest"+
					" (include_tag_ids also counts, except for kAgent).")
		}
	default:
		if w, ok := awsWorkloads[m.Environment.ValueString()]; ok {
			planWorkloadHasObjects(ctx, m, w, resp)
		}
	}
}

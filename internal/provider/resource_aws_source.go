package provider

import (
	"context"
	"fmt"
	"strconv"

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
	_ resource.Resource                   = &awsSourceResource{}
	_ resource.ResourceWithImportState    = &awsSourceResource{}
	_ resource.ResourceWithValidateConfig = &awsSourceResource{}
)

// Register: the documented v2 POST /data-protect/sources/registrations
// (environment kAWS, awsParams.standardParams). Edit credentials: the v1
// PUT /backupsources/{id} flow from the community updateAWSCredentials.py (the v2
// PATCH only supports Cassandra). Unregister: v1 DELETE protectionSources/{id}.

type awsSourceResource struct{ c *client.Client }

func NewAWSSourceResource() resource.Resource { return &awsSourceResource{} }

type awsSourceModel struct {
	ID               types.Int64  `tfsdk:"id"`
	Name             types.String `tfsdk:"name"`
	SubscriptionType types.String `tfsdk:"subscription_type"`
	AuthMethod       types.String `tfsdk:"auth_method"`
	AccessKey        types.String `tfsdk:"access_key"`
	SecretAccessKey  types.String `tfsdk:"secret_access_key"`
	UserARN          types.String `tfsdk:"user_arn"`
	IAMRoleARN       types.String `tfsdk:"iam_role_arn"`
	CPIAMRoleARN     types.String `tfsdk:"cp_iam_role_arn"`
}

func (r *awsSourceResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_aws_source"
}

func (r *awsSourceResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		Description: "Registers an AWS account as a protection source. The access key and secret key can be rotated in place; " +
			"changing anything else replaces (unregisters, then re-registers) the source, which breaks protection groups that use it.",
		Attributes: map[string]schema.Attribute{
			"id": schema.Int64Attribute{
				Computed:      true,
				Description:   "Protection source ID -- use as `aws_params.source_id` in `cohesity_protection_group`.",
				PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{Required: true, PlanModifiers: replace},
			"subscription_type": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString("kAWSCommercial"), PlanModifiers: replace,
				Description: "kAWSCommercial, kAWSGovCloud or kAWSC2S.",
			},
			"auth_method": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString("iam_user"), PlanModifiers: replace,
				Description: "`iam_user` (access_key, secret_access_key, user_arn) or `iam_role` (iam_role_arn).",
			},
			"access_key": schema.StringAttribute{Optional: true, Description: "iam_user. Editable in place."},
			"secret_access_key": schema.StringAttribute{
				Optional: true, Sensitive: true,
				Description: "iam_user. Editable in place. Never returned by the API; stored (marked sensitive) in Terraform state.",
			},
			"user_arn":        schema.StringAttribute{Optional: true, PlanModifiers: replace, Description: "iam_user: the IAM user's ARN."},
			"iam_role_arn":    schema.StringAttribute{Optional: true, PlanModifiers: replace, Description: "iam_role: the role Cohesity assumes."},
			"cp_iam_role_arn": schema.StringAttribute{Optional: true, PlanModifiers: replace, Description: "iam_role: optional CP (control-plane) role ARN."},
		},
	}
}

func (r *awsSourceResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *awsSourceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	n, err := strconv.ParseInt(req.ID, 10, 64)
	if err != nil {
		resp.Diagnostics.AddError("Invalid import ID", "expected the numeric protection source ID")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), n)...)
}

func (r *awsSourceResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m awsSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || m.AuthMethod.IsUnknown() {
		return
	}
	need := func(name string, v types.String) {
		if v.IsNull() {
			resp.Diagnostics.AddAttributeError(path.Root(name), "Missing value", name+" is required for auth_method = "+m.AuthMethod.ValueString())
		}
	}
	switch m.AuthMethod.ValueString() {
	case "iam_user", "":
		need("access_key", m.AccessKey)
		need("secret_access_key", m.SecretAccessKey)
		need("user_arn", m.UserARN)
	case "iam_role":
		need("iam_role_arn", m.IAMRoleARN)
	default:
		resp.Diagnostics.AddAttributeError(path.Root("auth_method"), "Invalid value", `must be "iam_user" or "iam_role"`)
	}
}

func (r *awsSourceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan awsSourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	std := map[string]any{}
	if plan.AuthMethod.ValueString() == "iam_role" {
		std["authMethodType"] = "kUseIAMRole"
		role := map[string]any{"iamRoleArn": plan.IAMRoleARN.ValueString()}
		if !plan.CPIAMRoleARN.IsNull() {
			role["cpIamRoleArn"] = plan.CPIAMRoleARN.ValueString()
		}
		std["iamRoleAwsCredentials"] = role
	} else {
		std["authMethodType"] = "kUseIAMUser"
		std["iamUserAwsCredentials"] = map[string]any{
			"accessKey":       plan.AccessKey.ValueString(),
			"secretAccessKey": plan.SecretAccessKey.ValueString(),
			"arn":             plan.UserARN.ValueString(),
		}
	}
	body := map[string]any{
		"environment": "kAWS",
		"name":        plan.Name.ValueString(),
		"awsParams":   map[string]any{"subscriptionType": plan.SubscriptionType.ValueString(), "standardParams": std},
	}
	var out map[string]any
	if err := r.c.Do(ctx, "POST", "v2", "data-protect/sources/registrations", body, &out); err != nil {
		resp.Diagnostics.AddError("Registering AWS source failed", err.Error())
		return
	}
	// The response carries the registration (id) and the protection source (sourceId).
	id, ok := asInt64(out["sourceId"])
	if !ok {
		id, ok = findSourceIDOK(ctx, r.c, "kAWS", plan.Name.ValueString())
	}
	if !ok {
		resp.Diagnostics.AddError("Source registered but its ID could not be determined",
			fmt.Sprintf("The cluster accepted the registration but the response (%v) had no sourceId and no registered AWS source is named %q. "+
				"Find the source ID in Cohesity and `terraform import` it.", out, plan.Name.ValueString()))
		return
	}
	plan.ID = types.Int64Value(id)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func findSourceIDOK(ctx context.Context, c *client.Client, env, name string) (int64, bool) {
	id, err := findSourceID(ctx, c, env, name)
	return id, err == nil
}

func (r *awsSourceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var st awsSourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	found, name, err := sourceRegistered(ctx, r.c, "kAWS", st.ID.ValueInt64())
	if err != nil {
		resp.Diagnostics.AddError("Reading AWS sources failed", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx) // unregistered out-of-band
		return
	}
	st.Name = types.StringValue(name)
	if st.SubscriptionType.IsNull() {
		st.SubscriptionType = types.StringValue("kAWSCommercial")
	}
	if st.AuthMethod.IsNull() {
		st.AuthMethod = types.StringValue("iam_user")
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &st)...)
}

// Update rotates the IAM user's access key / secret key (the only in-place edit).
func (r *awsSourceResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, st awsSourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := updateSourceCredentials(ctx, r.c, st.ID.ValueInt64(), func(info map[string]any) error {
		creds, _ := dig(info, "credentials", "cloudCredentials", "awsCredentials").(map[string]any)
		if creds == nil {
			return fmt.Errorf("source has no cloudCredentials.awsCredentials to update (is it an IAM-user source?)")
		}
		creds["accessKeyId"] = plan.AccessKey.ValueString()
		creds["secretAccessKey"] = plan.SecretAccessKey.ValueString()
		return nil
	})
	if err != nil {
		resp.Diagnostics.AddError("Updating AWS source credentials failed", err.Error())
		return
	}
	plan.ID = st.ID
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *awsSourceResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var st awsSourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := unregisterSource(ctx, r.c, st.ID.ValueInt64()); err != nil {
		resp.Diagnostics.AddError("Unregistering AWS source failed", err.Error())
	}
}

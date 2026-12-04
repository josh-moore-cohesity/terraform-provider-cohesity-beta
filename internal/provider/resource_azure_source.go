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
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"terraform-provider-cohesity/internal/client"
)

var (
	_ resource.Resource                = &azureSource{}
	_ resource.ResourceWithImportState = &azureSource{}
)

type azureSource struct{ c *client.Client }

func NewAzureSourceResource() resource.Resource { return &azureSource{} }

type azureSourceModel struct {
	ID             types.Int64  `tfsdk:"id"`
	SubscriptionID types.String `tfsdk:"subscription_id"`
	ApplicationID  types.String `tfsdk:"application_id"`
	TenantID       types.String `tfsdk:"tenant_id"`
	ApplicationKey types.String `tfsdk:"application_key"`
}

func (r *azureSource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_azure_source"
}

func (r *azureSource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		Description: "Registers an Azure subscription as a protection source (POST v1 /backupsources). " +
			"Requires an Azure AD App Registration with a client secret. " +
			"The App Registration's application ID, tenant ID and secret can be edited in place; " +
			"changing the subscription ID replaces (unregisters, then re-registers) the source.",
		Attributes: map[string]schema.Attribute{
			"id": schema.Int64Attribute{
				Computed:      true,
				PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
			"subscription_id": schema.StringAttribute{Required: true, PlanModifiers: replace},
			"application_id":  schema.StringAttribute{Required: true, Description: "Editable in place."},
			"tenant_id":       schema.StringAttribute{Required: true, Description: "Editable in place."},
			"application_key": schema.StringAttribute{
				Required: true, Sensitive: true,
				Description: "Client secret of the App Registration. Editable in place (e.g. to rotate it). Never returned by the API; " +
					"stored (marked sensitive) in Terraform state.",
			},
		},
	}
}

func (r *azureSource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *azureSource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	n, err := strconv.ParseInt(req.ID, 10, 64)
	if err != nil {
		resp.Diagnostics.AddError("Invalid import ID", "expected the numeric protection source ID")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), n)...)
}

func (r *azureSource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan azureSourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	sub := plan.SubscriptionID.ValueString()
	body := map[string]any{
		"entity": map[string]any{
			"type":        8,
			"azureEntity": map[string]any{"type": 0, "name": sub, "id": "/subscriptions/" + sub},
		},
		"entityInfo": map[string]any{
			"type": 8,
			"credentials": map[string]any{"cloudCredentials": map[string]any{"azureCredentials": map[string]any{
				"subscriptionType": 1,
				"subscriptionId":   sub,
				"applicationId":    plan.ApplicationID.ValueString(),
				"tenantId":         plan.TenantID.ValueString(),
				"applicationKey":   plan.ApplicationKey.ValueString(),
			}}},
		},
		"registeredEntityParams": map[string]any{
			"isSpaceThresholdEnabled": false,
			"throttlingPolicy": map[string]any{
				"isThrottlingEnabled": false, "isDatastoreStreamsConfigEnabled": false,
				"datastoreStreamsConfig": map[string]any{},
			},
			"vmwareParams": map[string]any{},
		},
	}
	var out map[string]any
	if err := r.c.Do(ctx, "POST", "v1", "/backupsources", body, &out); err != nil {
		resp.Diagnostics.AddError("Registering Azure source failed", err.Error())
		return
	}

	// The response shape isn't documented anywhere we've verified, so try the
	// plausible locations, then fall back to looking it up by name.
	var id int64
	var ok bool
	for _, p := range [][]string{{"protectionSource", "id"}, {"entity", "id"}, {"id"}} {
		if id, ok = asInt64(dig(out, p...)); ok {
			break
		}
	}
	if !ok {
		id, ok = findAzureSourceIDBySubscription(ctx, r.c, sub)
	}
	if !ok {
		resp.Diagnostics.AddError("Source registered but its ID could not be determined",
			fmt.Sprintf("The cluster accepted the registration but the response (%v) had no recognizable ID "+
				"and no registered Azure source matched subscription %s. Find the source's ID in Cohesity and "+
				"`terraform import` it.", out, sub))
		return
	}
	plan.ID = types.Int64Value(id)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func findAzureSourceIDBySubscription(ctx context.Context, c *client.Client, sub string) (int64, bool) {
	var out map[string]any
	if err := c.Do(ctx, "GET", "v1", "protectionSources/registrationInfo?environments=kAzure", nil, &out); err != nil {
		return 0, false
	}
	for _, n := range asSlice(out["rootNodes"]) {
		if asString(dig(n, "rootNode", "name")) == sub {
			return asInt64(dig(n, "rootNode", "id"))
		}
	}
	return 0, false
}

func (r *azureSource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var st azureSourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var out map[string]any
	if err := r.c.Do(ctx, "GET", "v1", "protectionSources/registrationInfo?environments=kAzure", nil, &out); err != nil {
		resp.Diagnostics.AddError("Reading Azure sources failed", err.Error())
		return
	}
	for _, n := range asSlice(out["rootNodes"]) {
		if id, ok := asInt64(dig(n, "rootNode", "id")); ok && id == st.ID.ValueInt64() {
			// Keep config-owned values (the key is never returned). On import,
			// fill what we can so the next plan shows only the secret diff.
			if st.SubscriptionID.IsNull() {
				st.SubscriptionID = types.StringValue(asString(dig(n, "rootNode", "name")))
			}
			resp.Diagnostics.Append(resp.State.Set(ctx, &st)...)
			return
		}
	}
	resp.State.RemoveResource(ctx) // unregistered out-of-band
}

// Update edits the App Registration credentials in place, using the same
// GET-hierarchy / change-credentials / PUT /backupsources/{id} flow the community
// updateAWSCredentials.py uses for AWS (the credentials path mirrors the create body).
func (r *azureSource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, st azureSourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := updateSourceCredentials(ctx, r.c, st.ID.ValueInt64(), func(info map[string]any) error {
		creds, _ := dig(info, "credentials", "cloudCredentials", "azureCredentials").(map[string]any)
		if creds == nil {
			return fmt.Errorf("source has no cloudCredentials.azureCredentials to update")
		}
		creds["applicationId"] = plan.ApplicationID.ValueString()
		creds["tenantId"] = plan.TenantID.ValueString()
		creds["applicationKey"] = plan.ApplicationKey.ValueString()
		return nil
	})
	if err != nil {
		resp.Diagnostics.AddError("Updating Azure source credentials failed", err.Error())
		return
	}
	plan.ID = st.ID
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *azureSource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var st azureSourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := unregisterSource(ctx, r.c, st.ID.ValueInt64()); err != nil {
		resp.Diagnostics.AddError("Unregistering Azure source failed", err.Error())
	}
}

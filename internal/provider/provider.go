package provider

import (
	"context"
	"os"

	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"terraform-provider-cohesity/internal/client"
)

var _ provider.Provider = &CohesityProvider{}

type CohesityProvider struct{ version string }

func New(version string) func() provider.Provider {
	return func() provider.Provider { return &CohesityProvider{version: version} }
}

type providerModel struct {
	AuthMethod      types.String `tfsdk:"auth_method"`
	ClusterVIP      types.String `tfsdk:"cluster_vip"`
	Username        types.String `tfsdk:"username"`
	Password        types.String `tfsdk:"password"`
	Domain          types.String `tfsdk:"domain"`
	APIKey          types.String `tfsdk:"api_key"`
	HeliosURL       types.String `tfsdk:"helios_url"`
	AccessClusterID types.String `tfsdk:"access_cluster_id"`
	Insecure        types.Bool   `tfsdk:"insecure"`
}

func (p *CohesityProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "cohesity"
	resp.Version = p.version
}

func (p *CohesityProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manage Cohesity (cluster or Helios) objects. Every attribute can also be set via the COHESITY_* environment variable shown in its description.",
		Attributes: map[string]schema.Attribute{
			"auth_method": schema.StringAttribute{
				Optional:    true,
				Description: "One of `password`, `cluster_api_key`, `helios_api_key`. Env: COHESITY_AUTH_METHOD.",
			},
			"cluster_vip": schema.StringAttribute{
				Optional:    true,
				Description: "Cluster VIP/FQDN. Required for `password` and `cluster_api_key`. Env: COHESITY_CLUSTER_VIP.",
			},
			"username": schema.StringAttribute{
				Optional:    true,
				Description: "Username for `password` auth. Env: COHESITY_USERNAME.",
			},
			"password": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				Description: "Password for `password` auth. Env: COHESITY_PASSWORD.",
			},
			"domain": schema.StringAttribute{
				Optional:    true,
				Description: "Login domain for `password` auth (e.g. `local`). Env: COHESITY_DOMAIN.",
			},
			"api_key": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				Description: "API key for `cluster_api_key` / `helios_api_key`. Env: COHESITY_API_KEY.",
			},
			"helios_url": schema.StringAttribute{
				Optional:    true,
				Description: "Helios base URL. Default `https://helios.cohesity.com`. Env: COHESITY_HELIOS_URL.",
			},
			"access_cluster_id": schema.StringAttribute{
				Optional:    true,
				Description: "clusterId Helios should proxy calls to. Required for `helios_api_key`. Env: COHESITY_ACCESS_CLUSTER_ID.",
			},
			"insecure": schema.BoolAttribute{
				Optional:    true,
				Description: "Skip TLS verification (like `curl -k`). Env: COHESITY_INSECURE=true.",
			},
		},
	}
}

func strOrEnv(v types.String, env string) string {
	if !v.IsNull() && !v.IsUnknown() {
		return v.ValueString()
	}
	return os.Getenv(env)
}

func (p *CohesityProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var cfg providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Values coming from other resources may be unknown at plan time; defer.
	for name, v := range map[string]types.String{
		"auth_method": cfg.AuthMethod, "cluster_vip": cfg.ClusterVIP, "username": cfg.Username,
		"password": cfg.Password, "api_key": cfg.APIKey, "helios_url": cfg.HeliosURL,
		"access_cluster_id": cfg.AccessClusterID,
	} {
		if v.IsUnknown() {
			resp.Diagnostics.AddAttributeError(path.Root(name), "Unknown provider value",
				"The provider cannot be configured with a value that is unknown until apply.")
		}
	}
	if resp.Diagnostics.HasError() {
		return
	}

	insecure := os.Getenv("COHESITY_INSECURE") == "true"
	if !cfg.Insecure.IsNull() {
		insecure = cfg.Insecure.ValueBool()
	}

	c, err := client.New(client.Config{
		AuthMethod:      strOrEnv(cfg.AuthMethod, "COHESITY_AUTH_METHOD"),
		ClusterVIP:      strOrEnv(cfg.ClusterVIP, "COHESITY_CLUSTER_VIP"),
		Username:        strOrEnv(cfg.Username, "COHESITY_USERNAME"),
		Password:        strOrEnv(cfg.Password, "COHESITY_PASSWORD"),
		Domain:          strOrEnv(cfg.Domain, "COHESITY_DOMAIN"),
		APIKey:          strOrEnv(cfg.APIKey, "COHESITY_API_KEY"),
		HeliosURL:       strOrEnv(cfg.HeliosURL, "COHESITY_HELIOS_URL"),
		AccessClusterID: strOrEnv(cfg.AccessClusterID, "COHESITY_ACCESS_CLUSTER_ID"),
		Insecure:        insecure,
	})
	if err != nil {
		resp.Diagnostics.AddError("Invalid Cohesity provider configuration", err.Error())
		return
	}
	resp.ResourceData = c
	resp.DataSourceData = c
	resp.ActionData = c
}

// Actions are one-shot operations (Terraform 1.14+): they run, report progress and leave nothing in state.
func (p *CohesityProvider) Actions(_ context.Context) []func() action.Action {
	return []func() action.Action{
		NewRecoverAzureVMsAction,
		NewRecoverAWSVMsAction,
	}
}

func (p *CohesityProvider) Resources(_ context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		NewProtectionGroupResource, NewProtectionGroupMemberResource,

		NewAzureSourceResource,
		NewAWSSourceResource,
		NewPolicyResource,
		NewExternalTargetResource, NewRemoteClusterResource,
	}
}

func (p *CohesityProvider) DataSources(_ context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		NewPolicyDataSource,
		NewStorageDomainDataSource,
		NewAzureVMDataSource,
		NewAWSSourceDataSource,
		NewAWSVMDataSource,
		NewAWSTagDataSource,
		NewExternalTargetDataSource, NewRemoteClusterDataSource, NewSourceObjectDataSource,
	}
}

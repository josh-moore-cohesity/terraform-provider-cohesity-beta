package provider

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"terraform-provider-cohesity/internal/client"
)

// ---------------------------------------------------------------- policy

type policyDS struct{ c *client.Client }

type policyDSModel struct {
	Name                 types.String `tfsdk:"name"`
	ID                   types.String `tfsdk:"id"`
	IsCloudArchiveDirect types.Bool   `tfsdk:"is_cloud_archive_direct"`
}

func NewPolicyDataSource() datasource.DataSource { return &policyDS{} }

func (d *policyDS) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_policy"
}

func (d *policyDS) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Looks up a protection policy by name (GET v2 data-protect/policies).",
		Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{Required: true},
			"id":   schema.StringAttribute{Computed: true},
			"is_cloud_archive_direct": schema.BoolAttribute{
				Computed:    true,
				Description: "True when the policy's primary backup target is an archival target (CloudArchiveDirect). Groups using such a policy must omit `storage_domain_id`.",
			},
		},
	}
}

func (d *policyDS) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (d *policyDS) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m policyDSModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var out map[string]any
	if err := d.c.Do(ctx, "GET", "v2", "data-protect/policies", nil, &out); err != nil {
		resp.Diagnostics.AddError("Listing policies failed", err.Error())
		return
	}
	for _, p := range asSlice(out["policies"]) {
		if asString(dig(p, "name")) == m.Name.ValueString() {
			m.ID = types.StringValue(asString(dig(p, "id")))
			m.IsCloudArchiveDirect = types.BoolValue(
				asString(dig(p, "backupPolicy", "regular", "primaryBackupTarget", "targetType")) == "Archival")
			resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
			return
		}
	}
	resp.Diagnostics.AddError("Policy not found", fmt.Sprintf("no policy named %q", m.Name.ValueString()))
}

// ---------------------------------------------------------- storage domain

type storageDomainDS struct{ c *client.Client }

type storageDomainDSModel struct {
	Name types.String `tfsdk:"name"`
	ID   types.Int64  `tfsdk:"id"`
}

func NewStorageDomainDataSource() datasource.DataSource { return &storageDomainDS{} }

func (d *storageDomainDS) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_storage_domain"
}

func (d *storageDomainDS) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Looks up a storage domain (view box) by name (GET v1 viewBoxes).",
		Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{Required: true},
			"id":   schema.Int64Attribute{Computed: true},
		},
	}
}

func (d *storageDomainDS) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (d *storageDomainDS) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m storageDomainDSModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var out []any
	if err := d.c.Do(ctx, "GET", "v1", "viewBoxes", nil, &out); err != nil {
		resp.Diagnostics.AddError("Listing storage domains failed", err.Error())
		return
	}
	for _, v := range out {
		if asString(dig(v, "name")) == m.Name.ValueString() {
			id, _ := asInt64(dig(v, "id"))
			m.ID = types.Int64Value(id)
			resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
			return
		}
	}
	resp.Diagnostics.AddError("Storage domain not found", fmt.Sprintf("no storage domain named %q", m.Name.ValueString()))
}

// ---------------------------------------------------------------- azure vm

type azureVMDS struct{ c *client.Client }

type azureVMDSModel struct {
	SourceName types.String `tfsdk:"source_name"`
	VMName     types.String `tfsdk:"vm_name"`
	SourceID   types.Int64  `tfsdk:"source_id"`
	ObjectID   types.Int64  `tfsdk:"object_id"`
}

func NewAzureVMDataSource() datasource.DataSource { return &azureVMDS{} }

func (d *azureVMDS) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_azure_vm"
}

func (d *azureVMDS) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Finds an Azure VM's protection object ID under a registered Azure source.",
		Attributes: map[string]schema.Attribute{
			"source_name": schema.StringAttribute{Required: true, Description: "Registered Azure source name in Cohesity."},
			"vm_name":     schema.StringAttribute{Required: true},
			"source_id":   schema.Int64Attribute{Computed: true},
			"object_id":   schema.Int64Attribute{Computed: true, Description: "Pass to `cohesity_protection_group.azure_params.vm_object_ids`."},
		},
	}
}

func (d *azureVMDS) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (d *azureVMDS) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m azureVMDSModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}

	srcID, err := findSourceID(ctx, d.c, "kAzure", m.SourceName.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Azure source lookup failed", err.Error())
		return
	}

	q := url.Values{}
	q.Set("environments", "kAzure")
	q.Set("azureObjectTypes", "kVirtualMachine")
	q.Set("sourceIds", fmt.Sprint(srcID))
	q.Set("searchString", m.VMName.ValueString())
	var out map[string]any
	if err := d.c.Do(ctx, "GET", "v2", "data-protect/search/objects?"+q.Encode(), nil, &out); err != nil {
		resp.Diagnostics.AddError("VM search failed", err.Error())
		return
	}
	for _, o := range asSlice(out["objects"]) {
		if asString(dig(o, "name")) != m.VMName.ValueString() {
			continue
		}
		infos := asSlice(dig(o, "objectProtectionInfos"))
		if len(infos) == 0 {
			continue
		}
		if id, ok := asInt64(dig(infos[0], "objectId")); ok {
			m.SourceID = types.Int64Value(srcID)
			m.ObjectID = types.Int64Value(id)
			resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
			return
		}
	}
	resp.Diagnostics.AddError("VM not found",
		fmt.Sprintf("no Azure VM named %q under source %q", m.VMName.ValueString(), m.SourceName.ValueString()))
}

// findSourceID returns the protection-source ID of a registered source in the
// given environment (kAzure, kAWS, ...) by name, case-insensitively
// (v1 protectionSources/registrationInfo).
func findSourceID(ctx context.Context, c *client.Client, env, name string) (int64, error) {
	var out map[string]any
	if err := c.Do(ctx, "GET", "v1", "protectionSources/registrationInfo?environments="+env, nil, &out); err != nil {
		return 0, err
	}
	for _, n := range asSlice(out["rootNodes"]) {
		if strings.EqualFold(asString(dig(n, "rootNode", "name")), name) {
			if id, ok := asInt64(dig(n, "rootNode", "id")); ok {
				return id, nil
			}
		}
	}
	return 0, fmt.Errorf("no registered %s source named %q", env, name)
}

// sourceNameByID is best-effort: "" if it can't be determined.
func sourceNameByID(ctx context.Context, c *client.Client, env string, id int64) string {
	var out map[string]any
	if err := c.Do(ctx, "GET", "v1", "protectionSources/registrationInfo?environments="+env, nil, &out); err != nil {
		return ""
	}
	for _, n := range asSlice(out["rootNodes"]) {
		if got, ok := asInt64(dig(n, "rootNode", "id")); ok && got == id {
			return asString(dig(n, "rootNode", "name"))
		}
	}
	return ""
}

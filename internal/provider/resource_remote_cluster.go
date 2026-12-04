package provider

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	dsschema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"terraform-provider-cohesity/internal/client"
)

var (
	_ resource.Resource                   = &remoteCluster{}
	_ resource.ResourceWithImportState    = &remoteCluster{}
	_ resource.ResourceWithValidateConfig = &remoteCluster{}
)

// Shapes follow Cohesity's published v2 API reference for /remote-clusters
// (RegisterRemoteCluster / GetRemoteClusters / UpdateRemoteCluster / DeleteRemoteCluster).

var remotePurposes = []string{"Replication", "RemoteAccess"}

type remoteCluster struct{ c *client.Client }

func NewRemoteClusterResource() resource.Resource { return &remoteCluster{} }

type rcModel struct {
	ID                  types.Int64  `tfsdk:"id"`
	ClusterName         types.String `tfsdk:"cluster_name"`
	NodeAddresses       types.List   `tfsdk:"node_addresses"`
	Username            types.String `tfsdk:"username"`
	Password            types.String `tfsdk:"password"`
	Purpose             types.Set    `tfsdk:"purpose"`
	Description         types.String `tfsdk:"description"`
	NetworkInterface    types.String `tfsdk:"network_interface"`
	TLSEnabled          types.Bool   `tfsdk:"tls_enabled"`
	CompressionEnabled  types.Bool   `tfsdk:"compression_enabled"`
	EncryptionKey       types.String `tfsdk:"encryption_key"`
	AllEndpointsReached types.Bool   `tfsdk:"all_endpoints_reachable"`
	StorageDomainPairs  types.List   `tfsdk:"storage_domain_pairs"`
}

type sdPairModel struct {
	Local  types.Int64 `tfsdk:"local_storage_domain_id"`
	Remote types.Int64 `tfsdk:"remote_storage_domain_id"`
}

var sdPairType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"local_storage_domain_id": types.Int64Type, "remote_storage_domain_id": types.Int64Type,
}}

func (r *remoteCluster) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_remote_cluster"
}

func (r *remoteCluster) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A remote Cohesity cluster registered with this cluster (v2 `/remote-clusters`), typically as a replication " +
			"target: a policy's `replication_targets` refer to it by `id`. Registration is one-directional -- to replicate both ways, " +
			"register each cluster on the other. All attributes here edit in place. " +
			"The credentials are used to register; the cluster does not return them, so Terraform keeps them (sensitive) in state.",
		Attributes: map[string]schema.Attribute{
			"id": schema.Int64Attribute{
				Computed: true, PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
				Description: "The remote cluster's cluster ID (what `cohesity_policy.replication_targets[*].cluster_id` takes).",
			},
			"cluster_name": schema.StringAttribute{
				Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
				Description: "The remote cluster's own name, as it reports it.",
			},
			"node_addresses": schema.ListAttribute{
				Required: true, ElementType: types.StringType,
				Description: "VIPs or node IPs of the remote cluster. Hostnames are not supported.",
			},
			"username": schema.StringAttribute{Required: true, Description: "A user on the remote cluster with permission to register it."},
			"password": schema.StringAttribute{Required: true, Sensitive: true, Description: "That user's password; kept (sensitive) in Terraform state."},
			"purpose": schema.SetAttribute{
				Optional: true, Computed: true, ElementType: types.StringType,
				Default:     setdefault.StaticValue(types.SetValueMust(types.StringType, []attr.Value{types.StringValue("Replication")})),
				Description: "`Replication` and/or `RemoteAccess`. Default: Replication.",
			},
			"description":       schema.StringAttribute{Optional: true},
			"network_interface": schema.StringAttribute{Optional: true, Description: "Name of the local network interface used to reach the remote cluster."},
			"tls_enabled": schema.BoolAttribute{
				Optional:    true,
				Description: "Use TLS for replication traffic. Not sent (the cluster's default applies) when unset.",
			},
			"compression_enabled": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(true),
				Description: "Compress replication traffic (default true).",
			},
			"encryption_key": schema.StringAttribute{
				Optional: true, Sensitive: true,
				Description: "Replication encryption key. If unset, replication encryption is disabled. The same key must be configured on both clusters.",
			},
			"all_endpoints_reachable": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				Description: "Set when every node of the remote cluster is directly reachable from this cluster.",
			},
			"storage_domain_pairs": schema.ListNestedAttribute{
				Optional:    true,
				Description: "Which local storage domain replicates into which remote storage domain.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"local_storage_domain_id":  schema.Int64Attribute{Required: true},
					"remote_storage_domain_id": schema.Int64Attribute{Required: true},
				}},
			},
		},
	}
}

func (r *remoteCluster) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *remoteCluster) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	n, err := strconv.ParseInt(req.ID, 10, 64)
	if err != nil {
		resp.Diagnostics.AddError("Invalid import ID", "expected the numeric remote cluster ID (clusterId)")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), n)...)
}

func (r *remoteCluster) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m rcModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !m.Purpose.IsUnknown() && !m.Purpose.IsNull() {
		var ps []string
		if !m.Purpose.ElementsAs(ctx, &ps, false).HasError() {
			if len(ps) == 0 {
				resp.Diagnostics.AddAttributeError(path.Root("purpose"), "Invalid value", "purpose must not be empty")
			}
			for _, p := range ps {
				if !inList(p, remotePurposes...) {
					resp.Diagnostics.AddAttributeError(path.Root("purpose"), "Invalid value",
						fmt.Sprintf("%q is not valid; use one of: %s", p, strings.Join(remotePurposes, ", ")))
				}
			}
		}
	}
	if !m.NodeAddresses.IsUnknown() && !m.NodeAddresses.IsNull() && len(m.NodeAddresses.Elements()) == 0 {
		resp.Diagnostics.AddAttributeError(path.Root("node_addresses"), "Invalid value", "at least one node address is required")
	}
}

// body builds the request body from the model (used for register and, overlaid on a GET, for update).
func (r *remoteCluster) body(ctx context.Context, m rcModel) (map[string]any, error) {
	var addrs, purpose []string
	if d := m.NodeAddresses.ElementsAs(ctx, &addrs, false); d.HasError() {
		return nil, fmt.Errorf("reading node_addresses: %v", d)
	}
	if d := m.Purpose.ElementsAs(ctx, &purpose, false); d.HasError() {
		return nil, fmt.Errorf("reading purpose: %v", d)
	}
	rp := map[string]any{
		"compressionEnabled":    m.CompressionEnabled.ValueBool(),
		"allEndpointsReachable": m.AllEndpointsReached.ValueBool(),
	}
	if !m.EncryptionKey.IsNull() {
		rp["encryptionKey"] = m.EncryptionKey.ValueString()
	}
	if !m.StorageDomainPairs.IsNull() && !m.StorageDomainPairs.IsUnknown() {
		var pairs []sdPairModel
		if d := m.StorageDomainPairs.ElementsAs(ctx, &pairs, false); d.HasError() {
			return nil, fmt.Errorf("reading storage_domain_pairs: %v", d)
		}
		list := []any{}
		for _, p := range pairs {
			list = append(list, map[string]any{
				"localStorageDomainId": p.Local.ValueInt64(), "remoteStorageDomainId": p.Remote.ValueInt64(),
			})
		}
		rp["storageDomainPairs"] = list
	}
	body := map[string]any{
		"nodeAddresses":     addrs,
		"username":          m.Username.ValueString(),
		"password":          m.Password.ValueString(),
		"purpose":           purpose,
		"replicationParams": rp,
	}
	if m.Description.IsNull() {
		body["description"] = nil
	} else {
		body["description"] = m.Description.ValueString()
	}
	setIf(body, "networkInterface", m.NetworkInterface)
	if !m.TLSEnabled.IsNull() && !m.TLSEnabled.IsUnknown() {
		body["tlsEnabled"] = m.TLSEnabled.ValueBool()
	}
	return body, nil
}

// listRemote returns the registered remote clusters, optionally filtered to one cluster ID.
func listRemote(ctx context.Context, c *client.Client, id int64) ([]any, error) {
	ep := "remote-clusters"
	if id != 0 {
		ep += "?clusterIds=" + url.QueryEscape(strconv.FormatInt(id, 10))
	}
	var out map[string]any
	if err := c.Do(ctx, "GET", "v2", ep, nil, &out); err != nil {
		return nil, err
	}
	return asSlice(out["remoteClusters"]), nil
}

func (r *remoteCluster) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan rcModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body, err := r.body(ctx, plan)
	if err != nil {
		resp.Diagnostics.AddError("Building remote cluster request failed", err.Error())
		return
	}
	var out map[string]any
	if err := r.c.Do(ctx, "POST", "v2", "remote-clusters", body, &out); err != nil {
		resp.Diagnostics.AddError("Registering remote cluster failed", err.Error())
		return
	}
	id, ok := asInt64(out["clusterId"])
	if !ok { // fall back to finding it by node address
		all, err := listRemote(ctx, r.c, 0)
		if err != nil {
			resp.Diagnostics.AddError("Register succeeded but the cluster could not be looked up", err.Error())
			return
		}
		var addrs []string
		plan.NodeAddresses.ElementsAs(ctx, &addrs, false)
		for _, rc := range all {
			for _, a := range asSlice(dig(rc, "nodeAddresses")) {
				if len(addrs) > 0 && asString(a) == addrs[0] {
					if id, ok = asInt64(dig(rc, "clusterId")); ok {
						out, _ = rc.(map[string]any)
					}
				}
			}
		}
		if !ok {
			resp.Diagnostics.AddError("Register succeeded but response had no clusterId", fmt.Sprintf("%v", out))
			return
		}
	}
	plan.ID = types.Int64Value(id)
	plan.ClusterName = types.StringValue(asString(out["clusterName"]))
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *remoteCluster) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var st rcModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	all, err := listRemote(ctx, r.c, st.ID.ValueInt64())
	if err != nil {
		resp.Diagnostics.AddError("Reading remote cluster failed", err.Error())
		return
	}
	var g any
	for _, rc := range all { // the filter is honoured by the cluster; check anyway
		if id, ok := asInt64(dig(rc, "clusterId")); ok && id == st.ID.ValueInt64() {
			g = rc
		}
	}
	if g == nil {
		resp.State.RemoveResource(ctx) // unregistered out-of-band
		return
	}

	st.ClusterName = types.StringValue(asString(dig(g, "clusterName")))
	if as := asSlice(dig(g, "nodeAddresses")); len(as) > 0 {
		vals := []attr.Value{}
		for _, a := range as {
			vals = append(vals, types.StringValue(asString(a)))
		}
		st.NodeAddresses = types.ListValueMust(types.StringType, vals)
	}
	keepOrSet(&st.Username, asString(dig(g, "username")))
	if ps := asSlice(dig(g, "purpose")); len(ps) > 0 {
		vals := []attr.Value{}
		for _, p := range ps {
			vals = append(vals, types.StringValue(asString(p)))
		}
		st.Purpose = types.SetValueMust(types.StringType, vals)
	} else if st.Purpose.IsNull() {
		st.Purpose = types.SetValueMust(types.StringType, []attr.Value{types.StringValue("Replication")})
	}
	if d := asString(dig(g, "description")); d != "" || !st.Description.IsNull() {
		st.Description = types.StringValue(d)
	}
	keepOrSet(&st.NetworkInterface, asString(dig(g, "networkInterface")))
	if b, ok := dig(g, "tlsEnabled").(bool); ok && !st.TLSEnabled.IsNull() {
		st.TLSEnabled = types.BoolValue(b) // only tracked when configured, so an unset value never shows drift
	}

	rp := dig(g, "replicationParams")
	if b, ok := dig(rp, "compressionEnabled").(bool); ok {
		st.CompressionEnabled = types.BoolValue(b)
	} else if st.CompressionEnabled.IsNull() {
		st.CompressionEnabled = types.BoolValue(true)
	}
	if b, ok := dig(rp, "allEndpointsReachable").(bool); ok {
		st.AllEndpointsReached = types.BoolValue(b)
	} else if st.AllEndpointsReached.IsNull() {
		st.AllEndpointsReached = types.BoolValue(false)
	}
	var pairs []sdPairModel
	for _, p := range asSlice(dig(rp, "storageDomainPairs")) {
		l, _ := asInt64(dig(p, "localStorageDomainId"))
		rm, _ := asInt64(dig(p, "remoteStorageDomainId"))
		pairs = append(pairs, sdPairModel{Local: types.Int64Value(l), Remote: types.Int64Value(rm)})
	}
	if len(pairs) == 0 && st.StorageDomainPairs.IsNull() {
		st.StorageDomainPairs = types.ListNull(sdPairType)
	} else {
		l, d := types.ListValueFrom(ctx, sdPairType, pairs)
		resp.Diagnostics.Append(d...)
		st.StorageDomainPairs = l
	}
	// password and encryption_key are never returned; keep state.
	resp.Diagnostics.Append(resp.State.Set(ctx, &st)...)
}

func (r *remoteCluster) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, st rcModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	all, err := listRemote(ctx, r.c, st.ID.ValueInt64())
	if err != nil {
		resp.Diagnostics.AddError("Reading remote cluster before update failed", err.Error())
		return
	}
	var cur map[string]any
	for _, rc := range all {
		if id, ok := asInt64(dig(rc, "clusterId")); ok && id == st.ID.ValueInt64() {
			cur, _ = rc.(map[string]any)
		}
	}
	if cur == nil {
		resp.Diagnostics.AddError("Remote cluster not found", fmt.Sprintf("remote cluster %d no longer exists; run terraform refresh", st.ID.ValueInt64()))
		return
	}
	body, err := r.body(ctx, plan)
	if err != nil {
		resp.Diagnostics.AddError("Building remote cluster request failed", err.Error())
		return
	}
	// Overlay the managed fields onto what the cluster has, so anything we don't model survives.
	body = deepMerge(cur, body)
	if err := r.c.Do(ctx, "PUT", "v2", fmt.Sprintf("remote-clusters/%d", st.ID.ValueInt64()), body, nil); err != nil {
		resp.Diagnostics.AddError("Updating remote cluster failed", err.Error())
		return
	}
	plan.ID = st.ID
	plan.ClusterName = st.ClusterName
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *remoteCluster) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var st rcModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.Do(ctx, "DELETE", "v2", fmt.Sprintf("remote-clusters/%d", st.ID.ValueInt64()), nil, nil); err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Unregistering remote cluster failed", err.Error())
	}
}

// remoteClusterNames maps clusterId -> clusterName (policies need both).
func remoteClusterNames(ctx context.Context, c *client.Client) (map[int64]string, error) {
	all, err := listRemote(ctx, c, 0)
	if err != nil {
		return nil, fmt.Errorf("listing remote clusters: %w", err)
	}
	out := map[int64]string{}
	for _, rc := range all {
		if id, ok := asInt64(dig(rc, "clusterId")); ok {
			out[id] = asString(dig(rc, "clusterName"))
		}
	}
	return out, nil
}

// ------------------------------------------------------------ data source

type remoteClusterDS struct{ c *client.Client }

type remoteClusterDSModel struct {
	Name          types.String `tfsdk:"name"`
	ID            types.Int64  `tfsdk:"id"`
	NodeAddresses types.List   `tfsdk:"node_addresses"`
}

func NewRemoteClusterDataSource() datasource.DataSource { return &remoteClusterDS{} }

func (d *remoteClusterDS) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_remote_cluster"
}

func (d *remoteClusterDS) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = dsschema.Schema{
		Description: "Looks up an already-registered remote cluster by its cluster name, e.g. to reference it in " +
			"`cohesity_policy.replication_targets` without managing the registration.",
		Attributes: map[string]dsschema.Attribute{
			"name":           dsschema.StringAttribute{Required: true, Description: "The remote cluster's name."},
			"id":             dsschema.Int64Attribute{Computed: true, Description: "Its cluster ID."},
			"node_addresses": dsschema.ListAttribute{Computed: true, ElementType: types.StringType},
		},
	}
}

func (d *remoteClusterDS) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (d *remoteClusterDS) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m remoteClusterDSModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	all, err := listRemote(ctx, d.c, 0)
	if err != nil {
		resp.Diagnostics.AddError("Listing remote clusters failed", err.Error())
		return
	}
	var names []string
	for _, rc := range all {
		n := asString(dig(rc, "clusterName"))
		names = append(names, n)
		if n != m.Name.ValueString() {
			continue
		}
		id, ok := asInt64(dig(rc, "clusterId"))
		if !ok {
			continue
		}
		m.ID = types.Int64Value(id)
		vals := []attr.Value{}
		for _, a := range asSlice(dig(rc, "nodeAddresses")) {
			vals = append(vals, types.StringValue(asString(a)))
		}
		m.NodeAddresses = types.ListValueMust(types.StringType, vals)
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
		return
	}
	resp.Diagnostics.AddError("Remote cluster not found",
		fmt.Sprintf("no remote cluster named %q (registered: %s)", m.Name.ValueString(), strings.Join(names, ", ")))
}

package provider

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"terraform-provider-cohesity/internal/client"
)

// cohesity_source_object finds a node (resource group, virtual network, subnet, VPC, region, ...) in a registered
// source's tree by name. The recovery actions take these node IDs for "recover to a new location".

type sourceObjectDS struct{ c *client.Client }

type sourceObjectDSModel struct {
	Environment types.String `tfsdk:"environment"`
	SourceName  types.String `tfsdk:"source_name"`
	Name        types.String `tfsdk:"name"`
	Type        types.String `tfsdk:"type"`
	ID          types.Int64  `tfsdk:"id"`
	SourceID    types.Int64  `tfsdk:"source_id"`
}

func NewSourceObjectDataSource() datasource.DataSource { return &sourceObjectDS{} }

func (d *sourceObjectDS) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_source_object"
}

func (d *sourceObjectDS) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Finds a node in a registered source's tree by name and returns its ID: a resource group, virtual network, subnet, " +
			"storage account, region, VPC, security group, key pair, ... (anything shown under the source in Cohesity). " +
			"Used to fill `new_location` in the recovery actions, and to find the object IDs of S3 buckets, RDS instances and Redshift clusters for " +
			"`cohesity_protection_group` (`object_ids`; whether the node ID is the ID those groups take is unverified). The match is case-insensitive; if several nodes share the name, " +
			"set `type` to say which. If nothing matches, the error lists the node types found under the source.",
		Attributes: map[string]schema.Attribute{
			"environment": schema.StringAttribute{Required: true, Description: "`kAzure` or `kAWS`."},
			"source_name": schema.StringAttribute{Required: true, Description: "The registered source's name."},
			"name":        schema.StringAttribute{Required: true, Description: "The node's name as shown under the source."},
			"type": schema.StringAttribute{
				Optional: true, Computed: true,
				Description: "The node type (e.g. `kResourceGroup`, `kVirtualNetwork`, `kSubnet`, `kVPC`, `kRegion`) -- as reported by the cluster, " +
					"in the source's own type field. Set it to disambiguate; it is filled in on a match.",
			},
			"id":        schema.Int64Attribute{Computed: true, Description: "The node's ID."},
			"source_id": schema.Int64Attribute{Computed: true, Description: "The source's ID."},
		},
	}
}

func (d *sourceObjectDS) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

type srcNodeInfo struct {
	name, typ string
	id        int64
}

// collectNodes walks the tree to any depth. The node type lives under the environment's own key
// (azureProtectionSource.type / awsProtectionSource.type), so look at the one that matches.
func collectNodes(nodes []any, env string, out *[]srcNodeInfo) {
	key := "azureProtectionSource"
	if env == "kAWS" {
		key = "awsProtectionSource"
	}
	for _, n := range nodes {
		if id, ok := asInt64(dig(n, "protectionSource", "id")); ok {
			*out = append(*out, srcNodeInfo{
				name: asString(dig(n, "protectionSource", "name")),
				typ:  asString(dig(n, "protectionSource", key, "type")),
				id:   id,
			})
		}
		collectNodes(asSlice(dig(n, "nodes")), env, out)
	}
}

func (d *sourceObjectDS) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m sourceObjectDSModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	env := m.Environment.ValueString()
	if env != "kAzure" && env != "kAWS" {
		resp.Diagnostics.AddAttributeError(path.Root("environment"), "Invalid value", `must be "kAzure" or "kAWS"`)
		return
	}
	srcID, err := findSourceID(ctx, d.c, env, m.SourceName.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Source lookup failed", err.Error())
		return
	}
	var roots []any
	if err := d.c.Do(ctx, "GET", "v1", "protectionSources?environments="+env, nil, &roots); err != nil {
		resp.Diagnostics.AddError("Reading the source tree failed", err.Error())
		return
	}
	var nodes []srcNodeInfo
	for _, r := range roots {
		if id, ok := asInt64(dig(r, "protectionSource", "id")); ok && id == srcID {
			collectNodes([]any{r}, env, &nodes)
		}
	}

	want, wantType := m.Name.ValueString(), strOr(m.Type)
	var matches []srcNodeInfo
	types_ := map[string]int{}
	var namesOfType []string
	for _, n := range nodes {
		if n.typ != "" {
			types_[n.typ]++
		}
		if wantType != "" && strings.EqualFold(n.typ, wantType) {
			namesOfType = append(namesOfType, n.name)
		}
		if strings.EqualFold(n.name, want) && (wantType == "" || strings.EqualFold(n.typ, wantType)) {
			matches = append(matches, n)
		}
	}
	switch len(matches) {
	case 1:
		m.ID = types.Int64Value(matches[0].id)
		m.Type = types.StringValue(matches[0].typ)
		m.SourceID = types.Int64Value(srcID)
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	case 0:
		var ts []string
		for t, n := range types_ {
			ts = append(ts, fmt.Sprintf("%s (%d)", t, n))
		}
		sort.Strings(ts)
		msg := fmt.Sprintf("no node named %q under %s source %q. Node types found: %s", want, env, m.SourceName.ValueString(), strings.Join(ts, ", "))
		if len(namesOfType) > 0 {
			sort.Strings(namesOfType)
			msg += fmt.Sprintf(". Names of type %s: %s", wantType, strings.Join(namesOfType, ", "))
		}
		resp.Diagnostics.AddError("Source object not found", msg)
	default:
		var ds []string
		for _, n := range matches {
			ds = append(ds, fmt.Sprintf("%s id %d", n.typ, n.id))
		}
		resp.Diagnostics.AddError("Ambiguous source object name",
			fmt.Sprintf("%d nodes are named %q (%s); set `type` to choose", len(matches), want, strings.Join(ds, ", ")))
	}
}

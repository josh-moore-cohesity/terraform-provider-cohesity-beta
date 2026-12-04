package provider

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"terraform-provider-cohesity/internal/client"
)

// ------------------------------------------------------------ aws source

type awsSourceDS struct{ c *client.Client }

type awsSourceDSModel struct {
	Name types.String `tfsdk:"name"`
	ID   types.Int64  `tfsdk:"id"`
}

func NewAWSSourceDataSource() datasource.DataSource { return &awsSourceDS{} }

func (d *awsSourceDS) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_aws_source"
}

func (d *awsSourceDS) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Looks up a registered AWS protection source by name (case-insensitive).",
		Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{Required: true},
			"id":   schema.Int64Attribute{Computed: true},
		},
	}
}

func (d *awsSourceDS) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (d *awsSourceDS) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m awsSourceDSModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, err := findSourceID(ctx, d.c, "kAWS", m.Name.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("AWS source lookup failed", err.Error())
		return
	}
	m.ID = types.Int64Value(id)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// ---------------------------------------------------------------- aws vm

type awsVMDS struct{ c *client.Client }

type awsVMDSModel struct {
	SourceName types.String `tfsdk:"source_name"`
	VMName     types.String `tfsdk:"vm_name"`
	SourceID   types.Int64  `tfsdk:"source_id"`
	ObjectID   types.Int64  `tfsdk:"object_id"`
}

func NewAWSVMDataSource() datasource.DataSource { return &awsVMDS{} }

func (d *awsVMDS) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_aws_vm"
}

func (d *awsVMDS) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Finds an EC2 instance's protection object ID under a registered AWS source. The name match is exact and case-insensitive; more than one match is an error.",
		Attributes: map[string]schema.Attribute{
			"source_name": schema.StringAttribute{Required: true, Description: "Registered AWS source name in Cohesity."},
			"vm_name":     schema.StringAttribute{Required: true},
			"source_id":   schema.Int64Attribute{Computed: true},
			"object_id":   schema.Int64Attribute{Computed: true, Description: "Pass to `cohesity_protection_group.aws_params.vm_object_ids`."},
		},
	}
}

func (d *awsVMDS) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (d *awsVMDS) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m awsVMDSModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	srcID, err := findSourceID(ctx, d.c, "kAWS", m.SourceName.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("AWS source lookup failed", err.Error())
		return
	}
	q := url.Values{}
	q.Set("environments", "kAWS")
	q.Set("sourceIds", fmt.Sprint(srcID))
	q.Set("searchString", m.VMName.ValueString()) // substring match; exact match is filtered below
	var out map[string]any
	if err := d.c.Do(ctx, "GET", "v2", "data-protect/search/objects?"+q.Encode(), nil, &out); err != nil {
		resp.Diagnostics.AddError("VM search failed", err.Error())
		return
	}
	var ids []int64
	for _, o := range asSlice(out["objects"]) {
		if !strings.EqualFold(asString(dig(o, "name")), m.VMName.ValueString()) {
			continue
		}
		if infos := asSlice(dig(o, "objectProtectionInfos")); len(infos) > 0 {
			if id, ok := asInt64(dig(infos[0], "objectId")); ok {
				ids = append(ids, id)
			}
		}
	}
	switch len(ids) {
	case 0:
		resp.Diagnostics.AddError("VM not found",
			fmt.Sprintf("no EC2 instance named %q under source %q", m.VMName.ValueString(), m.SourceName.ValueString()))
	case 1:
		m.SourceID = types.Int64Value(srcID)
		m.ObjectID = types.Int64Value(ids[0])
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	default:
		resp.Diagnostics.AddError("Ambiguous VM name",
			fmt.Sprintf("%d objects named %q under source %q (object IDs %v); refusing to guess", len(ids), m.VMName.ValueString(), m.SourceName.ValueString(), ids))
	}
}

// --------------------------------------------------------------- aws tag

type awsTagDS struct{ c *client.Client }

type awsTagDSModel struct {
	SourceName types.String `tfsdk:"source_name"`
	Name       types.String `tfsdk:"name"`
	ID         types.Int64  `tfsdk:"id"`
}

func NewAWSTagDataSource() datasource.DataSource { return &awsTagDS{} }

func (d *awsTagDS) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_aws_tag"
}

func (d *awsTagDS) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Resolves an AWS tag (as shown under the source in Cohesity) to the tag ID used by `include_tag_ids` / `exclude_tag_ids`. " +
			"If the name isn't found, the error lists the tags that are. The match is case-insensitive; none or several matches is an error " +
			"(a missed exclude tag would protect more than intended).",
		Attributes: map[string]schema.Attribute{
			"source_name": schema.StringAttribute{Required: true},
			"name":        schema.StringAttribute{Required: true, Description: "Tag node name exactly as it appears under the source."},
			"id":          schema.Int64Attribute{Computed: true},
		},
	}
}

func (d *awsTagDS) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

type tagNode struct {
	name string
	id   int64
}

// collectTags walks the source tree to any depth (the HCL version had to
// flatten a fixed 7 levels) and gathers every kTag node.
func collectTags(nodes []any, out *[]tagNode) {
	for _, n := range nodes {
		if asString(dig(n, "protectionSource", "awsProtectionSource", "type")) == "kTag" {
			if id, ok := asInt64(dig(n, "protectionSource", "id")); ok {
				*out = append(*out, tagNode{name: asString(dig(n, "protectionSource", "name")), id: id})
			}
		}
		collectTags(asSlice(dig(n, "nodes")), out)
	}
}

func (d *awsTagDS) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m awsTagDSModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	srcID, err := findSourceID(ctx, d.c, "kAWS", m.SourceName.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("AWS source lookup failed", err.Error())
		return
	}
	var roots []any
	if err := d.c.Do(ctx, "GET", "v1", "protectionSources?environments=kAWS", nil, &roots); err != nil {
		resp.Diagnostics.AddError("Reading AWS source tree failed", err.Error())
		return
	}
	var tags []tagNode
	for _, r := range roots {
		if id, ok := asInt64(dig(r, "protectionSource", "id")); ok && id == srcID {
			collectTags([]any{r}, &tags)
		}
	}

	var matches []tagNode
	var names []string
	for _, t := range tags {
		names = append(names, t.name)
		if strings.EqualFold(t.name, m.Name.ValueString()) {
			matches = append(matches, t)
		}
	}
	switch len(matches) {
	case 1:
		m.ID = types.Int64Value(matches[0].id)
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	case 0:
		sort.Strings(names)
		resp.Diagnostics.AddError("Tag not found",
			fmt.Sprintf("no tag named %q under AWS source %q. Tags found: %v", m.Name.ValueString(), m.SourceName.ValueString(), names))
	default:
		resp.Diagnostics.AddError("Ambiguous tag name",
			fmt.Sprintf("%d tag nodes are named %q (IDs %v); use the numeric ID directly in include_tag_ids / exclude_tag_ids",
				len(matches), m.Name.ValueString(), matches))
	}
}

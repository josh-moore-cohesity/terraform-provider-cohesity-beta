package provider

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"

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
	_ resource.Resource                = &protectionGroupMember{}
	_ resource.ResourceWithImportState = &protectionGroupMember{}
)

// cohesity_protection_group_member is the additive counterpart of `vm_object_ids` on cohesity_protection_group:
// one resource per VM / instance, touching only that entry of the group's object list. The API has no endpoint for
// a single member, so each change is a GET of the group, an edit of `objects`, and a PUT of the whole group --
// two members of one group applied in parallel would race, hence the per-group lock (shared with the group
// resource's own update). The lock is process-wide, which is enough: Terraform runs one provider process per run.

var pgLocks sync.Map // group ID -> *sync.Mutex

// lockGroup serializes read-modify-write cycles on one group; call the returned func to release.
func lockGroup(id string) func() {
	m, _ := pgLocks.LoadOrStore(id, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// pgObjectParams returns the map under which a group keeps its `objects` list: the nativeProtectionTypeParams of
// azureParams, or the params of the AWS protection type (awsParamKeys). Other environments and Azure protection
// types are not modeled.
func pgObjectParams(g map[string]any) (map[string]any, error) {
	env := asString(g["environment"])
	var p any
	switch env {
	case "kAzure":
		t := asString(dig(g, "azureParams", "protectionType"))
		if t == "" {
			t = "kNative"
		}
		key, ok := azureParamKeys[t]
		if !ok {
			return nil, fmt.Errorf("Azure protection type %q is not supported (use kNative or kSnapshotManager)", t)
		}
		p = dig(g, "azureParams", key)
	case "kAWS":
		t := asString(dig(g, "awsParams", "protectionType"))
		if t == "" {
			t = "kNative"
		}
		key, ok := awsParamKeys[t]
		if !ok {
			return nil, fmt.Errorf("AWS protection type %q is not supported (use one of kNative, kAgent, kSnapshotManager)", t)
		}
		p = dig(g, "awsParams", key)
	default:
		w, ok := awsWorkloads[env]
		if !ok {
			return nil, fmt.Errorf("environment %q is not supported (only %s)", env, strings.Join(pgEnvironments, ", "))
		}
		p = dig(g, "awsParams", w.Key)
	}
	m, ok := p.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the group has no %s protection settings to add objects to", env)
	}
	return m, nil
}

func hasObject(objs []any, id int64) bool {
	for _, o := range objs {
		if n, ok := asInt64(dig(o, "id")); ok && n == id {
			return true
		}
	}
	return false
}

// addObject appends {id} to the group's objects unless it is already there, and says whether it changed anything.
func addObject(g map[string]any, id int64) (bool, error) {
	p, err := pgObjectParams(g)
	if err != nil {
		return false, err
	}
	objs := asSlice(p["objects"])
	if hasObject(objs, id) {
		return false, nil
	}
	p["objects"] = append(append([]any{}, objs...), map[string]any{"id": id})
	return true, nil
}

// removeObject drops the object from the group (and with it any per-object settings), and says whether it was there.
func removeObject(g map[string]any, id int64) (bool, error) {
	p, err := pgObjectParams(g)
	if err != nil {
		return false, err
	}
	objs := asSlice(p["objects"])
	if !hasObject(objs, id) {
		return false, nil
	}
	kept := []any{}
	for _, o := range objs {
		if n, ok := asInt64(dig(o, "id")); ok && n == id {
			continue
		}
		kept = append(kept, o)
	}
	p["objects"] = kept
	return true, nil
}

// leavesGroupEmpty reports whether g (after a removal) protects nothing: no objects and, for AWS groups that support
// tags (all but AWS kAgent), no include tags either (tags are not modeled for Azure but can be set on the cluster).
func leavesGroupEmpty(g map[string]any) bool {
	p, err := pgObjectParams(g)
	if err != nil || len(asSlice(p["objects"])) > 0 {
		return false
	}
	if key := groupTagKey(g); key != "" && len(asSlice(p[key])) > 0 {
		return false
	}
	return true
}

// groupTagKey is the key under the group's params that holds its include tag groups, "" if its type has no tag selection.
func groupTagKey(g map[string]any) string {
	env := asString(g["environment"])
	if w, ok := awsWorkloads[env]; ok {
		return w.IncludeTag
	}
	if env == "kAWS" && asString(dig(g, "awsParams", "protectionType")) == "kAgent" {
		return ""
	}
	return "vmTagIds"
}

type protectionGroupMember struct{ c *client.Client }

func NewProtectionGroupMemberResource() resource.Resource { return &protectionGroupMember{} }

type pgMemberModel struct {
	ID       types.String `tfsdk:"id"`
	GroupID  types.String `tfsdk:"protection_group_id"`
	ObjectID types.Int64  `tfsdk:"object_id"`
}

func (r *protectionGroupMember) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_protection_group_member"
}

func (r *protectionGroupMember) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Adds one VM / instance to an existing protection group, leaving the rest of the group's object list alone. " +
			"Use it instead of `vm_object_ids` on `cohesity_protection_group` (omit that attribute) when the list is built up from several " +
			"places, or when other tools also add objects to the group. Do not combine both on the same group: the group's authoritative " +
			"list would remove the members. Works for Azure (`kNative`, `kSnapshotManager`), AWS EC2 (`kNative`, `kAgent`, `kSnapshotManager`), S3, Redshift and RDS groups. " +
			"Destroying the resource removes the object from the group (and any per-object settings it had there). " +
			"An object that is already in the group is adopted without a change, and is then removed on destroy. " +
			"A group cannot be empty: the last object is never removed (a warning is shown instead), so create the group with `initial_vm_object_ids`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
				Description:   "`<protection_group_id>/<object_id>`",
			},
			"protection_group_id": schema.StringAttribute{
				Required:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Description:   "ID of the protection group (`cohesity_protection_group.x.id`). Cannot be changed.",
			},
			"object_id": schema.Int64Attribute{
				Required:      true,
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
				Description:   "Object ID of the VM / instance / bucket / cluster / database (`data.cohesity_azure_vm` / `data.cohesity_aws_vm` `object_id`, or `data.cohesity_source_object` `id`). Cannot be changed.",
			},
		},
	}
}

func (r *protectionGroupMember) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

// ImportState takes `<protection_group_id>/<object_id>`.
func (r *protectionGroupMember) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	i := strings.LastIndex(req.ID, "/")
	if i <= 0 {
		resp.Diagnostics.AddError("Invalid import ID", "Use <protection_group_id>/<object_id>.")
		return
	}
	oid, err := strconv.ParseInt(req.ID[i+1:], 10, 64)
	if err != nil {
		resp.Diagnostics.AddError("Invalid import ID", fmt.Sprintf("%q is not a number; use <protection_group_id>/<object_id>.", req.ID[i+1:]))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("protection_group_id"), req.ID[:i])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("object_id"), oid)...)
}

func groupEndpoint(id string) string { return "data-protect/protection-groups/" + id }

func (r *protectionGroupMember) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan pgMemberModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	gid, oid := plan.GroupID.ValueString(), plan.ObjectID.ValueInt64()
	defer lockGroup(gid)()

	var g map[string]any
	if err := r.c.Do(ctx, "GET", "v2", groupEndpoint(gid), nil, &g); err != nil {
		resp.Diagnostics.AddError("Reading protection group failed", err.Error())
		return
	}
	changed, err := addObject(g, oid)
	if err != nil {
		resp.Diagnostics.AddError("Cannot add the object to the protection group", err.Error())
		return
	}
	if changed {
		if err := r.c.Do(ctx, "PUT", "v2", groupEndpoint(gid), g, nil); err != nil {
			resp.Diagnostics.AddError("Adding the object to the protection group failed", err.Error())
			return
		}
	}
	plan.ID = types.StringValue(fmt.Sprintf("%s/%d", gid, oid))
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *protectionGroupMember) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var st pgMemberModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var g map[string]any
	if err := r.c.Do(ctx, "GET", "v2", groupEndpoint(st.GroupID.ValueString()), nil, &g); err != nil {
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx) // the group is gone, so is its member
			return
		}
		resp.Diagnostics.AddError("Reading protection group failed", err.Error())
		return
	}
	p, err := pgObjectParams(g)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read the protection group's objects", err.Error())
		return
	}
	if !hasObject(asSlice(p["objects"]), st.ObjectID.ValueInt64()) {
		resp.State.RemoveResource(ctx) // removed from the group elsewhere -> plan will add it back
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &st)...)
}

// Update is never reached with a change: both attributes force replacement.
func (r *protectionGroupMember) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan pgMemberModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *protectionGroupMember) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var st pgMemberModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	gid := st.GroupID.ValueString()
	defer lockGroup(gid)()

	var g map[string]any
	if err := r.c.Do(ctx, "GET", "v2", groupEndpoint(gid), nil, &g); err != nil {
		if !client.IsNotFound(err) {
			resp.Diagnostics.AddError("Reading protection group failed", err.Error())
		}
		return
	}
	changed, err := removeObject(g, st.ObjectID.ValueInt64())
	if err != nil {
		resp.Diagnostics.AddError("Cannot remove the object from the protection group", err.Error())
		return
	}
	if changed && leavesGroupEmpty(g) {
		// A group cannot exist with nothing to protect, so the cluster would refuse this PUT. This is the normal case when
		// the whole configuration is destroyed (the group is deleted right after its members).
		resp.Diagnostics.AddWarning("Object left in the protection group",
			fmt.Sprintf("Object %d is the last one protected by group %s, and a group cannot be empty, so it was not removed from the group. "+
				"It stays protected until the group is deleted or another object is added.", st.ObjectID.ValueInt64(), gid))
		return
	}
	if changed {
		if err := r.c.Do(ctx, "PUT", "v2", groupEndpoint(gid), g, nil); err != nil {
			resp.Diagnostics.AddError("Removing the object from the protection group failed", err.Error())
		}
	}
}

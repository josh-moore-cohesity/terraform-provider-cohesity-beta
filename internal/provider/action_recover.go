package provider

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"

	"terraform-provider-cohesity/internal/client"
)

// Recovery is modelled as Terraform *actions* (Terraform 1.14+), not resources: a recovery is something you do once,
// it has no lifecycle to read back, update or delete, and it must never re-run just because a plan was applied again.
//
// Request shapes follow Cohesity's published v2 API reference: POST /data-protect/recoveries (CreateRecoveryRequest ->
// azureParams / awsParams -> recoverVmParams -> azureTargetParams / awsTargetParams), GET /data-protect/recoveries/{id}
// for status, and GET /data-protect/objects/{id}/snapshots to find the snapshot to recover from.

var (
	_ action.Action                   = &recoverAzureVMs{}
	_ action.ActionWithConfigure      = &recoverAzureVMs{}
	_ action.ActionWithValidateConfig = &recoverAzureVMs{}
	_ action.Action                   = &recoverAWSVMs{}
	_ action.ActionWithConfigure      = &recoverAWSVMs{}
	_ action.ActionWithValidateConfig = &recoverAWSVMs{}
)

// ------------------------------------------------------------ shared logic

// recoverOpts is the part of a recovery request both clouds share.
type recoverOpts struct {
	name            string
	objectIDs       []int64
	pgID            string
	at              *time.Time
	powerOn         bool
	continueOnError bool
	prefix, suffix  string
	wait            bool
	timeout, poll   time.Duration
}

func boolOr(v types.Bool, def bool) bool {
	if v.IsNull() || v.IsUnknown() {
		return def
	}
	return v.ValueBool()
}

func intOr(v types.Int64, def int64) int64 {
	if v.IsNull() || v.IsUnknown() {
		return def
	}
	return v.ValueInt64()
}

func strOr(v types.String) string {
	if v.IsNull() || v.IsUnknown() {
		return ""
	}
	return v.ValueString()
}

func buildRecoverOpts(ctx context.Context, name types.String, ids types.List, pg, snapTime types.String,
	powerOn, cont types.Bool, prefix, suffix types.String, wait types.Bool, timeoutMin, pollSec types.Int64) (recoverOpts, error) {
	o := recoverOpts{
		name: name.ValueString(), pgID: strOr(pg), prefix: strOr(prefix), suffix: strOr(suffix),
		powerOn: boolOr(powerOn, true), continueOnError: boolOr(cont, false), wait: boolOr(wait, true),
		timeout: time.Duration(intOr(timeoutMin, 60)) * time.Minute, poll: time.Duration(intOr(pollSec, 15)) * time.Second,
	}
	if d := ids.ElementsAs(ctx, &o.objectIDs, false); d.HasError() {
		return o, fmt.Errorf("reading vm_object_ids: %v", d)
	}
	if s := strOr(snapTime); s != "" {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return o, fmt.Errorf("snapshot_time must be RFC 3339, e.g. 2026-03-01T02:00:00Z: %w", err)
		}
		o.at = &t
	}
	return o, nil
}

// validateRecoverCommon is the plan-time check shared by both actions. It skips anything still unknown.
func validateRecoverCommon(ctx context.Context, ids types.List, snapTime types.String, toOriginal types.Bool, hasLocation, locationUnknown bool,
	timeoutMin, pollSec types.Int64, add func(attr, msg string)) {
	if !ids.IsUnknown() && !ids.IsNull() {
		if len(ids.Elements()) == 0 {
			add("vm_object_ids", "at least one VM object ID is required")
		}
	}
	if known(snapTime) {
		if _, err := time.Parse(time.RFC3339, snapTime.ValueString()); err != nil {
			add("snapshot_time", "must be RFC 3339, e.g. 2026-03-01T02:00:00Z")
		}
	}
	if !toOriginal.IsUnknown() && !locationUnknown {
		if boolOr(toOriginal, false) == hasLocation {
			add("new_location", "set exactly one of `recover_to_original_location = true` (overwrites/replaces the original VMs' "+
				"location -- consider rename_prefix/rename_suffix) or a `new_location` block")
		}
	}
	if !timeoutMin.IsUnknown() && !timeoutMin.IsNull() && timeoutMin.ValueInt64() < 1 {
		add("timeout_minutes", "must be at least 1")
	}
	if !pollSec.IsUnknown() && !pollSec.IsNull() && pollSec.ValueInt64() < 1 {
		add("poll_interval_seconds", "must be at least 1")
	}
}

// pickSnapshot returns the newest snapshot of the object (at or before `at`, when given), optionally limited to one protection group.
func pickSnapshot(ctx context.Context, c *client.Client, objectID int64, pgID string, at *time.Time) (map[string]any, error) {
	ep := fmt.Sprintf("data-protect/objects/%d/snapshots", objectID)
	if pgID != "" {
		ep += "?protectionGroupIds=" + pgID
	}
	var out map[string]any
	if err := c.Do(ctx, "GET", "v2", ep, nil, &out); err != nil {
		return nil, fmt.Errorf("listing snapshots of object %d: %w", objectID, err)
	}
	var best map[string]any
	var bestTS int64
	for _, s := range asSlice(out["snapshots"]) {
		m, _ := s.(map[string]any)
		ts, ok := asInt64(m["snapshotTimestampUsecs"])
		if !ok || asString(m["id"]) == "" {
			continue
		}
		if at != nil && ts > at.UnixMicro() {
			continue
		}
		if best == nil || ts > bestTS {
			best, bestTS = m, ts
		}
	}
	if best == nil {
		when := ""
		if at != nil {
			when = " at or before " + at.Format(time.RFC3339)
		}
		return nil, fmt.Errorf("no snapshot of object %d%s%s", objectID, when, map[bool]string{true: " in protection group " + pgID, false: ""}[pgID != ""])
	}
	return best, nil
}

func snapshotObject(s map[string]any) map[string]any {
	o := map[string]any{"snapshotId": asString(s["id"])}
	for src, dst := range map[string]string{"protectionGroupId": "protectionGroupId", "protectionGroupName": "protectionGroupName", "snapshotTargetType": "snapshotTargetType"} {
		if v := asString(s[src]); v != "" {
			o[dst] = v
		}
	}
	return o
}

func ident(id int64) map[string]any { return map[string]any{"id": id} }

// identIf sets m[key] = {"id": n} when the optional ID is set.
func identIf(m map[string]any, key string, v types.Int64) {
	if !v.IsNull() && !v.IsUnknown() {
		m[key] = ident(v.ValueInt64())
	}
}

var recoveryDone = map[string]bool{"Succeeded": true, "SucceededWithWarning": true, "Failed": true, "Canceled": true, "Missed": true, "Skipped": true}

// runRecovery picks snapshots, submits the recovery and (optionally) waits for it to finish.
func runRecovery(ctx context.Context, c *client.Client, o recoverOpts, build func(objects []any) map[string]any, progress func(string)) error {
	objects := []any{}
	for _, id := range o.objectIDs {
		s, err := pickSnapshot(ctx, c, id, o.pgID, o.at)
		if err != nil {
			return err
		}
		ts, _ := asInt64(s["snapshotTimestampUsecs"])
		progress(fmt.Sprintf("object %d: recovering snapshot %s (taken %s)", id, asString(s["id"]), time.UnixMicro(ts).UTC().Format(time.RFC3339)))
		objects = append(objects, snapshotObject(s))
	}

	var created map[string]any
	if err := c.Do(ctx, "POST", "v2", "data-protect/recoveries", build(objects), &created); err != nil {
		return fmt.Errorf("creating recovery: %w", err)
	}
	id := asString(created["id"])
	if id == "" {
		return fmt.Errorf("recovery was accepted but the response had no id: %v", created)
	}
	progress(fmt.Sprintf("recovery %q started (id %s, status %s)", o.name, id, asString(created["status"])))
	if !o.wait {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	last := asString(created["status"])
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("recovery %s still %q after %s; it keeps running on the cluster (increase timeout_minutes to wait longer)", id, last, o.timeout)
		case <-time.After(o.poll):
		}
		var rec map[string]any
		if err := c.Do(ctx, "GET", "v2", "data-protect/recoveries/"+id, nil, &rec); err != nil {
			if ctx.Err() != nil {
				continue // the select above reports the timeout
			}
			return fmt.Errorf("reading recovery %s: %w", id, err)
		}
		status := asString(rec["status"])
		if status != last {
			progress(fmt.Sprintf("recovery %s: %s", id, status))
			last = status
		}
		if !recoveryDone[status] {
			continue
		}
		msgs := func(key string) string {
			var out []string
			for _, m := range asSlice(rec[key]) {
				out = append(out, asString(m))
			}
			return strings.Join(out, "; ")
		}
		switch status {
		case "Succeeded":
			return nil
		case "SucceededWithWarning":
			progress("warnings: " + msgs("warningMessages"))
			return nil
		default:
			return fmt.Errorf("recovery %s ended with status %s: %s", id, status, msgs("errorMessages"))
		}
	}
}

func commonRecoverAttrs() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"name": schema.StringAttribute{Required: true, Description: "Name of the recovery task as it appears in Cohesity (must be unique per cluster)."},
		"vm_object_ids": schema.ListAttribute{
			Required: true, ElementType: types.Int64Type,
			Description: "Object IDs of the VMs to recover (e.g. `data.cohesity_azure_vm.x.object_id`, `data.cohesity_aws_vm.x.object_id`).",
		},
		"protection_group_id": schema.StringAttribute{
			Optional:    true,
			Description: "Only use snapshots from this protection group (e.g. `cohesity_protection_group.x.id`). Default: any.",
		},
		"snapshot_time": schema.StringAttribute{
			Optional: true,
			Description: "RFC 3339 time, e.g. `2026-03-01T02:00:00Z`. Each VM is recovered from its newest snapshot taken at or before this time. " +
				"Default: the newest snapshot.",
		},
		"recover_to_original_location": schema.BoolAttribute{
			Optional: true,
			Description: "Recover to where the VMs were protected from. Set this **or** `new_location`, never both. " +
				"Use `rename_prefix`/`rename_suffix` if the originals still exist.",
		},
		"power_on":          schema.BoolAttribute{Optional: true, Description: "Power the recovered VMs on. Default true."},
		"continue_on_error": schema.BoolAttribute{Optional: true, Description: "Keep recovering the other VMs if one fails. Default false."},
		"rename_prefix":     schema.StringAttribute{Optional: true, Description: "Prefix added to each recovered VM's name."},
		"rename_suffix":     schema.StringAttribute{Optional: true, Description: "Suffix added to each recovered VM's name."},
		"wait": schema.BoolAttribute{
			Optional:    true,
			Description: "Wait for the recovery to finish and fail the action if it fails. Default true; false returns as soon as the cluster accepts it.",
		},
		"timeout_minutes":       schema.Int64Attribute{Optional: true, Description: "How long to wait. Default 60. The recovery keeps running on the cluster if this expires."},
		"poll_interval_seconds": schema.Int64Attribute{Optional: true, Description: "Status polling interval. Default 15."},
	}
}

// ------------------------------------------------------------ Azure VMs

type recoverAzureVMs struct{ c *client.Client }

func NewRecoverAzureVMsAction() action.Action { return &recoverAzureVMs{} }

type azureLocModel struct {
	SourceID               types.Int64 `tfsdk:"source_id"`
	ResourceGroupID        types.Int64 `tfsdk:"resource_group_id"`
	VirtualNetworkID       types.Int64 `tfsdk:"virtual_network_id"`
	SubnetID               types.Int64 `tfsdk:"subnet_id"`
	NetworkResourceGroupID types.Int64 `tfsdk:"network_resource_group_id"`
	StorageAccountID       types.Int64 `tfsdk:"storage_account_id"`
	StorageContainerID     types.Int64 `tfsdk:"storage_container_id"`
	StorageResourceGroupID types.Int64 `tfsdk:"storage_resource_group_id"`
	RegionID               types.Int64 `tfsdk:"region_id"`
	SubscriptionID         types.Int64 `tfsdk:"subscription_id"`
	AvailabilitySetID      types.Int64 `tfsdk:"availability_set_id"`
	ComputeOptionID        types.Int64 `tfsdk:"compute_option_id"`
}

type recoverAzureModel struct {
	Name                types.String `tfsdk:"name"`
	VMObjectIDs         types.List   `tfsdk:"vm_object_ids"`
	ProtectionGroupID   types.String `tfsdk:"protection_group_id"`
	SnapshotTime        types.String `tfsdk:"snapshot_time"`
	RecoverToOriginal   types.Bool   `tfsdk:"recover_to_original_location"`
	NewLocation         types.Object `tfsdk:"new_location"`
	PowerOn             types.Bool   `tfsdk:"power_on"`
	ContinueOnError     types.Bool   `tfsdk:"continue_on_error"`
	RenamePrefix        types.String `tfsdk:"rename_prefix"`
	RenameSuffix        types.String `tfsdk:"rename_suffix"`
	Wait                types.Bool   `tfsdk:"wait"`
	TimeoutMinutes      types.Int64  `tfsdk:"timeout_minutes"`
	PollIntervalSeconds types.Int64  `tfsdk:"poll_interval_seconds"`
}

func (a *recoverAzureVMs) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_recover_azure_vms"
}

func (a *recoverAzureVMs) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	attrs := commonRecoverAttrs()
	id := func(desc string, required bool) schema.Attribute {
		return schema.Int64Attribute{Required: required, Optional: !required, Description: desc}
	}
	attrs["new_location"] = schema.SingleNestedAttribute{
		Optional: true,
		Description: "Recover into a different resource group / network. The IDs are protection-source node IDs under the Azure source: " +
			"look them up by name with `data.cohesity_source_object` (`environment = \"kAzure\"`).",
		Attributes: map[string]schema.Attribute{
			"source_id":                 id("The registered Azure source (`cohesity_azure_source.x.id`).", true),
			"resource_group_id":         id("Resource group for the recovered VMs.", true),
			"virtual_network_id":        id("Virtual network.", true),
			"subnet_id":                 id("Subnet.", true),
			"network_resource_group_id": id("Resource group of the virtual network, if it differs.", false),
			"storage_account_id":        id("Storage account for the recovered disks.", false),
			"storage_container_id":      id("Storage container for the recovered disks.", false),
			"storage_resource_group_id": id("Resource group of the storage account, if it differs.", false),
			"region_id":                 id("Azure region.", false),
			"subscription_id":           id("Subscription.", false),
			"availability_set_id":       id("Availability set.", false),
			"compute_option_id":         id("VM size / compute option.", false),
		},
	}
	resp.Schema = schema.Schema{
		Description: "Recovers Azure VMs from their newest (or a chosen point-in-time) Cohesity snapshot (v2 `POST /data-protect/recoveries`, " +
			"`RecoverVMs`). A one-shot Terraform action (Terraform 1.14+): run it with `terraform apply -invoke=action.cohesity_recover_azure_vms.<name>`, " +
			"or attach it to a resource with `action_trigger`. It waits for the recovery and fails if the cluster reports it failed.",
		Attributes: attrs,
	}
}

func (a *recoverAzureVMs) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (a *recoverAzureVMs) ValidateConfig(ctx context.Context, req action.ValidateConfigRequest, resp *action.ValidateConfigResponse) {
	var m recoverAzureModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	validateRecoverCommon(ctx, m.VMObjectIDs, m.SnapshotTime, m.RecoverToOriginal, !m.NewLocation.IsNull(), m.NewLocation.IsUnknown(),
		m.TimeoutMinutes, m.PollIntervalSeconds, func(attrName, msg string) {
			resp.Diagnostics.AddAttributeError(path.Root(attrName), "Invalid configuration", msg)
		})
}

func (a *recoverAzureVMs) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	var m recoverAzureModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	o, err := buildRecoverOpts(ctx, m.Name, m.VMObjectIDs, m.ProtectionGroupID, m.SnapshotTime, m.PowerOn, m.ContinueOnError,
		m.RenamePrefix, m.RenameSuffix, m.Wait, m.TimeoutMinutes, m.PollIntervalSeconds)
	if err != nil {
		resp.Diagnostics.AddError("Invalid recovery request", err.Error())
		return
	}

	cfg := map[string]any{"recoverToNewSource": !m.NewLocation.IsNull()}
	if !m.NewLocation.IsNull() {
		var l azureLocModel
		if d := m.NewLocation.As(ctx, &l, basetypes.ObjectAsOptions{}); d.HasError() {
			resp.Diagnostics.Append(d...)
			return
		}
		src := map[string]any{
			"source": ident(l.SourceID.ValueInt64()), "resourceGroup": ident(l.ResourceGroupID.ValueInt64()),
			"networkConfig": map[string]any{},
		}
		nc := src["networkConfig"].(map[string]any)
		nc["virtualNetwork"] = ident(l.VirtualNetworkID.ValueInt64())
		nc["subnet"] = ident(l.SubnetID.ValueInt64())
		identIf(nc, "networkResourceGroup", l.NetworkResourceGroupID)
		identIf(src, "storageAccount", l.StorageAccountID)
		identIf(src, "storageContainer", l.StorageContainerID)
		identIf(src, "storageResourceGroup", l.StorageResourceGroupID)
		identIf(src, "region", l.RegionID)
		identIf(src, "subscription", l.SubscriptionID)
		identIf(src, "availabilitySet", l.AvailabilitySetID)
		identIf(src, "computeOption", l.ComputeOptionID)
		cfg["newSourceConfig"] = src
	}

	err = runRecovery(ctx, a.c, o, func(objects []any) map[string]any {
		target := map[string]any{"powerOnVms": o.powerOn, "continueOnError": o.continueOnError, "recoveryTargetConfig": cfg}
		if o.prefix != "" || o.suffix != "" {
			target["renameRecoveredVmsParams"] = renameParams(o)
		}
		return map[string]any{
			"name": o.name, "snapshotEnvironment": "kAzure",
			"azureParams": map[string]any{
				"recoveryAction": "RecoverVMs", "objects": objects,
				"recoverVmParams": map[string]any{"targetEnvironment": "kAzure", "azureTargetParams": target},
			},
		}
	}, func(s string) { resp.SendProgress(action.InvokeProgressEvent{Message: s}) })
	if err != nil {
		resp.Diagnostics.AddError("Recovery failed", err.Error())
	}
}

func renameParams(o recoverOpts) map[string]any {
	r := map[string]any{}
	if o.prefix != "" {
		r["prefix"] = o.prefix
	}
	if o.suffix != "" {
		r["suffix"] = o.suffix
	}
	return r
}

// ------------------------------------------------------------ AWS EC2

type recoverAWSVMs struct{ c *client.Client }

func NewRecoverAWSVMsAction() action.Action { return &recoverAWSVMs{} }

type awsLocModel struct {
	SourceID         types.Int64 `tfsdk:"source_id"`
	RegionID         types.Int64 `tfsdk:"region_id"`
	VPCID            types.Int64 `tfsdk:"vpc_id"`
	SubnetID         types.Int64 `tfsdk:"subnet_id"`
	SecurityGroupIDs types.List  `tfsdk:"security_group_ids"`
	KeyPairID        types.Int64 `tfsdk:"key_pair_id"`
}

type recoverAWSModel struct {
	Name                types.String `tfsdk:"name"`
	VMObjectIDs         types.List   `tfsdk:"vm_object_ids"`
	ProtectionGroupID   types.String `tfsdk:"protection_group_id"`
	SnapshotTime        types.String `tfsdk:"snapshot_time"`
	RecoverToOriginal   types.Bool   `tfsdk:"recover_to_original_location"`
	NewLocation         types.Object `tfsdk:"new_location"`
	PowerOn             types.Bool   `tfsdk:"power_on"`
	ContinueOnError     types.Bool   `tfsdk:"continue_on_error"`
	RenamePrefix        types.String `tfsdk:"rename_prefix"`
	RenameSuffix        types.String `tfsdk:"rename_suffix"`
	CustomTags          types.Map    `tfsdk:"custom_tags"`
	Wait                types.Bool   `tfsdk:"wait"`
	TimeoutMinutes      types.Int64  `tfsdk:"timeout_minutes"`
	PollIntervalSeconds types.Int64  `tfsdk:"poll_interval_seconds"`
}

func (a *recoverAWSVMs) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_recover_aws_vms"
}

func (a *recoverAWSVMs) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	attrs := commonRecoverAttrs()
	attrs["vm_object_ids"] = schema.ListAttribute{
		Required: true, ElementType: types.Int64Type,
		Description: "Object IDs of the EC2 instances to recover (e.g. `data.cohesity_aws_vm.x.object_id`).",
	}
	attrs["custom_tags"] = schema.MapAttribute{
		Optional: true, ElementType: types.StringType,
		Description: "Tags to put on the recovered instances.",
	}
	attrs["new_location"] = schema.SingleNestedAttribute{
		Optional: true,
		Description: "Recover into a different region / VPC. The IDs are protection-source node IDs under the AWS source: " +
			"look them up by name with `data.cohesity_source_object` (`environment = \"kAWS\"`).",
		Attributes: map[string]schema.Attribute{
			"source_id":          schema.Int64Attribute{Required: true, Description: "The registered AWS source (`cohesity_aws_source.x.id`)."},
			"region_id":          schema.Int64Attribute{Required: true, Description: "AWS region."},
			"vpc_id":             schema.Int64Attribute{Required: true, Description: "VPC."},
			"subnet_id":          schema.Int64Attribute{Required: true, Description: "Subnet."},
			"security_group_ids": schema.ListAttribute{Required: true, ElementType: types.Int64Type, Description: "Security groups."},
			"key_pair_id":        schema.Int64Attribute{Optional: true, Description: "Key pair."},
		},
	}
	resp.Schema = schema.Schema{
		Description: "Recovers EC2 instances from their newest (or a chosen point-in-time) Cohesity snapshot (v2 `POST /data-protect/recoveries`, " +
			"`RecoverVMs`). A one-shot Terraform action (Terraform 1.14+): run it with `terraform apply -invoke=action.cohesity_recover_aws_vms.<name>`, " +
			"or attach it to a resource with `action_trigger`. It waits for the recovery and fails if the cluster reports it failed.",
		Attributes: attrs,
	}
}

func (a *recoverAWSVMs) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (a *recoverAWSVMs) ValidateConfig(ctx context.Context, req action.ValidateConfigRequest, resp *action.ValidateConfigResponse) {
	var m recoverAWSModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	validateRecoverCommon(ctx, m.VMObjectIDs, m.SnapshotTime, m.RecoverToOriginal, !m.NewLocation.IsNull(), m.NewLocation.IsUnknown(),
		m.TimeoutMinutes, m.PollIntervalSeconds, func(attrName, msg string) {
			resp.Diagnostics.AddAttributeError(path.Root(attrName), "Invalid configuration", msg)
		})
}

func (a *recoverAWSVMs) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	var m recoverAWSModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	o, err := buildRecoverOpts(ctx, m.Name, m.VMObjectIDs, m.ProtectionGroupID, m.SnapshotTime, m.PowerOn, m.ContinueOnError,
		m.RenamePrefix, m.RenameSuffix, m.Wait, m.TimeoutMinutes, m.PollIntervalSeconds)
	if err != nil {
		resp.Diagnostics.AddError("Invalid recovery request", err.Error())
		return
	}

	cfg := map[string]any{"recoverToNewSource": !m.NewLocation.IsNull()}
	if !m.NewLocation.IsNull() {
		var l awsLocModel
		if d := m.NewLocation.As(ctx, &l, basetypes.ObjectAsOptions{}); d.HasError() {
			resp.Diagnostics.Append(d...)
			return
		}
		var sgIDs []int64
		if d := l.SecurityGroupIDs.ElementsAs(ctx, &sgIDs, false); d.HasError() {
			resp.Diagnostics.Append(d...)
			return
		}
		sgs := []any{}
		for _, id := range sgIDs {
			sgs = append(sgs, ident(id))
		}
		src := map[string]any{
			"source": ident(l.SourceID.ValueInt64()), "region": ident(l.RegionID.ValueInt64()),
			"networkConfig": map[string]any{
				"vpc": ident(l.VPCID.ValueInt64()), "subnet": ident(l.SubnetID.ValueInt64()), "securityGroups": sgs,
			},
		}
		identIf(src, "keyPair", l.KeyPairID)
		cfg["newSourceConfig"] = src
	}

	var tags []any
	if !m.CustomTags.IsNull() && !m.CustomTags.IsUnknown() {
		kv := map[string]string{}
		if d := m.CustomTags.ElementsAs(ctx, &kv, false); d.HasError() {
			resp.Diagnostics.Append(d...)
			return
		}
		keys := make([]string, 0, len(kv))
		for k := range kv {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			tags = append(tags, map[string]any{"key": k, "value": kv[k]})
		}
	}

	err = runRecovery(ctx, a.c, o, func(objects []any) map[string]any {
		target := map[string]any{"powerOnVms": o.powerOn, "continueOnError": o.continueOnError, "recoveryTargetConfig": cfg}
		if o.prefix != "" || o.suffix != "" {
			target["renameRecoveredVmsParams"] = renameParams(o)
		}
		if len(tags) > 0 {
			target["customTags"] = tags
		}
		return map[string]any{
			"name": o.name, "snapshotEnvironment": "kAWS",
			"awsParams": map[string]any{
				"recoveryAction": "RecoverVMs", "objects": objects,
				"recoverVmParams": map[string]any{"targetEnvironment": "kAWS", "awsTargetParams": target},
			},
		}
	}, func(s string) { resp.SendProgress(action.InvokeProgressEvent{Message: s}) })
	if err != nil {
		resp.Diagnostics.AddError("Recovery failed", err.Error())
	}
}

package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

// AWS (EC2) specifics of a protection group: the request body under awsParams and parsing it back.

// awsParamKeys maps protection type -> the nested key under awsParams
// (the PowerShell script's $awsParamName table).
var awsParamKeys = map[string]string{
	"kAgent":           "agentProtectionTypeParams",
	"kNative":          "nativeProtectionTypeParams",
	"kSnapshotManager": "snapshotManagerProtectionTypeParams",
}

// Field applicability by protection type, from the 7.5 reference page for createprotectiongroup
// (AwsNativeProtectionGroupParams, AwsAgentProtectionGroupParams, AwsSnapshotManagerProtectionGroupParams):
//   kNative          objects, excludeObjectIds, vmTagIds, excludeVmTagIds, indexingPolicy, retentionPolicy
//   kAgent           objects (required), excludeObjectIds, indexingPolicy, appConsistentSnapshot   (no tags)
//   kSnapshotManager objects, excludeObjectIds, vmTagIds, excludeVmTagIds, createAmi, amiCreationFrequency   (no indexingPolicy)
// Per-object and per-volume settings (volumeExclusionParams) are not modeled; they are preserved on update.

// The script's standard file-indexing exclusion list, used for new groups.
var awsDefaultIndexExcludes = []any{
	"/$Recycle.Bin", "/Windows", "/Program Files", "/Program Files (x86)", "/ProgramData",
	"/System Volume Information", "/Users/*/AppData", "/Recovery",
	"/var", "/usr", "/sys", "/proc", "/lib", "/grub", "/grub2", "/opt", "/splunk",
}

var tagGroupsType = types.ListType{ElemType: types.Int64Type}

// awsInputs is the plain-Go view of the aws_params block.
type awsInputs struct {
	SourceID       int64
	ProtectionType string
	VMIDs          *[]int64 // nil -> instances are not managed (cohesity_protection_group_member owns them)
	Include        [][]int64
	Exclude        [][]int64
	ExcludeIDs     *[]int64 // nil -> leave the cluster's value alone
	Retention      *string  // kNative
	CreateAMI      *bool    // kSnapshotManager
	AMIFrequency   *int64   // kSnapshotManager
	AppConsistent  *bool    // kAgent
}

func tagGroupsFrom(ctx context.Context, l types.List) ([][]int64, error) {
	var out [][]int64
	if l.IsNull() || l.IsUnknown() {
		return out, nil
	}
	if d := l.ElementsAs(ctx, &out, false); d.HasError() {
		return nil, fmt.Errorf("%v", d)
	}
	return out, nil
}

// tagGroupsToList: empty -> null if the config had none, so no spurious diff.
func tagGroupsToList(ctx context.Context, groups [][]int64, prior types.List) (types.List, error) {
	if len(groups) == 0 && prior.IsNull() {
		return types.ListNull(tagGroupsType), nil
	}
	if groups == nil {
		groups = [][]int64{}
	}
	l, d := types.ListValueFrom(ctx, tagGroupsType, groups)
	if d.HasError() {
		return l, fmt.Errorf("%v", d)
	}
	return l, nil
}

func parseTagGroups(v any) [][]int64 {
	out := [][]int64{}
	for _, g := range asSlice(v) {
		ids := []int64{}
		for _, t := range asSlice(g) {
			if id, ok := asInt64(t); ok {
				ids = append(ids, id)
			}
		}
		out = append(out, ids)
	}
	return out
}

// awsInputsFromModel converts the aws_params block into plain Go values (null attributes stay nil).
func awsInputsFromModel(ctx context.Context, a awsParamsModel) (awsInputs, error) {
	in := awsInputs{SourceID: a.SourceID.ValueInt64(), ProtectionType: a.ProtectionType.ValueString()}
	if a.ProtectionType.IsNull() {
		in.ProtectionType = "kNative"
	}
	if !a.VMObjectIDs.IsNull() {
		ids := []int64{}
		if d := a.VMObjectIDs.ElementsAs(ctx, &ids, false); d.HasError() {
			return in, fmt.Errorf("reading aws_params.vm_object_ids: %v", d)
		}
		in.VMIDs = &ids
	}
	var err error
	if in.Include, err = tagGroupsFrom(ctx, a.IncludeTagIDs); err != nil {
		return in, fmt.Errorf("reading include_tag_ids: %w", err)
	}
	if in.Exclude, err = tagGroupsFrom(ctx, a.ExcludeTagIDs); err != nil {
		return in, fmt.Errorf("reading exclude_tag_ids: %w", err)
	}
	if !a.ExcludeObjectIDs.IsNull() {
		ids := []int64{}
		if d := a.ExcludeObjectIDs.ElementsAs(ctx, &ids, false); d.HasError() {
			return in, fmt.Errorf("reading aws_params.exclude_object_ids: %v", d)
		}
		in.ExcludeIDs = &ids
	}
	if !a.RetentionPolicy.IsNull() {
		v := a.RetentionPolicy.ValueString()
		in.Retention = &v
	}
	if !a.CreateAMI.IsNull() {
		v := a.CreateAMI.ValueBool()
		in.CreateAMI = &v
	}
	if !a.AMICreationFrequency.IsNull() {
		v := a.AMICreationFrequency.ValueInt64()
		in.AMIFrequency = &v
	}
	if !a.AppConsistent.IsNull() {
		v := a.AppConsistent.ValueBool()
		in.AppConsistent = &v
	}
	return in, nil
}

// validateAWSInputs checks the settings against what each protection type accepts (see the table above).
func validateAWSInputs(in awsInputs) error {
	if _, ok := awsParamKeys[in.ProtectionType]; !ok {
		return fmt.Errorf("protection_type must be kNative, kAgent or kSnapshotManager, got %q", in.ProtectionType)
	}
	t := in.ProtectionType
	if t == "kAgent" && (len(in.Include) > 0 || len(in.Exclude) > 0) {
		return fmt.Errorf("include_tag_ids / exclude_tag_ids are not available for kAgent; list the instances in vm_object_ids")
	}
	// vm_object_ids omitted means cohesity_protection_group_member resources own the instances, so an empty
	// selection is legitimate; an explicit (possibly empty) list is checked.
	if in.VMIDs != nil {
		if t == "kAgent" && len(*in.VMIDs) == 0 {
			return fmt.Errorf("kAgent needs vm_object_ids (the API requires at least the objects list)")
		}
		if len(*in.VMIDs) == 0 && len(in.Include) == 0 {
			return fmt.Errorf("nothing to protect: set vm_object_ids and/or include_tag_ids")
		}
	}
	for _, g := range append(append([][]int64{}, in.Include...), in.Exclude...) {
		if len(g) == 0 {
			return fmt.Errorf("include_tag_ids / exclude_tag_ids must not contain an empty group")
		}
	}
	if in.Retention != nil {
		if t != "kNative" {
			return fmt.Errorf("retention_policy applies to kNative only")
		}
		if !inList(*in.Retention, "kRetainLastSnapshot", "kDeleteSnapshotAfterBackup") {
			return fmt.Errorf("retention_policy must be kRetainLastSnapshot or kDeleteSnapshotAfterBackup, got %q", *in.Retention)
		}
	}
	if in.AMIFrequency != nil {
		if *in.AMIFrequency < 1 {
			return fmt.Errorf("ami_creation_frequency must be at least 1")
		}
		if in.CreateAMI == nil || !*in.CreateAMI {
			return fmt.Errorf("ami_creation_frequency needs create_ami = true")
		}
	}
	if (in.CreateAMI != nil || in.AMIFrequency != nil) && t != "kSnapshotManager" {
		return fmt.Errorf("create_ami / ami_creation_frequency apply to kSnapshotManager only")
	}
	if in.AppConsistent != nil && t != "kAgent" {
		return fmt.Errorf("app_consistent_snapshot applies to kAgent only")
	}
	return nil
}

// applyAWSParams overlays the managed AWS fields onto body (a fresh map, or the group as last returned by
// the cluster). sourceName is only used for a new group (the script sends it; the cluster fills it in itself on update).
func applyAWSParams(body map[string]any, enableIndexing bool, in awsInputs, sourceName string) error {
	if err := validateAWSInputs(in); err != nil {
		return err
	}
	key := awsParamKeys[in.ProtectionType]

	aws := ensureMap(body, "awsParams", map[string]any{})
	aws["protectionType"] = in.ProtectionType
	p := ensureMap(aws, key, map[string]any{})
	if in.VMIDs != nil {
		p["objects"] = mergeObjects(asSlice(p["objects"]), *in.VMIDs)
	} else if _, ok := p["objects"]; !ok {
		p["objects"] = []any{}
	}
	p["sourceId"] = in.SourceID
	if sourceName != "" {
		p["sourceName"] = sourceName
	}
	if in.ExcludeIDs != nil {
		p["excludeObjectIds"] = append([]int64{}, *in.ExcludeIDs...)
	}
	if in.ProtectionType != "kAgent" { // the agent type has no tag-based selection
		setTags := func(k string, groups [][]int64) {
			if len(groups) > 0 {
				p[k] = groups
			} else if _, present := p[k]; present {
				p[k] = nil // null, as the script/HCL sent when there are none
			}
		}
		setTags("vmTagIds", in.Include)
		setTags("excludeVmTagIds", in.Exclude)
	}
	if in.ProtectionType != "kSnapshotManager" { // snapshot manager has no indexingPolicy
		idx := ensureMap(p, "indexingPolicy", map[string]any{"includePaths": []any{"/"}, "excludePaths": awsDefaultIndexExcludes})
		idx["enableIndexing"] = enableIndexing
	}
	if in.Retention != nil {
		p["retentionPolicy"] = *in.Retention
	}
	if in.CreateAMI != nil {
		p["createAmi"] = *in.CreateAMI
	}
	if in.AMIFrequency != nil {
		p["amiCreationFrequency"] = *in.AMIFrequency
	}
	if in.AppConsistent != nil {
		p["appConsistentSnapshot"] = *in.AppConsistent
	}
	return nil
}

// azureParamKeys maps Azure VM protection type -> the nested key under azureParams. The API defines more Azure types
// (kAgent, SQL, blob, Cosmos, ...); only these two are modeled. From the 7.5 createprotectiongroup reference:
//   kNative          objects, excludeObjectIds, vmTagIds, excludeVmTagIds, indexingPolicy, diskExclusionParams, cloudMigration, ...
//   kSnapshotManager objects, excludeObjectIds, vmTagIds, excludeVmTagIds, cloudPrePostScript   (no indexingPolicy)
var azureParamKeys = map[string]string{
	"kNative":          "nativeProtectionTypeParams",
	"kSnapshotManager": "snapshotManagerProtectionTypeParams",
}

// applyAzureParams overlays the managed Azure fields onto body for protectionType (kNative or kSnapshotManager).
// vmIDs nil leaves the group's VM list alone (cohesity_protection_group_member owns it).
func applyAzureParams(body map[string]any, protectionType string, enableIndexing bool, vmIDs *[]int64, excludeIDs *[]int64) {
	az := ensureMap(body, "azureParams", map[string]any{})
	az["protectionType"] = protectionType
	native := ensureMap(az, azureParamKeys[protectionType],
		map[string]any{"excludeObjectIds": []any{}, "vmTagIds": []any{}, "excludeVmTagIds": []any{}})
	if vmIDs != nil {
		native["objects"] = mergeObjects(asSlice(native["objects"]), *vmIDs)
	} else if _, ok := native["objects"]; !ok {
		native["objects"] = []any{}
	}
	if excludeIDs != nil {
		native["excludeObjectIds"] = append([]int64{}, *excludeIDs...)
	}

	if protectionType != "kSnapshotManager" { // snapshot manager has no indexingPolicy
		idx := ensureMap(native, "indexingPolicy", map[string]any{"includePaths": []any{"/"}, "excludePaths": []any{}})
		idx["enableIndexing"] = enableIndexing
	}
}

// optIDs is the state value for an optional ID-set attribute that null means "not managed": it follows the
// cluster only when the attribute is already set (so drift shows) and stays null otherwise.
func optIDs(ctx context.Context, prior types.Set, apiIDs []int64) (types.Set, error) {
	if prior.IsNull() {
		return types.SetNull(types.Int64Type), nil
	}
	s, d := types.SetValueFrom(ctx, types.Int64Type, apiIDs)
	if d.HasError() {
		return s, fmt.Errorf("%v", d)
	}
	return s, nil
}

func keepBool(prior types.Bool, api any) types.Bool {
	if b, ok := api.(bool); ok && !prior.IsNull() {
		return types.BoolValue(b)
	}
	return prior
}

func keepString(prior types.String, api any) types.String {
	if v := asString(api); v != "" && !prior.IsNull() {
		return types.StringValue(v)
	}
	return prior
}

func keepInt(prior types.Int64, api any) types.Int64 {
	if n, ok := asInt64(api); ok && !prior.IsNull() {
		return types.Int64Value(n)
	}
	return prior
}

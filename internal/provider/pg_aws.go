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
	VMIDs          []int64
	Include        [][]int64
	Exclude        [][]int64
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

// applyAWSParams overlays the managed AWS fields onto body (a fresh map, or the group as last returned by
// the cluster). sourceName is only used for a new group (the script sends it; the cluster fills it in itself on update).
func applyAWSParams(body map[string]any, enableIndexing bool, in awsInputs, sourceName string, isNew bool) error {
	key, ok := awsParamKeys[in.ProtectionType]
	if !ok {
		return fmt.Errorf("protection_type must be kNative, kAgent or kSnapshotManager, got %q", in.ProtectionType)
	}
	if len(in.VMIDs) == 0 && len(in.Include) == 0 {
		return fmt.Errorf("nothing to protect: set vm_object_ids and/or include_tag_ids")
	}
	for _, g := range append(append([][]int64{}, in.Include...), in.Exclude...) {
		if len(g) == 0 {
			return fmt.Errorf("include_tag_ids / exclude_tag_ids must not contain an empty group")
		}
	}
	if isNew { // fields the script sends on create
		body["isActive"] = true
		body["permissions"] = []any{}
		body["missingEntities"] = nil
	}

	aws := ensureMap(body, "awsParams", map[string]any{})
	aws["protectionType"] = in.ProtectionType
	p := ensureMap(aws, key, map[string]any{"excludeObjectIds": nil})
	p["objects"] = mergeObjects(asSlice(p["objects"]), in.VMIDs)
	p["sourceId"] = in.SourceID
	if isNew && sourceName != "" {
		p["sourceName"] = sourceName
	}
	setTags := func(k string, groups [][]int64) {
		if len(groups) > 0 {
			p[k] = groups
		} else if _, present := p[k]; present {
			p[k] = nil // null, as the script/HCL sent when there are none
		}
	}
	setTags("vmTagIds", in.Include)
	setTags("excludeVmTagIds", in.Exclude)

	idx := ensureMap(p, "indexingPolicy", map[string]any{"includePaths": []any{"/"}, "excludePaths": awsDefaultIndexExcludes})
	idx["enableIndexing"] = enableIndexing
	return nil
}

// applyAzureParams overlays the managed Azure fields (kNative VM protection) onto body.
func applyAzureParams(body map[string]any, enableIndexing bool, vmIDs []int64) {
	az := ensureMap(body, "azureParams", map[string]any{})
	az["protectionType"] = "kNative"
	native := ensureMap(az, "nativeProtectionTypeParams",
		map[string]any{"excludeObjectIds": []any{}, "vmTagIds": []any{}, "excludeVmTagIds": []any{}})
	native["objects"] = mergeObjects(asSlice(native["objects"]), vmIDs)

	idx := ensureMap(native, "indexingPolicy", map[string]any{"includePaths": []any{"/"}, "excludePaths": []any{}})
	idx["enableIndexing"] = enableIndexing
}

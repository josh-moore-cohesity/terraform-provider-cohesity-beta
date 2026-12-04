package provider

import (
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
)

// Logic shared by the Azure and AWS protection group resources: the schema
// attributes, the request-body fields, and parsing them back from a GET.

// pgCommonAttributes returns the attributes every protection group has.
// Callers add their environment-specific ones to the returned map.
func pgCommonAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"id": schema.StringAttribute{
			Computed:      true,
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
		},
		"name":      schema.StringAttribute{Required: true},
		"policy_id": schema.StringAttribute{Required: true, Description: "Policy ID, e.g. from `data.cohesity_policy`."},
		"storage_domain_id": schema.Int64Attribute{
			Optional:    true,
			Description: "Storage domain (view box) ID. Omit for CloudArchiveDirect policies -- the cluster rejects the key entirely.",
		},
		"description":             schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("")},
		"is_paused":               schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(false)},
		"priority":                schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("kMedium")},
		"qos_policy":              schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("kBackupHDD")},
		"start_hour":              schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(20)},
		"start_minute":            schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(0)},
		"time_zone":               schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("America/New_York")},
		"sla_full_minutes":        schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(120)},
		"sla_incremental_minutes": schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(60)},
		"enable_indexing":         schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true)},
		"delete_snapshots_on_destroy": schema.BoolAttribute{
			Optional: true, Computed: true, Default: booldefault.StaticBool(false),
			Description: "Also delete existing snapshots when the group is destroyed. Default false.",
		},
	}
}

// pgCommon is the plain-Go view of the fields every group shares.
type pgCommon struct {
	Name, PolicyID, Description, Priority, QosPolicy, TimeZone string
	IsPaused                                                   bool
	StorageDomainID                                            *int64 // nil -> key omitted
	StartHour, StartMinute, SLAFull, SLAIncr                   int64
}

// overlayCommon writes the shared fields onto body (a fresh map, or the group
// as last returned by the cluster so unmanaged fields survive a PUT).
func overlayCommon(body map[string]any, environment string, c pgCommon) {
	body["name"] = c.Name
	body["environment"] = environment
	body["policyId"] = c.PolicyID
	body["isPaused"] = c.IsPaused
	body["priority"] = c.Priority
	body["description"] = c.Description
	body["qosPolicy"] = c.QosPolicy
	body["startTime"] = map[string]any{"hour": c.StartHour, "minute": c.StartMinute, "timeZone": c.TimeZone}
	body["sla"] = []any{
		map[string]any{"backupRunType": "kFull", "slaMinutes": c.SLAFull},
		map[string]any{"backupRunType": "kIncremental", "slaMinutes": c.SLAIncr},
	}
	if _, ok := body["abortInBlackouts"]; !ok {
		body["abortInBlackouts"] = false
	}
	if _, ok := body["alertPolicy"]; !ok {
		body["alertPolicy"] = map[string]any{"backupRunStatus": []any{"kFailure"}, "alertTargets": []any{}}
	}
	// storageDomainId must be absent (not null) for CloudArchiveDirect.
	if c.StorageDomainID == nil {
		delete(body, "storageDomainId")
	} else {
		body["storageDomainId"] = *c.StorageDomainID
	}
}

// pgRead is what a GET of a group tells us about the shared fields.
type pgRead struct {
	Name, PolicyID, Description, Priority, QosPolicy, TimeZone string
	IsPaused                                                   bool
	StorageDomainID, StartHour, StartMinute, SLAFull, SLAIncr  *int64
}

func parseCommon(g map[string]any) pgRead {
	r := pgRead{
		Name:        asString(g["name"]),
		PolicyID:    asString(g["policyId"]),
		Description: asString(g["description"]),
		Priority:    asString(g["priority"]),
		QosPolicy:   asString(g["qosPolicy"]),
		TimeZone:    asString(dig(g, "startTime", "timeZone")),
	}
	r.IsPaused, _ = g["isPaused"].(bool)
	opt := func(v any) *int64 {
		if n, ok := asInt64(v); ok {
			return &n
		}
		return nil
	}
	r.StorageDomainID = opt(g["storageDomainId"])
	r.StartHour = opt(dig(g, "startTime", "hour"))
	r.StartMinute = opt(dig(g, "startTime", "minute"))
	for _, s := range asSlice(g["sla"]) {
		switch asString(dig(s, "backupRunType")) {
		case "kFull":
			r.SLAFull = opt(dig(s, "slaMinutes"))
		case "kIncremental":
			r.SLAIncr = opt(dig(s, "slaMinutes"))
		}
	}
	return r
}

// ensureMap returns m[key] as a map, creating it (from init) if absent.
func ensureMap(m map[string]any, key string, init map[string]any) map[string]any {
	if v, ok := m[key].(map[string]any); ok && v != nil {
		return v
	}
	m[key] = init
	return init
}

// mergeObjects keeps existing per-object entries whose ID is still wanted
// (preserving settings Terraform doesn't manage) and appends new ones.
func mergeObjects(existing []any, ids []int64) []any {
	want := map[int64]bool{}
	for _, id := range ids {
		want[id] = true
	}
	objs := []any{}
	have := map[int64]bool{}
	for _, o := range existing {
		if id, ok := asInt64(dig(o, "id")); ok && want[id] && !have[id] {
			objs = append(objs, o)
			have[id] = true
		}
	}
	for _, id := range ids {
		if !have[id] {
			objs = append(objs, map[string]any{"id": id})
			have[id] = true
		}
	}
	return objs
}

func idsOf(objs []any) []int64 {
	ids := []int64{}
	for _, o := range objs {
		if id, ok := asInt64(dig(o, "id")); ok {
			ids = append(ids, id)
		}
	}
	return ids
}

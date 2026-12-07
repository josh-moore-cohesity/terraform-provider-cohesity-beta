package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

// Policy features beyond the base schedule: log backups, CDP, blackout windows, cloud (AWS / Azure) replication and
// the data lock on replicas. Request shapes are from the 7.5 createprotectionpolicy reference:
//   backupPolicy.log   LogBackupPolicy   {schedule: LogSchedule (unit Minutes|Hours + minuteSchedule|hourSchedule.frequency), retention}
//   backupPolicy.cdp   CdpBackupPolicy   {retention: CdpRetention {unit Minutes|Hours, duration >= 1, dataLockConfig}}
//   blackoutWindow[]   BlackoutWindow    {day, startTime{hour 0-23, minute 0-59, timeZone}, endTime{...}, configId (update only)}
//   remoteTargetPolicy.replicationTargets[]  ReplicationConfig  targetType RemoteCluster|AWS|Azure, awsTargetConfig{sourceId, region},
//                                            azureTargetConfig{sourceId, resourceGroup, storageAccount, ...}
//   retention.dataLockConfig  DataLockConfig {mode Compliance|Administrative, unit, duration >= 1}
// None of this has been run against a cluster.
//
// All four top-level attributes are "adopted" ones: while omitted (and never set) they are not managed and whatever the
// cluster has is kept; once set they are authoritative, and removing one from the configuration removes it from the policy.

var (
	logScheduleUnits  = []string{"Minutes", "Hours"}
	cdpRetentionUnits = []string{"Minutes", "Hours"}
	dataLockModes     = []string{"Compliance", "Administrative"}
	cloudReplicaTypes = []string{"AWS", "Azure"}
)

// ------------------------------------------------------------ data lock

type dataLockModel struct {
	Mode     types.String `tfsdk:"mode"`
	Duration types.Int64  `tfsdk:"duration"`
	Unit     types.String `tfsdk:"unit"`
}

var dataLockAttrTypes = map[string]attr.Type{"mode": types.StringType, "duration": types.Int64Type, "unit": types.StringType}
var dataLockType = types.ObjectType{AttrTypes: dataLockAttrTypes}

func dataLockAttribute(what string) schema.Attribute {
	return schema.SingleNestedAttribute{
		Optional: true,
		Description: "WORM data lock on " + what + " (`dataLockConfig`). WARNING: a `Compliance` lock cannot be shortened or removed by anyone, " +
			"including Cohesity support, until it expires. Omit for no lock.",
		Attributes: map[string]schema.Attribute{
			"mode": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString("Compliance"),
				Description: "`Compliance` (default) or `Administrative`.",
			},
			"duration": schema.Int64Attribute{Required: true, Description: "At least 1."},
			"unit":     schema.StringAttribute{Required: true, Description: "Days, Weeks, Months or Years."},
		},
	}
}

func dataLockOf(ctx context.Context, o types.Object) (*dataLockModel, error) {
	if o.IsNull() || o.IsUnknown() {
		return nil, nil
	}
	var m dataLockModel
	if d := o.As(ctx, &m, basetypes.ObjectAsOptions{}); d.HasError() {
		return nil, fmt.Errorf("reading data_lock: %v", d)
	}
	return &m, nil
}

// lockedRetention is a Retention body, with a dataLockConfig when l is set.
func lockedRetention(unit string, dur int64, l *dataLockModel) map[string]any {
	r := map[string]any{"unit": unit, "duration": dur}
	if l != nil {
		mode := l.Mode.ValueString()
		if l.Mode.IsNull() || mode == "" {
			mode = "Compliance"
		}
		r["dataLockConfig"] = map[string]any{"mode": mode, "unit": l.Unit.ValueString(), "duration": l.Duration.ValueInt64()}
	}
	return r
}

// dataLockFromAPI reads retention.dataLockConfig; null when the retention has none.
func dataLockFromAPI(ret any) types.Object {
	d, ok := asInt64(dig(ret, "dataLockConfig", "duration"))
	if !ok {
		return types.ObjectNull(dataLockAttrTypes)
	}
	mode := asString(dig(ret, "dataLockConfig", "mode"))
	if mode == "" {
		mode = "Compliance"
	}
	obj, _ := types.ObjectValue(dataLockAttrTypes, map[string]attr.Value{
		"mode": types.StringValue(mode), "duration": types.Int64Value(d), "unit": types.StringValue(asString(dig(ret, "dataLockConfig", "unit"))),
	})
	return obj
}

func validateDataLock(ctx context.Context, name string, o types.Object, diags *diag.Diagnostics) {
	l, err := dataLockOf(ctx, o)
	if err != nil || l == nil {
		return
	}
	if known(l.Mode) && !inList(l.Mode.ValueString(), dataLockModes...) {
		diags.AddAttributeError(path.Root(name), "Invalid data_lock mode", fmt.Sprintf("%q is not valid; use one of: %s", l.Mode.ValueString(), strings.Join(dataLockModes, ", ")))
	}
	if known(l.Unit) && !inList(l.Unit.ValueString(), policyRetentionUnits...) {
		diags.AddAttributeError(path.Root(name), "Invalid data_lock unit", fmt.Sprintf("%q is not valid; use one of: %s", l.Unit.ValueString(), strings.Join(policyRetentionUnits, ", ")))
	}
	if !l.Duration.IsNull() && !l.Duration.IsUnknown() && l.Duration.ValueInt64() < 1 {
		diags.AddAttributeError(path.Root(name), "Invalid data_lock duration", "duration must be at least 1.")
	}
}

// ------------------------------------------------------------ log backups

type logBackupModel struct {
	ScheduleUnit      types.String `tfsdk:"schedule_unit"`
	ScheduleFrequency types.Int64  `tfsdk:"schedule_frequency"`
	RetentionUnit     types.String `tfsdk:"retention_unit"`
	RetentionDuration types.Int64  `tfsdk:"retention_duration"`
	DataLock          types.Object `tfsdk:"data_lock"`
}

var logBackupAttrTypes = map[string]attr.Type{
	"schedule_unit": types.StringType, "schedule_frequency": types.Int64Type,
	"retention_unit": types.StringType, "retention_duration": types.Int64Type, "data_lock": dataLockType,
}

func applyLogBackup(bp map[string]any, m logBackupModel, lock *dataLockModel) {
	lg := ensureMap(bp, "log", map[string]any{})
	lg["schedule"] = scheduleBody(m.ScheduleUnit.ValueString(), m.ScheduleFrequency.ValueInt64(), nil, "")
	lg["retention"] = lockedRetention(m.RetentionUnit.ValueString(), m.RetentionDuration.ValueInt64(), lock)
}

func parseLogBackup(ctx context.Context, lg any) (types.Object, error) {
	unit := asString(dig(lg, "schedule", "unit"))
	rd, _ := asInt64(dig(lg, "retention", "duration"))
	obj, d := types.ObjectValueFrom(ctx, logBackupAttrTypes, logBackupModel{
		ScheduleUnit: types.StringValue(unit), ScheduleFrequency: optInt(dig(lg, "schedule", scheduleKey(unit), "frequency")),
		RetentionUnit: types.StringValue(asString(dig(lg, "retention", "unit"))), RetentionDuration: types.Int64Value(rd),
		DataLock: dataLockFromAPI(dig(lg, "retention")),
	})
	if d.HasError() {
		return obj, fmt.Errorf("%v", d)
	}
	return obj, nil
}

// ------------------------------------------------------------ CDP

type cdpModel struct {
	RetentionUnit     types.String `tfsdk:"retention_unit"`
	RetentionDuration types.Int64  `tfsdk:"retention_duration"`
	DataLock          types.Object `tfsdk:"data_lock"`
}

var cdpAttrTypes = map[string]attr.Type{"retention_unit": types.StringType, "retention_duration": types.Int64Type, "data_lock": dataLockType}

func applyCDP(bp map[string]any, m cdpModel, lock *dataLockModel) {
	cdp := ensureMap(bp, "cdp", map[string]any{})
	cdp["retention"] = lockedRetention(m.RetentionUnit.ValueString(), m.RetentionDuration.ValueInt64(), lock)
}

func parseCDP(ctx context.Context, cdp any) (types.Object, error) {
	rd, _ := asInt64(dig(cdp, "retention", "duration"))
	obj, d := types.ObjectValueFrom(ctx, cdpAttrTypes, cdpModel{
		RetentionUnit: types.StringValue(asString(dig(cdp, "retention", "unit"))), RetentionDuration: types.Int64Value(rd),
		DataLock: dataLockFromAPI(dig(cdp, "retention")),
	})
	if d.HasError() {
		return obj, fmt.Errorf("%v", d)
	}
	return obj, nil
}

// ------------------------------------------------------------ blackout windows

type blackoutModel struct {
	Day         types.String `tfsdk:"day"`
	StartHour   types.Int64  `tfsdk:"start_hour"`
	StartMinute types.Int64  `tfsdk:"start_minute"`
	EndHour     types.Int64  `tfsdk:"end_hour"`
	EndMinute   types.Int64  `tfsdk:"end_minute"`
	TimeZone    types.String `tfsdk:"time_zone"`
}

var blackoutType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"day": types.StringType, "start_hour": types.Int64Type, "start_minute": types.Int64Type,
	"end_hour": types.Int64Type, "end_minute": types.Int64Type, "time_zone": types.StringType,
}}

func blackoutKey(day string, sh, sm, eh, em int64) string {
	return fmt.Sprintf("%s|%d:%d|%d:%d", day, sh, sm, eh, em)
}

// blackoutBody builds the blackoutWindow list. A window the cluster already has (same day and times) keeps its configId,
// which the API wants on update.
func blackoutBody(ws []blackoutModel, existing []any) []any {
	ids := map[string]string{}
	for _, e := range existing {
		sh, _ := asInt64(dig(e, "startTime", "hour"))
		sm, _ := asInt64(dig(e, "startTime", "minute"))
		eh, _ := asInt64(dig(e, "endTime", "hour"))
		em, _ := asInt64(dig(e, "endTime", "minute"))
		if id := asString(dig(e, "configId")); id != "" {
			ids[blackoutKey(asString(dig(e, "day")), sh, sm, eh, em)] = id
		}
	}
	out := []any{}
	for _, w := range ws {
		tz := w.TimeZone.ValueString()
		b := map[string]any{
			"day":       w.Day.ValueString(),
			"startTime": map[string]any{"hour": w.StartHour.ValueInt64(), "minute": w.StartMinute.ValueInt64(), "timeZone": tz},
			"endTime":   map[string]any{"hour": w.EndHour.ValueInt64(), "minute": w.EndMinute.ValueInt64(), "timeZone": tz},
		}
		if id, ok := ids[blackoutKey(w.Day.ValueString(), w.StartHour.ValueInt64(), w.StartMinute.ValueInt64(), w.EndHour.ValueInt64(), w.EndMinute.ValueInt64())]; ok {
			b["configId"] = id
		}
		out = append(out, b)
	}
	return out
}

func parseBlackout(list []any) []blackoutModel {
	var out []blackoutModel
	for _, e := range list {
		sh, _ := asInt64(dig(e, "startTime", "hour"))
		sm, _ := asInt64(dig(e, "startTime", "minute"))
		eh, _ := asInt64(dig(e, "endTime", "hour"))
		em, _ := asInt64(dig(e, "endTime", "minute"))
		tz := asString(dig(e, "startTime", "timeZone"))
		if tz == "" {
			tz = "America/New_York"
		}
		out = append(out, blackoutModel{
			Day: types.StringValue(asString(dig(e, "day"))), StartHour: types.Int64Value(sh), StartMinute: types.Int64Value(sm),
			EndHour: types.Int64Value(eh), EndMinute: types.Int64Value(em), TimeZone: types.StringValue(tz),
		})
	}
	return out
}

// ------------------------------------------------------------ cloud replication

type cloudReplicaModel struct {
	Type                   types.String `tfsdk:"type"`
	SourceID               types.Int64  `tfsdk:"source_id"`
	RegionID               types.Int64  `tfsdk:"region_id"`
	ResourceGroupID        types.Int64  `tfsdk:"resource_group_id"`
	StorageAccountID       types.Int64  `tfsdk:"storage_account_id"`
	StorageContainerID     types.Int64  `tfsdk:"storage_container_id"`
	StorageResourceGroupID types.Int64  `tfsdk:"storage_resource_group_id"`
	ScheduleUnit           types.String `tfsdk:"schedule_unit"`
	ScheduleFrequency      types.Int64  `tfsdk:"schedule_frequency"`
	DayOfWeek              types.String `tfsdk:"day_of_week"`
	WeekOfMonth            types.String `tfsdk:"week_of_month"`
	RetentionUnit          types.String `tfsdk:"retention_unit"`
	RetentionDuration      types.Int64  `tfsdk:"retention_duration"`
	CopyOnRunSuccess       types.Bool   `tfsdk:"copy_on_run_success"`
	DataLock               types.Object `tfsdk:"data_lock"`
}

var cloudReplicaType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"type": types.StringType, "source_id": types.Int64Type, "region_id": types.Int64Type, "resource_group_id": types.Int64Type,
	"storage_account_id": types.Int64Type, "storage_container_id": types.Int64Type, "storage_resource_group_id": types.Int64Type,
	"schedule_unit": types.StringType, "schedule_frequency": types.Int64Type, "day_of_week": types.StringType, "week_of_month": types.StringType,
	"retention_unit": types.StringType, "retention_duration": types.Int64Type, "copy_on_run_success": types.BoolType, "data_lock": dataLockType,
}}

func putID(m map[string]any, key string, v types.Int64) {
	if !v.IsNull() && !v.IsUnknown() {
		m[key] = v.ValueInt64()
	}
}

// cloudReplicaBody is one replicationTargets entry for an AWS or Azure target.
func cloudReplicaBody(c cloudReplicaModel, lock *dataLockModel) map[string]any {
	b := map[string]any{
		"schedule":         targetSchedule(c.ScheduleUnit.ValueString(), c.ScheduleFrequency.ValueInt64(), c.DayOfWeek.ValueString(), c.WeekOfMonth.ValueString()),
		"retention":        lockedRetention(c.RetentionUnit.ValueString(), c.RetentionDuration.ValueInt64(), lock),
		"copyOnRunSuccess": c.CopyOnRunSuccess.ValueBool(),
		"targetType":       c.Type.ValueString(),
	}
	switch c.Type.ValueString() {
	case "AWS":
		cfg := map[string]any{"sourceId": c.SourceID.ValueInt64()}
		putID(cfg, "region", c.RegionID)
		b["awsTargetConfig"] = cfg
	case "Azure":
		cfg := map[string]any{"sourceId": c.SourceID.ValueInt64()}
		putID(cfg, "resourceGroup", c.ResourceGroupID)
		putID(cfg, "storageAccount", c.StorageAccountID)
		putID(cfg, "storageContainer", c.StorageContainerID)
		putID(cfg, "storageResourceGroup", c.StorageResourceGroupID)
		b["azureTargetConfig"] = cfg
	}
	return b
}

func optIDOf(v any) types.Int64 {
	if n, ok := asInt64(v); ok {
		return types.Int64Value(n)
	}
	return types.Int64Null()
}

func parseCloudReplica(a any) cloudReplicaModel {
	t := asString(dig(a, "targetType"))
	unit, freq, dow, wom := parseTargetSchedule(a)
	rd, _ := asInt64(dig(a, "retention", "duration"))
	copyOK, _ := dig(a, "copyOnRunSuccess").(bool)
	c := cloudReplicaModel{
		Type: types.StringValue(t), ScheduleUnit: types.StringValue(unit), ScheduleFrequency: freq,
		DayOfWeek: types.StringValue(dow), WeekOfMonth: types.StringValue(wom),
		RetentionUnit: types.StringValue(asString(dig(a, "retention", "unit"))), RetentionDuration: types.Int64Value(rd),
		CopyOnRunSuccess: types.BoolValue(copyOK), DataLock: dataLockFromAPI(dig(a, "retention")),
		SourceID: types.Int64Null(), RegionID: types.Int64Null(), ResourceGroupID: types.Int64Null(),
		StorageAccountID: types.Int64Null(), StorageContainerID: types.Int64Null(), StorageResourceGroupID: types.Int64Null(),
	}
	switch t {
	case "AWS":
		c.SourceID = optIDOf(dig(a, "awsTargetConfig", "sourceId"))
		c.RegionID = optIDOf(dig(a, "awsTargetConfig", "region"))
	case "Azure":
		cfg := dig(a, "azureTargetConfig")
		c.SourceID = optIDOf(dig(cfg, "sourceId"))
		c.ResourceGroupID = optIDOf(dig(cfg, "resourceGroup"))
		c.StorageAccountID = optIDOf(dig(cfg, "storageAccount"))
		c.StorageContainerID = optIDOf(dig(cfg, "storageContainer"))
		c.StorageResourceGroupID = optIDOf(dig(cfg, "storageResourceGroup"))
	}
	return c
}

// ------------------------------------------------------------ schema

func policyFeatureAttributes() map[string]schema.Attribute {
	retention := func(what string) map[string]schema.Attribute {
		return map[string]schema.Attribute{
			"retention_unit":     schema.StringAttribute{Required: true, Description: "How long " + what + " is kept: Days, Weeks, Months or Years."},
			"retention_duration": schema.Int64Attribute{Required: true},
		}
	}
	merge := func(ms ...map[string]schema.Attribute) map[string]schema.Attribute {
		out := map[string]schema.Attribute{}
		for _, m := range ms {
			for k, v := range m {
				out[k] = v
			}
		}
		return out
	}
	return map[string]schema.Attribute{
		"log_backup": schema.SingleNestedAttribute{
			Optional: true,
			Description: "Log backups (`backupPolicy.log`), for the environments that have them (databases). Not managed while never set; once set it is " +
				"authoritative, and removing it from the configuration removes log backups from the policy.",
			Attributes: merge(map[string]schema.Attribute{
				"schedule_unit":      schema.StringAttribute{Required: true, Description: "Minutes or Hours."},
				"schedule_frequency": schema.Int64Attribute{Required: true, Description: "Every N minutes / hours (at least 1)."},
			}, retention("log backups"), map[string]schema.Attribute{"data_lock": dataLockAttribute("log backups")}),
		},
		"cdp": schema.SingleNestedAttribute{
			Optional: true,
			Description: "Continuous data protection (`backupPolicy.cdp`): how long the CDP history is kept. Not managed while never set; once set it is " +
				"authoritative, and removing it from the configuration removes CDP from the policy.",
			Attributes: merge(map[string]schema.Attribute{
				"retention_unit":     schema.StringAttribute{Required: true, Description: "Minutes or Hours."},
				"retention_duration": schema.Int64Attribute{Required: true, Description: "At least 1."},
			}, map[string]schema.Attribute{"data_lock": dataLockAttribute("the CDP history")}),
		},
		"blackout_windows": schema.ListNestedAttribute{
			Optional: true,
			Description: "Windows in which backups don't run (`blackoutWindow`), one per weekday (the order is kept). Not managed while never set; once set it is authoritative, " +
				"and removing it from the configuration removes the windows. The cluster's per-window `configId` is kept for you.",
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"day":          schema.StringAttribute{Required: true, Description: "Sunday ... Saturday."},
				"start_hour":   schema.Int64Attribute{Required: true, Description: "0-23."},
				"start_minute": schema.Int64Attribute{Required: true, Description: "0-59."},
				"end_hour":     schema.Int64Attribute{Required: true, Description: "0-23."},
				"end_minute":   schema.Int64Attribute{Required: true, Description: "0-59."},
				"time_zone": schema.StringAttribute{
					Optional: true, Computed: true, Default: stringdefault.StaticString("America/New_York"),
					Description: "IANA time zone. Default America/New_York (the API's own default is America/Los_Angeles).",
				},
			}},
		},
		"cloud_replication_targets": schema.ListNestedAttribute{
			Optional: true,
			Description: "Replicate backups to the cloud (an AWS or Azure source registered here) instead of a remote cluster -- `replicationTargets` " +
				"with `targetType` AWS / Azure. Not managed while never set; once set it is authoritative for the AWS / Azure replicas (remote-cluster " +
				"replicas are `replication_targets`). The node IDs are those of the source's tree (`data.cohesity_source_object`).",
			NestedObject: schema.NestedAttributeObject{Attributes: merge(map[string]schema.Attribute{
				"type":      schema.StringAttribute{Required: true, Description: "`AWS` or `Azure`."},
				"source_id": schema.Int64Attribute{Required: true, Description: "ID of the registered AWS / Azure source (`cohesity_aws_source.x.id`, `cohesity_azure_source.x.id`)."},
				"region_id": schema.Int64Attribute{Optional: true, Description: "AWS only (required): ID of the region node in the source's tree."},
				"resource_group_id": schema.Int64Attribute{Optional: true,
					Description: "Azure only: ID of the resource group node. (The API reference marks the storage fields below read-only; they are sent when set, which is unverified.)"},
				"storage_account_id":        schema.Int64Attribute{Optional: true, Description: "Azure only."},
				"storage_container_id":      schema.Int64Attribute{Optional: true, Description: "Azure only."},
				"storage_resource_group_id": schema.Int64Attribute{Optional: true, Description: "Azure only."},
				"schedule_unit":             schema.StringAttribute{Required: true, Description: "Runs (every run), Days, Weeks, Months or Years."},
				"schedule_frequency":        schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(1), Description: "Ignored for Runs."},
				"day_of_week":               schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("Sunday"), Description: "Used by Weeks and Months schedules."},
				"week_of_month":             schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("First"), Description: "Used by Months schedules."},
				"copy_on_run_success": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(false),
					Description: "Replicate only after the run succeeds."},
				"data_lock": dataLockAttribute("the cloud replica"),
			}, retention("the replica"))},
		},
	}
}

// ------------------------------------------------------------ validation

func validatePolicyFeatures(ctx context.Context, m policyModel, diags *diag.Diagnostics) {
	bad := func(attrName, v string, allowed []string) {
		diags.AddAttributeError(path.Root(attrName), "Invalid value", fmt.Sprintf("%q is not valid; use one of: %s", v, strings.Join(allowed, ", ")))
	}
	minOne := func(attrName, label string, n types.Int64) {
		if !n.IsNull() && !n.IsUnknown() && n.ValueInt64() < 1 {
			diags.AddAttributeError(path.Root(attrName), "Out of range", fmt.Sprintf("%s must be at least 1.", label))
		}
	}

	if !m.LogBackup.IsNull() && !m.LogBackup.IsUnknown() {
		var l logBackupModel
		if !m.LogBackup.As(ctx, &l, basetypes.ObjectAsOptions{}).HasError() {
			if known(l.ScheduleUnit) && !inList(l.ScheduleUnit.ValueString(), logScheduleUnits...) {
				bad("log_backup", l.ScheduleUnit.ValueString(), logScheduleUnits)
			}
			if known(l.RetentionUnit) && !inList(l.RetentionUnit.ValueString(), policyRetentionUnits...) {
				bad("log_backup", l.RetentionUnit.ValueString(), policyRetentionUnits)
			}
			minOne("log_backup", "log_backup.schedule_frequency", l.ScheduleFrequency)
			validateDataLock(ctx, "log_backup", l.DataLock, diags)
		}
	}
	if !m.CDP.IsNull() && !m.CDP.IsUnknown() {
		var c cdpModel
		if !m.CDP.As(ctx, &c, basetypes.ObjectAsOptions{}).HasError() {
			if known(c.RetentionUnit) && !inList(c.RetentionUnit.ValueString(), cdpRetentionUnits...) {
				bad("cdp", c.RetentionUnit.ValueString(), cdpRetentionUnits)
			}
			minOne("cdp", "cdp.retention_duration", c.RetentionDuration)
			validateDataLock(ctx, "cdp", c.DataLock, diags)
		}
	}
	if !m.BlackoutWindows.IsNull() && !m.BlackoutWindows.IsUnknown() {
		var ws []blackoutModel
		if !m.BlackoutWindows.ElementsAs(ctx, &ws, false).HasError() {
			rng := func(label string, n types.Int64, lo, hi int64) {
				if !n.IsNull() && !n.IsUnknown() && (n.ValueInt64() < lo || n.ValueInt64() > hi) {
					diags.AddAttributeError(path.Root("blackout_windows"), "Out of range", fmt.Sprintf("%s must be between %d and %d, got %d.", label, lo, hi, n.ValueInt64()))
				}
			}
			for _, w := range ws {
				if known(w.Day) && !inList(w.Day.ValueString(), weekdays...) {
					bad("blackout_windows", w.Day.ValueString(), weekdays)
				}
				rng("start_hour", w.StartHour, 0, 23)
				rng("end_hour", w.EndHour, 0, 23)
				rng("start_minute", w.StartMinute, 0, 59)
				rng("end_minute", w.EndMinute, 0, 59)
			}
		}
	}
	if !m.CloudReplicationTargets.IsNull() && !m.CloudReplicationTargets.IsUnknown() {
		var cs []cloudReplicaModel
		if !m.CloudReplicationTargets.ElementsAs(ctx, &cs, false).HasError() {
			for _, c := range cs {
				if !known(c.Type) {
					continue
				}
				t := c.Type.ValueString()
				if !inList(t, cloudReplicaTypes...) {
					bad("cloud_replication_targets", t, cloudReplicaTypes)
					continue
				}
				set := func(v types.Int64) bool { return !v.IsNull() }
				if t == "AWS" {
					if c.RegionID.IsNull() {
						diags.AddAttributeError(path.Root("cloud_replication_targets"), "Missing region_id", "An AWS replication target needs region_id.")
					}
					if set(c.ResourceGroupID) || set(c.StorageAccountID) || set(c.StorageContainerID) || set(c.StorageResourceGroupID) {
						diags.AddAttributeError(path.Root("cloud_replication_targets"), "Unexpected settings", "resource_group_id and the storage_* IDs are for Azure targets only.")
					}
				}
				if t == "Azure" && set(c.RegionID) {
					diags.AddAttributeError(path.Root("cloud_replication_targets"), "Unexpected settings", "region_id is for AWS targets only.")
				}
				if known(c.ScheduleUnit) && !inList(c.ScheduleUnit.ValueString(), replicaScheduleUnits...) {
					bad("cloud_replication_targets", c.ScheduleUnit.ValueString(), replicaScheduleUnits)
				}
				if known(c.RetentionUnit) && !inList(c.RetentionUnit.ValueString(), policyRetentionUnits...) {
					bad("cloud_replication_targets", c.RetentionUnit.ValueString(), policyRetentionUnits)
				}
				validateDataLock(ctx, "cloud_replication_targets", c.DataLock, diags)
			}
		}
	}
	if !m.ReplicationTargets.IsNull() && !m.ReplicationTargets.IsUnknown() {
		var reps []replicaModel
		if !m.ReplicationTargets.ElementsAs(ctx, &reps, false).HasError() {
			for _, r := range reps {
				validateDataLock(ctx, "replication_targets", r.DataLock, diags)
			}
		}
	}
}

// ------------------------------------------------------------ apply / read

// applyPolicyFeatures overlays log backups, CDP and blackout windows. prior is the state before an update (nil on create):
// an attribute that was set before and is null now is removed from the policy; one never set is left alone.
func applyPolicyFeatures(ctx context.Context, body, bp map[string]any, m policyModel, prior *policyModel) error {
	if !m.LogBackup.IsNull() {
		var l logBackupModel
		if d := m.LogBackup.As(ctx, &l, basetypes.ObjectAsOptions{}); d.HasError() {
			return fmt.Errorf("reading log_backup: %v", d)
		}
		lock, err := dataLockOf(ctx, l.DataLock)
		if err != nil {
			return err
		}
		applyLogBackup(bp, l, lock)
	} else if prior != nil && !prior.LogBackup.IsNull() {
		delete(bp, "log")
	}

	if !m.CDP.IsNull() {
		var c cdpModel
		if d := m.CDP.As(ctx, &c, basetypes.ObjectAsOptions{}); d.HasError() {
			return fmt.Errorf("reading cdp: %v", d)
		}
		lock, err := dataLockOf(ctx, c.DataLock)
		if err != nil {
			return err
		}
		applyCDP(bp, c, lock)
	} else if prior != nil && !prior.CDP.IsNull() {
		delete(bp, "cdp")
	}

	if !m.BlackoutWindows.IsNull() {
		var ws []blackoutModel
		if d := m.BlackoutWindows.ElementsAs(ctx, &ws, false); d.HasError() {
			return fmt.Errorf("reading blackout_windows: %v", d)
		}
		if len(ws) > 0 {
			body["blackoutWindow"] = blackoutBody(ws, asSlice(body["blackoutWindow"]))
		} else {
			delete(body, "blackoutWindow")
		}
	} else if prior != nil && !prior.BlackoutWindows.IsNull() {
		delete(body, "blackoutWindow")
	}
	return nil
}

// cloudReplicasManaged: cloud_replication_targets is authoritative once it has been set.
func cloudReplicasManaged(m policyModel, prior *policyModel) bool {
	return !m.CloudReplicationTargets.IsNull() || (prior != nil && !prior.CloudReplicationTargets.IsNull())
}

func cloudReplicaBodies(ctx context.Context, m policyModel) ([]any, error) {
	if m.CloudReplicationTargets.IsNull() {
		return nil, nil
	}
	var cs []cloudReplicaModel
	if d := m.CloudReplicationTargets.ElementsAs(ctx, &cs, false); d.HasError() {
		return nil, fmt.Errorf("reading cloud_replication_targets: %v", d)
	}
	out := []any{}
	for _, c := range cs {
		lock, err := dataLockOf(ctx, c.DataLock)
		if err != nil {
			return nil, err
		}
		out = append(out, cloudReplicaBody(c, lock))
	}
	return out, nil
}

// readPolicyFeatures fills the four attributes of st from the policy p. importing: take whatever the cluster has;
// otherwise an attribute that is null in state (never adopted) stays null.
func readPolicyFeatures(ctx context.Context, p map[string]any, st *policyModel, importing bool) error {
	follow := func(isNull bool) bool { return importing || !isNull }

	lg := dig(p, "backupPolicy", "log")
	switch {
	case lg == nil:
		st.LogBackup = types.ObjectNull(logBackupAttrTypes)
	case follow(st.LogBackup.IsNull()):
		o, err := parseLogBackup(ctx, lg)
		if err != nil {
			return err
		}
		st.LogBackup = o
	}

	cdp := dig(p, "backupPolicy", "cdp")
	switch {
	case cdp == nil:
		st.CDP = types.ObjectNull(cdpAttrTypes)
	case follow(st.CDP.IsNull()):
		o, err := parseCDP(ctx, cdp)
		if err != nil {
			return err
		}
		st.CDP = o
	}

	ws := parseBlackout(asSlice(p["blackoutWindow"]))
	switch {
	case len(ws) == 0:
		st.BlackoutWindows = types.ListNull(blackoutType)
	case follow(st.BlackoutWindows.IsNull()):
		s, d := types.ListValueFrom(ctx, blackoutType, ws)
		if d.HasError() {
			return fmt.Errorf("%v", d)
		}
		st.BlackoutWindows = s
	}

	var cs []cloudReplicaModel
	for _, a := range asSlice(dig(p, "remoteTargetPolicy", "replicationTargets")) {
		if t := asString(dig(a, "targetType")); t == "AWS" || t == "Azure" {
			cs = append(cs, parseCloudReplica(a))
		}
	}
	switch {
	case len(cs) == 0 && st.CloudReplicationTargets.IsNull():
		st.CloudReplicationTargets = types.ListNull(cloudReplicaType)
	case follow(st.CloudReplicationTargets.IsNull()):
		l, d := types.ListValueFrom(ctx, cloudReplicaType, cs)
		if d.HasError() {
			return fmt.Errorf("%v", d)
		}
		st.CloudReplicationTargets = l
	}
	return nil
}

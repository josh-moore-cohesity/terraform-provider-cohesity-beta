package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"terraform-provider-cohesity/internal/client"
)

var (
	_ resource.Resource                   = &policyResource{}
	_ resource.ResourceWithImportState    = &policyResource{}
	_ resource.ResourceWithValidateConfig = &policyResource{}
)

// Bodies below follow the community policyTool.ps1 (create/edit/delete, extended
// retention, archive targets) field for field.

var (
	policyScheduleUnits  = []string{"Minutes", "Hours", "Days", "Weeks", "Months"}
	policyRetentionUnits = []string{"Days", "Weeks", "Months", "Years"}
	archiveScheduleUnits = []string{"Runs", "Days", "Weeks", "Months", "Years"}
	replicaScheduleUnits = archiveScheduleUnits // replication, like archival, can't run every N minutes
	weekdays             = []string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"}
	weeksOfMonth         = []string{"First", "Second", "Third", "Fourth", "Last"}
)

type policyResource struct{ c *client.Client }

func NewPolicyResource() resource.Resource { return &policyResource{} }

type policyModel struct {
	ID                   types.String `tfsdk:"id"`
	Name                 types.String `tfsdk:"name"`
	Description          types.String `tfsdk:"description"`
	ScheduleUnit         types.String `tfsdk:"schedule_unit"`
	ScheduleFrequency    types.Int64  `tfsdk:"schedule_frequency"`
	ScheduleDaysOfWeek   types.List   `tfsdk:"schedule_days_of_week"`
	ScheduleWeekOfMonth  types.String `tfsdk:"schedule_week_of_month"`
	RetentionDuration    types.Int64  `tfsdk:"retention_duration"`
	RetentionUnit        types.String `tfsdk:"retention_unit"`
	DataLockDuration     types.Int64  `tfsdk:"data_lock_duration"`
	DataLockUnit         types.String `tfsdk:"data_lock_unit"`
	Retries              types.Int64  `tfsdk:"retries"`
	RetryIntervalMinutes types.Int64  `tfsdk:"retry_interval_minutes"`
	ExtendedRetention    types.List   `tfsdk:"extended_retention"`
	ArchivalTargets      types.List   `tfsdk:"archival_targets"`
	ReplicationTargets   types.List   `tfsdk:"replication_targets"`

	LogBackup               types.Object `tfsdk:"log_backup"`
	CDP                     types.Object `tfsdk:"cdp"`
	BlackoutWindows         types.List   `tfsdk:"blackout_windows"`
	CloudReplicationTargets types.List   `tfsdk:"cloud_replication_targets"`
}

type replicaModel struct {
	ClusterID         types.Int64  `tfsdk:"cluster_id"`
	ScheduleUnit      types.String `tfsdk:"schedule_unit"`
	ScheduleFrequency types.Int64  `tfsdk:"schedule_frequency"`
	DayOfWeek         types.String `tfsdk:"day_of_week"`
	WeekOfMonth       types.String `tfsdk:"week_of_month"`
	RetentionUnit     types.String `tfsdk:"retention_unit"`
	RetentionDuration types.Int64  `tfsdk:"retention_duration"`
	CopyOnRunSuccess  types.Bool   `tfsdk:"copy_on_run_success"`
	DataLock          types.Object `tfsdk:"data_lock"`
}

var replicaType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"cluster_id": types.Int64Type, "schedule_unit": types.StringType, "schedule_frequency": types.Int64Type,
	"day_of_week": types.StringType, "week_of_month": types.StringType,
	"retention_unit": types.StringType, "retention_duration": types.Int64Type, "copy_on_run_success": types.BoolType,
	"data_lock": dataLockType,
}}

type extRetModel struct {
	ScheduleUnit      types.String `tfsdk:"schedule_unit"`
	ScheduleFrequency types.Int64  `tfsdk:"schedule_frequency"`
	RetentionUnit     types.String `tfsdk:"retention_unit"`
	RetentionDuration types.Int64  `tfsdk:"retention_duration"`
}

type archiveModel struct {
	TargetID          types.Int64  `tfsdk:"target_id"`
	ScheduleUnit      types.String `tfsdk:"schedule_unit"`
	ScheduleFrequency types.Int64  `tfsdk:"schedule_frequency"`
	DayOfWeek         types.String `tfsdk:"day_of_week"`
	WeekOfMonth       types.String `tfsdk:"week_of_month"`
	RetentionUnit     types.String `tfsdk:"retention_unit"`
	RetentionDuration types.Int64  `tfsdk:"retention_duration"`
	CopyOnRunSuccess  types.Bool   `tfsdk:"copy_on_run_success"`
}

var extRetType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"schedule_unit": types.StringType, "schedule_frequency": types.Int64Type,
	"retention_unit": types.StringType, "retention_duration": types.Int64Type,
}}

var archiveType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"target_id": types.Int64Type, "schedule_unit": types.StringType, "schedule_frequency": types.Int64Type,
	"day_of_week": types.StringType, "week_of_month": types.StringType,
	"retention_unit": types.StringType, "retention_duration": types.Int64Type, "copy_on_run_success": types.BoolType,
}}

func (r *policyResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_policy"
}

func (r *policyResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A protection policy (v2 data-protect/policies): base schedule and retention, optional extended retention, " +
			"archival (cloud) targets, replication (remote cluster) targets and cloud (AWS / Azure) replication, log backups, CDP and " +
			"blackout windows. Edits are applied as GET + overlay + PUT, so policy settings this resource doesn't model are left untouched. " +
			"`archival_targets` and `replication_targets` are authoritative: ones added elsewhere are removed on the next apply. " +
			"`log_backup`, `cdp`, `blackout_windows` and `cloud_replication_targets` are not managed until you set them; after that they are authoritative.",
		Attributes: map[string]schema.Attribute{
			"id":          schema.StringAttribute{Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"name":        schema.StringAttribute{Required: true},
			"description": schema.StringAttribute{Optional: true},
			"schedule_unit": schema.StringAttribute{
				Required:    true,
				Description: "How often the base (incremental) backup runs: Minutes, Hours, Days, Weeks or Months.",
			},
			"schedule_frequency": schema.Int64Attribute{
				Optional: true, Computed: true, Default: int64default.StaticInt64(1),
				Description: "Every N minutes/hours/days. Ignored for Weeks and Months.",
			},
			"schedule_days_of_week": schema.ListAttribute{
				Optional: true, Computed: true, ElementType: types.StringType,
				Default:     listdefault.StaticValue(types.ListValueMust(types.StringType, []attr.Value{types.StringValue("Sunday")})),
				Description: "Weekdays for a Weeks schedule. For Months, exactly one weekday (used with schedule_week_of_month). Ignored otherwise.",
			},
			"schedule_week_of_month": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString("First"),
				Description: "First, Second, Third, Fourth or Last. Used by a Months schedule only.",
			},
			"retention_duration": schema.Int64Attribute{Required: true},
			"retention_unit":     schema.StringAttribute{Required: true, Description: "Days, Weeks, Months or Years."},
			"data_lock_duration": schema.Int64Attribute{
				Optional: true,
				Description: "WORM data lock duration (Compliance mode, needs cluster 6.6.0d+). " +
					"WARNING: a Compliance lock cannot be shortened or removed by anyone, including Cohesity support, until it expires. " +
					"Applied to the base retention and to every extended retention. Set together with data_lock_unit.",
			},
			"data_lock_unit":         schema.StringAttribute{Optional: true, Description: "Days, Weeks, Months or Years."},
			"retries":                schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(3)},
			"retry_interval_minutes": schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(5)},
			"extended_retention": schema.ListNestedAttribute{
				Optional:    true,
				Description: "Keep selected runs longer, e.g. weekly runs for a year.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"schedule_unit":      schema.StringAttribute{Required: true, Description: "Days, Weeks, Months or Years."},
					"schedule_frequency": schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(1)},
					"retention_unit":     schema.StringAttribute{Required: true, Description: "Days, Weeks, Months or Years."},
					"retention_duration": schema.Int64Attribute{Required: true},
				}},
			},
			"archival_targets": schema.ListNestedAttribute{
				Optional:    true,
				Description: "Archive backups to an external (cloud) target -- see `cohesity_external_target`.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"target_id":          schema.Int64Attribute{Required: true, Description: "External target ID (`cohesity_external_target.x.id`)."},
					"schedule_unit":      schema.StringAttribute{Required: true, Description: "Runs (every run), Days, Weeks, Months or Years."},
					"schedule_frequency": schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(1), Description: "Ignored for Runs."},
					"day_of_week":        schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("Sunday"), Description: "Used by Weeks and Months schedules."},
					"week_of_month":      schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("First"), Description: "Used by Months schedules."},
					"retention_unit":     schema.StringAttribute{Required: true, Description: "Days, Weeks, Months or Years."},
					"retention_duration": schema.Int64Attribute{Required: true},
					"copy_on_run_success": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(false),
						Description: "Archive only after the run succeeds."},
				}},
			},
			"replication_targets": schema.ListNestedAttribute{
				Optional: true,
				Description: "Replicate backups to a remote cluster -- see `cohesity_remote_cluster`. The remote cluster must be " +
					"registered with `purpose` including `Replication`.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"cluster_id":         schema.Int64Attribute{Required: true, Description: "Remote cluster ID (`cohesity_remote_cluster.x.id`)."},
					"schedule_unit":      schema.StringAttribute{Required: true, Description: "Runs (every run), Days, Weeks, Months or Years."},
					"schedule_frequency": schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(1), Description: "Ignored for Runs."},
					"day_of_week":        schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("Sunday"), Description: "Used by Weeks and Months schedules."},
					"week_of_month":      schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("First"), Description: "Used by Months schedules."},
					"retention_unit":     schema.StringAttribute{Required: true, Description: "How long the replica is kept on the remote cluster: Days, Weeks, Months or Years."},
					"retention_duration": schema.Int64Attribute{Required: true},
					"copy_on_run_success": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(false),
						Description: "Replicate only after the run succeeds."},
					"data_lock": dataLockAttribute("the replica on the remote cluster"),
				}},
			},
		},
	}
	for k, v := range policyFeatureAttributes() {
		resp.Schema.Attributes[k] = v
	}
}

func (r *policyResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *policyResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

func known(s types.String) bool { return !s.IsNull() && !s.IsUnknown() }

func (r *policyResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m policyModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	bad := func(attrName string, v string, allowed []string) {
		resp.Diagnostics.AddAttributeError(path.Root(attrName), "Invalid value",
			fmt.Sprintf("%q is not valid; use one of: %s", v, strings.Join(allowed, ", ")))
	}
	if known(m.ScheduleUnit) && !inList(m.ScheduleUnit.ValueString(), policyScheduleUnits...) {
		bad("schedule_unit", m.ScheduleUnit.ValueString(), policyScheduleUnits)
	}
	if known(m.RetentionUnit) && !inList(m.RetentionUnit.ValueString(), policyRetentionUnits...) {
		bad("retention_unit", m.RetentionUnit.ValueString(), policyRetentionUnits)
	}
	if known(m.ScheduleWeekOfMonth) && !inList(m.ScheduleWeekOfMonth.ValueString(), weeksOfMonth...) {
		bad("schedule_week_of_month", m.ScheduleWeekOfMonth.ValueString(), weeksOfMonth)
	}
	if known(m.DataLockUnit) && !inList(m.DataLockUnit.ValueString(), policyRetentionUnits...) {
		bad("data_lock_unit", m.DataLockUnit.ValueString(), policyRetentionUnits)
	}
	if !m.DataLockDuration.IsUnknown() && !m.DataLockUnit.IsUnknown() && m.DataLockDuration.IsNull() != m.DataLockUnit.IsNull() {
		resp.Diagnostics.AddAttributeError(path.Root("data_lock_duration"), "Incomplete data lock",
			"data_lock_duration and data_lock_unit must be set together.")
	}
	if known(m.ScheduleUnit) && !m.ScheduleDaysOfWeek.IsUnknown() && !m.ScheduleDaysOfWeek.IsNull() {
		var days []string
		if !m.ScheduleDaysOfWeek.ElementsAs(ctx, &days, false).HasError() {
			for _, d := range days {
				if !inList(d, weekdays...) {
					bad("schedule_days_of_week", d, weekdays)
				}
			}
			if m.ScheduleUnit.ValueString() == "Months" && len(days) != 1 {
				resp.Diagnostics.AddAttributeError(path.Root("schedule_days_of_week"), "Invalid value",
					"A Months schedule takes exactly one weekday.")
			}
		}
	}

	if !m.ExtendedRetention.IsUnknown() && !m.ExtendedRetention.IsNull() {
		var ext []extRetModel
		if !m.ExtendedRetention.ElementsAs(ctx, &ext, false).HasError() {
			for _, e := range ext {
				if known(e.ScheduleUnit) && !inList(e.ScheduleUnit.ValueString(), policyRetentionUnits...) {
					bad("extended_retention", e.ScheduleUnit.ValueString(), policyRetentionUnits)
				}
				if known(e.RetentionUnit) && !inList(e.RetentionUnit.ValueString(), policyRetentionUnits...) {
					bad("extended_retention", e.RetentionUnit.ValueString(), policyRetentionUnits)
				}
			}
		}
	}
	if !m.ArchivalTargets.IsUnknown() && !m.ArchivalTargets.IsNull() {
		var arch []archiveModel
		if !m.ArchivalTargets.ElementsAs(ctx, &arch, false).HasError() {
			for _, a := range arch {
				if known(a.ScheduleUnit) && !inList(a.ScheduleUnit.ValueString(), archiveScheduleUnits...) {
					bad("archival_targets", a.ScheduleUnit.ValueString(), archiveScheduleUnits)
				}
				if known(a.RetentionUnit) && !inList(a.RetentionUnit.ValueString(), policyRetentionUnits...) {
					bad("archival_targets", a.RetentionUnit.ValueString(), policyRetentionUnits)
				}
			}
		}
	}
	if !m.ReplicationTargets.IsUnknown() && !m.ReplicationTargets.IsNull() {
		var reps []replicaModel
		if !m.ReplicationTargets.ElementsAs(ctx, &reps, false).HasError() {
			for _, a := range reps {
				if known(a.ScheduleUnit) && !inList(a.ScheduleUnit.ValueString(), replicaScheduleUnits...) {
					bad("replication_targets", a.ScheduleUnit.ValueString(), replicaScheduleUnits)
				}
				if known(a.RetentionUnit) && !inList(a.RetentionUnit.ValueString(), policyRetentionUnits...) {
					bad("replication_targets", a.RetentionUnit.ValueString(), policyRetentionUnits)
				}
			}
		}
	}
	validatePolicyFeatures(ctx, m, &resp.Diagnostics)
}

// ---------------------------------------------------------------- bodies

func scheduleBody(unit string, freq int64, days []string, week string) map[string]any {
	s := map[string]any{"unit": unit}
	switch unit {
	case "Minutes":
		s["minuteSchedule"] = map[string]any{"frequency": freq}
	case "Hours":
		s["hourSchedule"] = map[string]any{"frequency": freq}
	case "Days":
		s["daySchedule"] = map[string]any{"frequency": freq}
	case "Weeks":
		s["weekSchedule"] = map[string]any{"dayOfWeek": days}
	case "Months":
		d := "Sunday"
		if len(days) > 0 {
			d = days[0]
		}
		s["monthSchedule"] = map[string]any{"dayOfWeek": []string{d}, "weekOfMonth": week}
	}
	return s
}

func retentionBody(unit string, dur int64, lockDur *int64, lockUnit string) map[string]any {
	r := map[string]any{"unit": unit, "duration": dur}
	if lockDur != nil {
		r["dataLockConfig"] = map[string]any{"mode": "Compliance", "unit": lockUnit, "duration": *lockDur}
	}
	return r
}

// vaultNames maps external target ID -> name (v1 vaults, as policyTool.ps1 does).
func vaultNames(ctx context.Context, c *client.Client) (map[int64]string, error) {
	var vaults []any
	if err := c.Do(ctx, "GET", "v1", "vaults", nil, &vaults); err != nil {
		return nil, fmt.Errorf("listing external targets: %w", err)
	}
	out := map[int64]string{}
	for _, v := range vaults {
		if id, ok := asInt64(dig(v, "id")); ok {
			out[id] = asString(dig(v, "name"))
		}
	}
	return out, nil
}

// prior is the state before an update (nil on create); see applyPolicyFeatures.
func (r *policyResource) applyPolicy(ctx context.Context, body map[string]any, m policyModel, prior *policyModel) error {
	var days []string
	if !m.ScheduleDaysOfWeek.IsNull() && !m.ScheduleDaysOfWeek.IsUnknown() {
		if d := m.ScheduleDaysOfWeek.ElementsAs(ctx, &days, false); d.HasError() {
			return fmt.Errorf("reading schedule_days_of_week: %v", d)
		}
	}
	var lockDur *int64
	lockUnit := ""
	if !m.DataLockDuration.IsNull() {
		v := m.DataLockDuration.ValueInt64()
		lockDur, lockUnit = &v, m.DataLockUnit.ValueString()
	}

	bp := ensureMap(body, "backupPolicy", map[string]any{})
	reg := ensureMap(bp, "regular", map[string]any{})
	reg["incremental"] = map[string]any{"schedule": scheduleBody(m.ScheduleUnit.ValueString(), m.ScheduleFrequency.ValueInt64(), days, m.ScheduleWeekOfMonth.ValueString())}
	reg["retention"] = retentionBody(m.RetentionUnit.ValueString(), m.RetentionDuration.ValueInt64(), lockDur, lockUnit)

	if err := applyPolicyFeatures(ctx, body, bp, m, prior); err != nil {
		return err
	}

	body["name"] = m.Name.ValueString()
	if m.Description.IsNull() {
		body["description"] = nil
	} else {
		body["description"] = m.Description.ValueString()
	}
	body["retryOptions"] = map[string]any{"retries": m.Retries.ValueInt64(), "retryIntervalMins": m.RetryIntervalMinutes.ValueInt64()}
	if _, ok := body["isCBSEnabled"]; !ok {
		body["isCBSEnabled"] = true // the script sets this on every policy it creates
	}

	var ext []extRetModel
	if !m.ExtendedRetention.IsNull() {
		if d := m.ExtendedRetention.ElementsAs(ctx, &ext, false); d.HasError() {
			return fmt.Errorf("reading extended_retention: %v", d)
		}
	}
	if len(ext) > 0 {
		list := []any{}
		for _, e := range ext {
			list = append(list, map[string]any{
				"schedule":  map[string]any{"unit": e.ScheduleUnit.ValueString(), "frequency": e.ScheduleFrequency.ValueInt64()},
				"retention": retentionBody(e.RetentionUnit.ValueString(), e.RetentionDuration.ValueInt64(), lockDur, lockUnit), // inherits the base lock, like the script
			})
		}
		body["extendedRetention"] = list
	} else {
		delete(body, "extendedRetention")
	}

	var arch []archiveModel
	if !m.ArchivalTargets.IsNull() {
		if d := m.ArchivalTargets.ElementsAs(ctx, &arch, false); d.HasError() {
			return fmt.Errorf("reading archival_targets: %v", d)
		}
	}
	rtp := ensureMap(body, "remoteTargetPolicy", map[string]any{})
	if len(arch) > 0 {
		names, err := vaultNames(ctx, r.c)
		if err != nil {
			return err
		}
		list := []any{}
		for _, a := range arch {
			name, ok := names[a.TargetID.ValueInt64()]
			if !ok {
				return fmt.Errorf("external target %d not found", a.TargetID.ValueInt64())
			}
			list = append(list, map[string]any{
				"schedule":         targetSchedule(a.ScheduleUnit.ValueString(), a.ScheduleFrequency.ValueInt64(), a.DayOfWeek.ValueString(), a.WeekOfMonth.ValueString()),
				"retention":        retentionBody(a.RetentionUnit.ValueString(), a.RetentionDuration.ValueInt64(), nil, ""),
				"copyOnRunSuccess": a.CopyOnRunSuccess.ValueBool(),
				"targetId":         a.TargetID.ValueInt64(),
				"targetName":       name,
				"targetType":       "Cloud",
			})
		}
		rtp["archivalTargets"] = list
	} else {
		delete(rtp, "archivalTargets")
	}

	var reps []replicaModel
	if !m.ReplicationTargets.IsNull() {
		if d := m.ReplicationTargets.ElementsAs(ctx, &reps, false); d.HasError() {
			return fmt.Errorf("reading replication_targets: %v", d)
		}
	}
	// Cloud (AWS / Azure) replicas belong to cloud_replication_targets: kept as they are until that is set, replaced after.
	cloudManaged := cloudReplicasManaged(m, prior)
	list := []any{}
	for _, e := range asSlice(rtp["replicationTargets"]) {
		switch t := asString(dig(e, "targetType")); {
		case t == "RemoteCluster":
		case cloudManaged && (t == "AWS" || t == "Azure"):
		default:
			list = append(list, e)
		}
	}
	cloud, err := cloudReplicaBodies(ctx, m)
	if err != nil {
		return err
	}
	list = append(list, cloud...)
	if len(reps) > 0 {
		names, err := remoteClusterNames(ctx, r.c)
		if err != nil {
			return err
		}
		for _, a := range reps {
			name, ok := names[a.ClusterID.ValueInt64()]
			if !ok {
				return fmt.Errorf("remote cluster %d not found (is it registered?)", a.ClusterID.ValueInt64())
			}
			lock, err := dataLockOf(ctx, a.DataLock)
			if err != nil {
				return err
			}
			list = append(list, map[string]any{
				"schedule":         targetSchedule(a.ScheduleUnit.ValueString(), a.ScheduleFrequency.ValueInt64(), a.DayOfWeek.ValueString(), a.WeekOfMonth.ValueString()),
				"retention":        lockedRetention(a.RetentionUnit.ValueString(), a.RetentionDuration.ValueInt64(), lock),
				"copyOnRunSuccess": a.CopyOnRunSuccess.ValueBool(),
				"targetType":       "RemoteCluster",
				"remoteTargetConfig": map[string]any{
					"clusterId":   a.ClusterID.ValueInt64(),
					"clusterName": name,
				},
			})
		}
	}
	if len(list) > 0 {
		rtp["replicationTargets"] = list
	} else {
		delete(rtp, "replicationTargets")
	}
	return nil
}

// targetSchedule builds the schedule of an archival or replication target (as policyTool.ps1 does).
func targetSchedule(unit string, freq int64, dow, wom string) map[string]any {
	sched := map[string]any{"unit": unit}
	switch unit {
	case "Days", "Years":
		sched["frequency"] = freq
	case "Weeks":
		sched["weekSchedule"] = map[string]any{"dayOfWeek": []string{dow}}
		sched["frequency"] = freq
	case "Months":
		sched["monthSchedule"] = map[string]any{"dayOfWeek": []string{dow}, "weekOfMonth": wom}
		sched["frequency"] = freq
	}
	return sched
}

// parseTargetSchedule is the inverse of targetSchedule: unit, frequency, day of week, week of month.
func parseTargetSchedule(a any) (string, types.Int64, string, string) {
	dow, wom := "Sunday", "First"
	if sub := dig(a, "schedule", "weekSchedule"); sub != nil {
		dow = firstStr(dig(sub, "dayOfWeek"), dow)
	}
	if sub := dig(a, "schedule", "monthSchedule"); sub != nil {
		dow = firstStr(dig(sub, "dayOfWeek"), dow)
		if w := asString(dig(sub, "weekOfMonth")); w != "" {
			wom = w
		}
	}
	return asString(dig(a, "schedule", "unit")), optInt(dig(a, "schedule", "frequency")), dow, wom
}

// ------------------------------------------------------------------ CRUD

func (r *policyResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan policyModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body := map[string]any{"id": nil}
	if err := r.applyPolicy(ctx, body, plan, nil); err != nil {
		resp.Diagnostics.AddError("Building policy failed", err.Error())
		return
	}
	var out map[string]any
	if err := r.c.Do(ctx, "POST", "v2", "data-protect/policies", body, &out); err != nil {
		resp.Diagnostics.AddError("Creating policy failed", err.Error())
		return
	}
	id := asString(out["id"])
	if id == "" {
		resp.Diagnostics.AddError("Create succeeded but response had no id", fmt.Sprintf("%v", out))
		return
	}
	plan.ID = types.StringValue(id)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// findPolicy lists policies and picks one by ID (what policyTool.ps1 does).
func (r *policyResource) findPolicy(ctx context.Context, id string) (map[string]any, error) {
	var out map[string]any
	if err := r.c.Do(ctx, "GET", "v2", "data-protect/policies", nil, &out); err != nil {
		return nil, err
	}
	for _, p := range asSlice(out["policies"]) {
		if asString(dig(p, "id")) == id {
			pm, _ := p.(map[string]any)
			return pm, nil
		}
	}
	return nil, nil
}

func scheduleKey(unit string) string {
	return strings.ToLower(strings.TrimSuffix(unit, "s")) + "Schedule"
}

func optInt(v any) types.Int64 {
	if n, ok := asInt64(v); ok {
		return types.Int64Value(n)
	}
	return types.Int64Value(1)
}

func firstStr(v any, def string) string {
	if s := asSlice(v); len(s) > 0 {
		if str := asString(s[0]); str != "" {
			return str
		}
	}
	return def
}

func (r *policyResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var st policyModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	p, err := r.findPolicy(ctx, st.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Reading policy failed", err.Error())
		return
	}
	if p == nil {
		resp.State.RemoveResource(ctx) // deleted out-of-band
		return
	}

	importing := st.Name.IsNull()
	st.Name = types.StringValue(asString(p["name"]))
	if d := asString(p["description"]); d != "" || !st.Description.IsNull() {
		st.Description = types.StringValue(d)
	}

	reg := dig(p, "backupPolicy", "regular")
	sched := dig(reg, "incremental", "schedule")
	unit := asString(dig(sched, "unit"))
	if unit != "" {
		st.ScheduleUnit = types.StringValue(unit)
		sub := dig(sched, scheduleKey(unit))
		st.ScheduleFrequency = optInt(dig(sub, "frequency"))
		days := []attr.Value{types.StringValue("Sunday")}
		week := "First"
		switch unit {
		case "Weeks":
			if ds := asSlice(dig(sub, "dayOfWeek")); len(ds) > 0 {
				days = nil
				for _, d := range ds {
					days = append(days, types.StringValue(asString(d)))
				}
			}
		case "Months":
			days = []attr.Value{types.StringValue(firstStr(dig(sub, "dayOfWeek"), "Sunday"))}
			if w := asString(dig(sub, "weekOfMonth")); w != "" {
				week = w
			}
		}
		st.ScheduleDaysOfWeek = types.ListValueMust(types.StringType, days)
		st.ScheduleWeekOfMonth = types.StringValue(week)
	}

	ret := dig(reg, "retention")
	if d, ok := asInt64(dig(ret, "duration")); ok {
		st.RetentionDuration = types.Int64Value(d)
	}
	if u := asString(dig(ret, "unit")); u != "" {
		st.RetentionUnit = types.StringValue(u)
	}
	if ld, ok := asInt64(dig(ret, "dataLockConfig", "duration")); ok {
		st.DataLockDuration = types.Int64Value(ld)
		st.DataLockUnit = types.StringValue(asString(dig(ret, "dataLockConfig", "unit")))
	} else {
		st.DataLockDuration = types.Int64Null()
		st.DataLockUnit = types.StringNull()
	}
	if n, ok := asInt64(dig(p, "retryOptions", "retries")); ok {
		st.Retries = types.Int64Value(n)
	}
	if n, ok := asInt64(dig(p, "retryOptions", "retryIntervalMins")); ok {
		st.RetryIntervalMinutes = types.Int64Value(n)
	}

	// extended retention
	var ext []extRetModel
	for _, e := range asSlice(p["extendedRetention"]) {
		rd, _ := asInt64(dig(e, "retention", "duration"))
		ext = append(ext, extRetModel{
			ScheduleUnit:      types.StringValue(asString(dig(e, "schedule", "unit"))),
			ScheduleFrequency: optInt(dig(e, "schedule", "frequency")),
			RetentionUnit:     types.StringValue(asString(dig(e, "retention", "unit"))),
			RetentionDuration: types.Int64Value(rd),
		})
	}
	if len(ext) == 0 && st.ExtendedRetention.IsNull() {
		st.ExtendedRetention = types.ListNull(extRetType)
	} else {
		l, d := types.ListValueFrom(ctx, extRetType, ext)
		resp.Diagnostics.Append(d...)
		st.ExtendedRetention = l
	}

	// archival targets
	var arch []archiveModel
	for _, a := range asSlice(dig(p, "remoteTargetPolicy", "archivalTargets")) {
		tid, _ := asInt64(dig(a, "targetId"))
		rd, _ := asInt64(dig(a, "retention", "duration"))
		unit, freq, dow, wom := parseTargetSchedule(a)
		copyOK, _ := dig(a, "copyOnRunSuccess").(bool)
		arch = append(arch, archiveModel{
			TargetID: types.Int64Value(tid), ScheduleUnit: types.StringValue(unit),
			ScheduleFrequency: freq,
			DayOfWeek:         types.StringValue(dow), WeekOfMonth: types.StringValue(wom),
			RetentionUnit: types.StringValue(asString(dig(a, "retention", "unit"))), RetentionDuration: types.Int64Value(rd),
			CopyOnRunSuccess: types.BoolValue(copyOK),
		})
	}
	if len(arch) == 0 && st.ArchivalTargets.IsNull() {
		st.ArchivalTargets = types.ListNull(archiveType)
	} else {
		l, d := types.ListValueFrom(ctx, archiveType, arch)
		resp.Diagnostics.Append(d...)
		st.ArchivalTargets = l
	}

	// replication targets (remote clusters only; other replica kinds are left alone on update)
	var reps []replicaModel
	for _, a := range asSlice(dig(p, "remoteTargetPolicy", "replicationTargets")) {
		if asString(dig(a, "targetType")) != "RemoteCluster" {
			continue
		}
		cid, _ := asInt64(dig(a, "remoteTargetConfig", "clusterId"))
		rd, _ := asInt64(dig(a, "retention", "duration"))
		unit, freq, dow, wom := parseTargetSchedule(a)
		copyOK, _ := dig(a, "copyOnRunSuccess").(bool)
		reps = append(reps, replicaModel{
			ClusterID: types.Int64Value(cid), ScheduleUnit: types.StringValue(unit), ScheduleFrequency: freq,
			DayOfWeek: types.StringValue(dow), WeekOfMonth: types.StringValue(wom),
			RetentionUnit: types.StringValue(asString(dig(a, "retention", "unit"))), RetentionDuration: types.Int64Value(rd),
			CopyOnRunSuccess: types.BoolValue(copyOK), DataLock: dataLockFromAPI(dig(a, "retention")),
		})
	}
	if len(reps) == 0 && st.ReplicationTargets.IsNull() {
		st.ReplicationTargets = types.ListNull(replicaType)
	} else {
		l, d := types.ListValueFrom(ctx, replicaType, reps)
		resp.Diagnostics.Append(d...)
		st.ReplicationTargets = l
	}
	if err := readPolicyFeatures(ctx, p, &st, importing); err != nil {
		resp.Diagnostics.AddError("Reading policy settings failed", err.Error())
	}
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &st)...)
}

func (r *policyResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, st policyModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body, err := r.findPolicy(ctx, st.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Reading policy before update failed", err.Error())
		return
	}
	if body == nil {
		resp.Diagnostics.AddError("Policy not found", "policy "+st.ID.ValueString()+" no longer exists; run terraform refresh")
		return
	}
	if err := r.applyPolicy(ctx, body, plan, &st); err != nil {
		resp.Diagnostics.AddError("Building policy failed", err.Error())
		return
	}
	if err := r.c.Do(ctx, "PUT", "v2", "data-protect/policies/"+st.ID.ValueString(), body, nil); err != nil {
		resp.Diagnostics.AddError("Updating policy failed", err.Error())
		return
	}
	plan.ID = st.ID
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *policyResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var st policyModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.Do(ctx, "DELETE", "v2", "data-protect/policies/"+st.ID.ValueString(), nil, nil); err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Deleting policy failed", err.Error())
	}
}

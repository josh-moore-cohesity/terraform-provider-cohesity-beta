package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

var optsNone = basetypes.ObjectAsOptions{}

func i64(n int64) types.Int64   { return types.Int64Value(n) }
func str(s string) types.String { return types.StringValue(s) }

func lockObj(t *testing.T, mode string, dur int64, unit string) types.Object {
	t.Helper()
	o, d := types.ObjectValueFrom(context.Background(), dataLockAttrTypes, dataLockModel{Mode: str(mode), Duration: i64(dur), Unit: str(unit)})
	if d.HasError() {
		t.Fatal(d)
	}
	return o
}

func TestLockedRetention(t *testing.T) {
	r := lockedRetention("Days", 30, nil)
	if _, ok := r["dataLockConfig"]; ok {
		t.Fatal("no lock expected")
	}
	r = lockedRetention("Days", 30, &dataLockModel{Mode: str("Administrative"), Duration: i64(7), Unit: str("Days")})
	if dig(r, "dataLockConfig", "mode") != "Administrative" || dig(r, "dataLockConfig", "duration") != int64(7) {
		t.Fatalf("%v", r)
	}
	// a null mode is Compliance
	r = lockedRetention("Days", 30, &dataLockModel{Mode: types.StringNull(), Duration: i64(7), Unit: str("Days")})
	if dig(r, "dataLockConfig", "mode") != "Compliance" {
		t.Fatalf("%v", r)
	}
}

func TestLogBackupRoundTrip(t *testing.T) {
	ctx := context.Background()
	bp := map[string]any{"log": map[string]any{"extra": "kept"}}
	applyLogBackup(bp, logBackupModel{ScheduleUnit: str("Minutes"), ScheduleFrequency: i64(15), RetentionUnit: str("Days"), RetentionDuration: i64(7)}, nil)
	lg := bp["log"].(map[string]any)
	if lg["extra"] != "kept" || dig(lg, "schedule", "minuteSchedule", "frequency") != int64(15) || dig(lg, "retention", "duration") != int64(7) {
		t.Fatalf("%v", lg)
	}
	// round trip through JSON-ish API values
	api := parse(t, `{"schedule":{"unit":"Hours","hourSchedule":{"frequency":2}},"retention":{"unit":"Weeks","duration":3,"dataLockConfig":{"mode":"Compliance","unit":"Days","duration":9}}}`)
	o, err := parseLogBackup(ctx, api)
	if err != nil {
		t.Fatal(err)
	}
	var m logBackupModel
	if d := o.As(ctx, &m, optsNone); d.HasError() {
		t.Fatal(d)
	}
	if m.ScheduleUnit.ValueString() != "Hours" || m.ScheduleFrequency.ValueInt64() != 2 || m.RetentionUnit.ValueString() != "Weeks" || m.DataLock.IsNull() {
		t.Fatalf("%+v", m)
	}
}

func TestCDP(t *testing.T) {
	bp := map[string]any{}
	applyCDP(bp, cdpModel{RetentionUnit: str("Hours"), RetentionDuration: i64(12)}, &dataLockModel{Mode: str("Compliance"), Duration: i64(1), Unit: str("Days")})
	if dig(bp, "cdp", "retention", "unit") != "Hours" || dig(bp, "cdp", "retention", "dataLockConfig", "duration") != int64(1) {
		t.Fatalf("%v", bp)
	}
}

func TestBlackoutKeepsConfigID(t *testing.T) {
	existing := parse(t, `{"w":[{"configId":"abc","day":"Monday","startTime":{"hour":8,"minute":0},"endTime":{"hour":10,"minute":30}}]}`)["w"].([]any)
	ws := []blackoutModel{
		{Day: str("Monday"), StartHour: i64(8), StartMinute: i64(0), EndHour: i64(10), EndMinute: i64(30), TimeZone: str("UTC")},
		{Day: str("Tuesday"), StartHour: i64(8), StartMinute: i64(0), EndHour: i64(10), EndMinute: i64(30), TimeZone: str("UTC")},
	}
	out := blackoutBody(ws, existing)
	if dig(out[0], "configId") != "abc" || dig(out[1], "configId") != nil {
		t.Fatalf("%v", out)
	}
	if dig(out[0], "endTime", "minute") != int64(30) || dig(out[0], "startTime", "timeZone") != "UTC" {
		t.Fatalf("%v", out[0])
	}
	back := parseBlackout(out)
	if len(back) != 2 || back[1].Day.ValueString() != "Tuesday" || back[0].TimeZone.ValueString() != "UTC" {
		t.Fatalf("%+v", back)
	}
}

func TestCloudReplicaBodies(t *testing.T) {
	aws := cloudReplicaModel{Type: str("AWS"), SourceID: i64(5), RegionID: i64(77), ResourceGroupID: types.Int64Null(),
		ScheduleUnit: str("Days"), ScheduleFrequency: i64(1), DayOfWeek: str("Sunday"), WeekOfMonth: str("First"),
		RetentionUnit: str("Weeks"), RetentionDuration: i64(4), CopyOnRunSuccess: types.BoolValue(true)}
	b := cloudReplicaBody(aws, &dataLockModel{Mode: str("Compliance"), Duration: i64(2), Unit: str("Weeks")})
	if b["targetType"] != "AWS" || dig(b, "awsTargetConfig", "region") != int64(77) || dig(b, "awsTargetConfig", "sourceId") != int64(5) ||
		dig(b, "retention", "dataLockConfig", "unit") != "Weeks" || b["copyOnRunSuccess"] != true {
		t.Fatalf("%v", b)
	}
	if _, ok := b["azureTargetConfig"]; ok {
		t.Fatal("no azure config for AWS")
	}
	az := cloudReplicaModel{Type: str("Azure"), SourceID: i64(6), RegionID: types.Int64Null(), ResourceGroupID: i64(9),
		StorageAccountID: types.Int64Null(), StorageContainerID: types.Int64Null(), StorageResourceGroupID: types.Int64Null(),
		ScheduleUnit: str("Runs"), RetentionUnit: str("Days"), RetentionDuration: i64(1)}
	b = cloudReplicaBody(az, nil)
	cfg := b["azureTargetConfig"].(map[string]any)
	if cfg["resourceGroup"] != int64(9) || len(cfg) != 2 { // sourceId + resourceGroup only
		t.Fatalf("%v", cfg)
	}
	// parse back (as JSON from the cluster)
	got := parseCloudReplica(parse(t, `{"targetType":"AWS","schedule":{"unit":"Days","frequency":2},"retention":{"unit":"Days","duration":5},
	  "copyOnRunSuccess":false,"awsTargetConfig":{"sourceId":5,"region":77}}`))
	if got.Type.ValueString() != "AWS" || got.RegionID.ValueInt64() != 77 || got.ScheduleFrequency.ValueInt64() != 2 || !got.ResourceGroupID.IsNull() || !got.DataLock.IsNull() {
		t.Fatalf("%+v", got)
	}
}

func TestPolicyFeaturesAdoptThenAuthoritative(t *testing.T) {
	ctx := context.Background()
	nullModel := func() policyModel {
		return policyModel{
			LogBackup: types.ObjectNull(logBackupAttrTypes), CDP: types.ObjectNull(cdpAttrTypes),
			BlackoutWindows: types.ListNull(blackoutType), CloudReplicationTargets: types.ListNull(cloudReplicaType),
		}
	}
	setLog := func() types.Object {
		o, _ := types.ObjectValueFrom(ctx, logBackupAttrTypes, logBackupModel{ScheduleUnit: str("Hours"), ScheduleFrequency: i64(1), RetentionUnit: str("Days"), RetentionDuration: i64(3), DataLock: types.ObjectNull(dataLockAttrTypes)})
		return o
	}
	newBody := func() (map[string]any, map[string]any) {
		bp := map[string]any{"log": map[string]any{"x": 1}, "cdp": map[string]any{"x": 1}}
		return map[string]any{"backupPolicy": bp, "blackoutWindow": []any{map[string]any{"day": "Monday"}}}, bp
	}

	// never set: everything the cluster has is left alone
	body, bp := newBody()
	if err := applyPolicyFeatures(ctx, body, bp, nullModel(), nil); err != nil {
		t.Fatal(err)
	}
	if bp["log"] == nil || bp["cdp"] == nil || body["blackoutWindow"] == nil {
		t.Fatal("unmanaged settings were removed")
	}
	prior := nullModel()
	if err := applyPolicyFeatures(ctx, body, bp, nullModel(), &prior); err != nil || bp["log"] == nil {
		t.Fatal("null prior must not remove")
	}

	// set before, removed from config now: removed from the policy
	prior = nullModel()
	prior.LogBackup = setLog()
	prior.CDP, _ = types.ObjectValueFrom(ctx, cdpAttrTypes, cdpModel{RetentionUnit: str("Hours"), RetentionDuration: i64(1), DataLock: types.ObjectNull(dataLockAttrTypes)})
	prior.BlackoutWindows, _ = types.ListValueFrom(ctx, blackoutType, []blackoutModel{})
	if err := applyPolicyFeatures(ctx, body, bp, nullModel(), &prior); err != nil {
		t.Fatal(err)
	}
	if _, ok := bp["log"]; ok {
		t.Error("log not removed")
	}
	if _, ok := bp["cdp"]; ok {
		t.Error("cdp not removed")
	}
	if _, ok := body["blackoutWindow"]; ok {
		t.Error("blackout windows not removed")
	}

	// set now: written
	body, bp = newBody()
	m := nullModel()
	m.LogBackup = setLog()
	if err := applyPolicyFeatures(ctx, body, bp, m, nil); err != nil {
		t.Fatal(err)
	}
	if dig(bp, "log", "schedule", "unit") != "Hours" || dig(bp, "log", "x") == nil {
		t.Fatalf("%v", bp["log"])
	}

	if cloudReplicasManaged(nullModel(), nil) || cloudReplicasManaged(nullModel(), &policyModel{CloudReplicationTargets: types.ListNull(cloudReplicaType)}) {
		t.Error("cloud replicas should be unmanaged")
	}
	if !cloudReplicasManaged(nullModel(), &policyModel{CloudReplicationTargets: types.ListValueMust(cloudReplicaType, nil)}) {
		t.Error("cloud replicas set before must stay managed")
	}
}

func TestReadPolicyFeatures(t *testing.T) {
	ctx := context.Background()
	api := parse(t, `{"backupPolicy":{"log":{"schedule":{"unit":"Hours","hourSchedule":{"frequency":1}},"retention":{"unit":"Days","duration":3}},
	  "cdp":{"retention":{"unit":"Hours","duration":6}}},
	  "blackoutWindow":[{"day":"Friday","startTime":{"hour":1,"minute":0,"timeZone":"UTC"},"endTime":{"hour":2,"minute":0,"timeZone":"UTC"}}],
	  "remoteTargetPolicy":{"replicationTargets":[{"targetType":"RemoteCluster"},{"targetType":"AWS","schedule":{"unit":"Runs"},"retention":{"unit":"Days","duration":1},"awsTargetConfig":{"sourceId":1,"region":2}}]}}`)
	fresh := func() policyModel {
		return policyModel{LogBackup: types.ObjectNull(logBackupAttrTypes), CDP: types.ObjectNull(cdpAttrTypes),
			BlackoutWindows: types.ListNull(blackoutType), CloudReplicationTargets: types.ListNull(cloudReplicaType)}
	}
	// not importing, never set: stays null
	st := fresh()
	if err := readPolicyFeatures(ctx, api, &st, false); err != nil {
		t.Fatal(err)
	}
	if !st.LogBackup.IsNull() || !st.CDP.IsNull() || !st.BlackoutWindows.IsNull() || !st.CloudReplicationTargets.IsNull() {
		t.Fatal("unmanaged attributes must stay null")
	}
	// importing: everything is read
	st = fresh()
	if err := readPolicyFeatures(ctx, api, &st, true); err != nil {
		t.Fatal(err)
	}
	if st.LogBackup.IsNull() || st.CDP.IsNull() || len(st.BlackoutWindows.Elements()) != 1 || len(st.CloudReplicationTargets.Elements()) != 1 {
		t.Fatalf("import should populate: %+v", st)
	}
	// set before, gone on the cluster: back to null so the plan re-adds it
	st2 := st
	if err := readPolicyFeatures(ctx, parse(t, `{"backupPolicy":{}}`), &st2, false); err != nil {
		t.Fatal(err)
	}
	if !st2.LogBackup.IsNull() || !st2.CDP.IsNull() || !st2.BlackoutWindows.IsNull() {
		t.Fatal("removed settings should read back null")
	}
}

func TestValidatePolicyFeatures(t *testing.T) {
	ctx := context.Background()
	base := policyModel{LogBackup: types.ObjectNull(logBackupAttrTypes), CDP: types.ObjectNull(cdpAttrTypes),
		BlackoutWindows: types.ListNull(blackoutType), CloudReplicationTargets: types.ListNull(cloudReplicaType), ReplicationTargets: types.ListNull(replicaType)}
	check := func(name string, m policyModel, wantErr bool) {
		t.Helper()
		var d diag.Diagnostics
		validatePolicyFeatures(ctx, m, &d)
		if d.HasError() != wantErr {
			t.Errorf("%s: error=%v want %v: %v", name, d.HasError(), wantErr, d)
		}
	}
	check("nothing set", base, false)

	cdp := func(unit string, dur int64) policyModel {
		m := base
		m.CDP, _ = types.ObjectValueFrom(ctx, cdpAttrTypes, cdpModel{RetentionUnit: str(unit), RetentionDuration: i64(dur), DataLock: types.ObjectNull(dataLockAttrTypes)})
		return m
	}
	check("cdp ok", cdp("Hours", 4), false)
	check("cdp bad unit", cdp("Days", 4), true)
	check("cdp zero", cdp("Hours", 0), true)

	bw := func(day string, sh int64) policyModel {
		m := base
		m.BlackoutWindows, _ = types.ListValueFrom(ctx, blackoutType, []blackoutModel{{Day: str(day), StartHour: i64(sh), StartMinute: i64(0), EndHour: i64(23), EndMinute: i64(59), TimeZone: str("UTC")}})
		return m
	}
	check("blackout ok", bw("Monday", 1), false)
	check("blackout bad day", bw("Funday", 1), true)
	check("blackout bad hour", bw("Monday", 24), true)

	cloud := func(c cloudReplicaModel) policyModel {
		m := base
		m.CloudReplicationTargets, _ = types.ListValueFrom(ctx, cloudReplicaType, []cloudReplicaModel{c})
		return m
	}
	n := types.Int64Null()
	ok := cloudReplicaModel{Type: str("AWS"), SourceID: i64(1), RegionID: i64(2), ResourceGroupID: n, StorageAccountID: n, StorageContainerID: n, StorageResourceGroupID: n,
		ScheduleUnit: str("Days"), ScheduleFrequency: i64(1), DayOfWeek: str("Sunday"), WeekOfMonth: str("First"), RetentionUnit: str("Days"), RetentionDuration: i64(1),
		CopyOnRunSuccess: types.BoolValue(false), DataLock: types.ObjectNull(dataLockAttrTypes)}
	check("aws ok", cloud(ok), false)
	noRegion := ok
	noRegion.RegionID = n
	check("aws no region", cloud(noRegion), true)
	mixed := ok
	mixed.ResourceGroupID = i64(3)
	check("aws with azure field", cloud(mixed), true)
	azRegion := ok
	azRegion.Type = str("Azure")
	check("azure with region", cloud(azRegion), true)
	badType := ok
	badType.Type = str("GCP")
	check("bad type", cloud(badType), true)
	lock := ok
	lock.DataLock = lockObj(t, "Weird", 1, "Days")
	check("bad lock mode", cloud(lock), true)
	lock.DataLock = lockObj(t, "Administrative", 1, "Days")
	check("good lock", cloud(lock), false)
}

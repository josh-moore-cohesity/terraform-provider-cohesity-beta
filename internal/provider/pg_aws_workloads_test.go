package provider

import (
	"context"
	"encoding/json"
	"sort"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	rschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

var (
	tctx      = context.Background()
	objAsOpts = basetypes.ObjectAsOptions{}
)

func idSet(t *testing.T, ids ...int64) types.Set {
	t.Helper()
	s, d := types.SetValueFrom(tctx, types.Int64Type, append([]int64{}, ids...)) // never a nil slice: that would be a null set
	if d.HasError() {
		t.Fatal(d)
	}
	return s
}

func strSet(t *testing.T, v ...string) types.Set {
	t.Helper()
	s, d := types.SetValueFrom(tctx, types.StringType, v)
	if d.HasError() {
		t.Fatal(d)
	}
	return s
}

func tagList(t *testing.T, groups [][]int64) types.List {
	t.Helper()
	l, d := types.ListValueFrom(tctx, tagGroupsType, groups)
	if d.HasError() {
		t.Fatal(d)
	}
	return l
}

func s3Obj(t *testing.T, m s3ParamsModel) types.Object {
	t.Helper()
	o, d := types.ObjectValueFrom(tctx, s3ParamsAttrTypes, m)
	if d.HasError() {
		t.Fatal(d)
	}
	return o
}

func redshiftObj(t *testing.T, m redshiftParamsModel) types.Object {
	t.Helper()
	o, d := types.ObjectValueFrom(tctx, redshiftParamsAttrTypes, m)
	if d.HasError() {
		t.Fatal(d)
	}
	return o
}

func rdsObj(t *testing.T, m rdsParamsModel) types.Object {
	t.Helper()
	o, d := types.ObjectValueFrom(tctx, rdsParamsAttrTypes, m)
	if d.HasError() {
		t.Fatal(d)
	}
	return o
}

// emptyPG is a model with every block null (and typed), as a plan would carry.
func emptyPG(env string) pgModel {
	m := pgModel{Environment: types.StringValue(env), AzureParams: types.ObjectNull(azureParamsAttrTypes), AWSParams: types.ObjectNull(awsParamsAttrTypes)}
	nullWorkloadBlocks(&m)
	return m
}

func fullS3(t *testing.T) s3ParamsModel {
	m := newS3Model()
	m.SourceID = types.Int64Value(7)
	m.ObjectIDs = idSet(t, 1, 2)
	m.ExcludeObjectIDs = idSet(t, 3)
	m.BackupObjectLevelACLs = types.BoolValue(true)
	m.BaselineIncrementalFrequency = types.StringValue("Weekly")
	m.InventoryReportDestination = types.StringValue("inv-bucket")
	m.InventoryReportDestinationPrefix = types.StringValue("reports/")
	m.InventoryReportFrequency = types.StringValue("Monthly")
	m.SkipOnError = types.BoolValue(false)
	m.StorageClass = strSet(t, "AmazonS3StandardIA", "AmazonS3Standard")
	return m
}

// config -> request body -> (JSON, as the cluster would hand it back) -> state must give back the same object, or Terraform would show a
// permanent diff.
func roundTrip(t *testing.T, w awsWorkload, pg pgModel, in types.Object) types.Object {
	t.Helper()
	inputs, err := workloadInputs(tctx, pg, w, true)
	if err != nil {
		t.Fatal(err)
	}
	body := map[string]any{}
	if err := applyObjWorkload(body, w, inputs, "src"); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(map[string]any{"environment": w.Env, "awsParams": body["awsParams"]})
	if err != nil {
		t.Fatal(err)
	}
	got, err := readWorkloadBlock(tctx, parse(t, string(b)), w, in, false)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestS3RoundTrip(t *testing.T) {
	w := awsWorkloads["kAwsS3"]
	o := s3Obj(t, fullS3(t))
	pg := emptyPG("kAwsS3")
	pg.S3Params = o
	if got := roundTrip(t, w, pg, o); !got.Equal(o) {
		t.Fatalf("round trip changed the block:\n got  %v\n want %v", got, o)
	}
}

func TestRedshiftRoundTrip(t *testing.T) {
	w := awsWorkloads["kAWSRedshift"]
	m := newRedshiftModel()
	m.SourceID = types.Int64Value(7)
	m.ObjectIDs = idSet(t, 10)
	m.IncludeTagIDs = tagList(t, [][]int64{{1, 2}, {3}})
	m.ExcludeTagIDs = tagList(t, [][]int64{{4}})
	m.BucketAutoCreate = types.BoolValue(false)
	m.CloudStorageBucketName = types.StringValue("stage")
	o := redshiftObj(t, m)
	pg := emptyPG("kAWSRedshift")
	pg.RedshiftParams = o
	if got := roundTrip(t, w, pg, o); !got.Equal(o) {
		t.Fatalf("round trip changed the block:\n got  %v\n want %v", got, o)
	}
}

func TestRDSRoundTrip(t *testing.T) {
	for _, env := range []string{"kRDSSnapshotManager", "kAWSMySQL", "kRDSPostgresSnapshotManager"} {
		w := awsWorkloads[env]
		m := newRDSModel()
		m.SourceID = types.Int64Value(7)
		m.ObjectIDs = idSet(t, 10, 11)
		m.ExcludeObjectIDs = idSet(t, 12)
		if w.IncludeTag != "" {
			m.IncludeTagIDs = tagList(t, [][]int64{{1}})
		}
		o := rdsObj(t, m)
		pg := emptyPG(env)
		pg.RDSParams = o
		if got := roundTrip(t, w, pg, o); !got.Equal(o) {
			t.Fatalf("%s: round trip changed the block:\n got  %v\n want %v", env, got, o)
		}
	}
}

func TestWorkloadRequestBody(t *testing.T) {
	w := awsWorkloads["kAwsS3"]
	pg := emptyPG("kAwsS3")
	pg.S3Params = s3Obj(t, fullS3(t))
	in, err := workloadInputs(tctx, pg, w, true)
	if err != nil {
		t.Fatal(err)
	}
	body := map[string]any{}
	if err := applyObjWorkload(body, w, in, "my-aws"); err != nil {
		t.Fatal(err)
	}
	aws := body["awsParams"].(map[string]any)
	if aws["protectionType"] != "kAwsS3" {
		t.Fatalf("protectionType = %v", aws["protectionType"])
	}
	p := aws["s3ProtectionTypeParams"].(map[string]any)
	if p["sourceId"] != int64(7) || p["sourceName"] != "my-aws" {
		t.Fatalf("source = %v %v", p["sourceId"], p["sourceName"])
	}
	if got := idsOf(asSlice(p["objects"])); len(got) != 2 {
		t.Fatalf("objects = %v", p["objects"])
	}
	sc := p["storageClass"].([]string)
	if !sort.StringsAreSorted(sc) || len(sc) != 2 {
		t.Fatalf("storageClass = %v", sc)
	}
	for _, k := range []string{"backupObjectLevelACLs", "baselineIncrementalFrequency", "inventoryReportDestination", "inventoryReportDestinationPrefix", "inventoryReportFrequency", "skipOnError"} {
		if _, ok := p[k]; !ok {
			t.Errorf("%s missing from the request", k)
		}
	}
	if _, ok := p["indexingPolicy"]; ok {
		t.Error("workload groups have no indexingPolicy")
	}
}

// Omitted optional settings must not be sent, and the group's own settings must survive an update.
func TestWorkloadUpdateKeepsUnmanaged(t *testing.T) {
	w := awsWorkloads["kAwsS3"]
	g := parse(t, `{"environment":"kAwsS3","awsParams":{"protectionType":"kAwsS3","s3ProtectionTypeParams":{
	  "sourceId":7,"objects":[{"id":1,"perObject":{"x":1}},{"id":9}],"skipOnError":true,"storageClass":["AmazonS3Standard"],"unknownToUs":{"y":2}}}}`)
	m := newS3Model()
	m.SourceID = types.Int64Value(7)
	m.ObjectIDs = idSet(t, 1, 2)
	pg := emptyPG("kAwsS3")
	pg.S3Params = s3Obj(t, m)
	in, err := workloadInputs(tctx, pg, w, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyObjWorkload(g, w, in, ""); err != nil {
		t.Fatal(err)
	}
	p := dig(g, "awsParams", "s3ProtectionTypeParams").(map[string]any)
	ids := idsOf(asSlice(p["objects"]))
	if len(ids) != 2 || ids[0] != 1 || ids[1] != 2 {
		t.Fatalf("objects = %v", ids)
	}
	if dig(asSlice(p["objects"])[0], "perObject") == nil {
		t.Error("per-object settings were lost")
	}
	if p["skipOnError"] != true || p["unknownToUs"] == nil || len(asSlice(p["storageClass"])) != 1 {
		t.Errorf("unmanaged settings were changed: %v", p)
	}
}

func TestWorkloadObjectsUnmanaged(t *testing.T) {
	w := awsWorkloads["kAWSRedshift"]
	g := parse(t, `{"environment":"kAWSRedshift","awsParams":{"protectionType":"kAWSRedshift","redshiftProtectionTypeParams":{"sourceId":7,"objects":[{"id":1},{"id":2}]}}}`)
	m := newRedshiftModel() // object_ids omitted
	m.SourceID = types.Int64Value(7)
	m.InitialObjectIDs = idSet(t, 1)
	pg := emptyPG("kAWSRedshift")
	pg.RedshiftParams = redshiftObj(t, m)

	in, _ := workloadInputs(tctx, pg, w, false) // update: the seed is ignored, the list is left alone
	if in.IDs != nil {
		t.Fatalf("update must not manage the list, got %v", *in.IDs)
	}
	if err := applyObjWorkload(g, w, in, ""); err != nil {
		t.Fatal(err)
	}
	if got := idsOf(asSlice(dig(g, "awsParams", "redshiftProtectionTypeParams", "objects"))); len(got) != 2 {
		t.Fatalf("objects = %v", got)
	}
	in, _ = workloadInputs(tctx, pg, w, true) // create: the seed is sent
	if in.IDs == nil || len(*in.IDs) != 1 {
		t.Fatalf("seed not used on create: %v", in.IDs)
	}

	// state: the list stays null (members own it), the seed is kept
	got, err := readWorkloadBlock(tctx, g, w, redshiftObj(t, m), false)
	if err != nil {
		t.Fatal(err)
	}
	var out redshiftParamsModel
	got.As(tctx, &out, objAsOpts)
	if !out.ObjectIDs.IsNull() || out.InitialObjectIDs.IsNull() {
		t.Fatalf("object_ids = %v, initial_object_ids = %v", out.ObjectIDs, out.InitialObjectIDs)
	}
	// import: no prior state, the cluster's list is taken
	got, err = readWorkloadBlock(tctx, g, w, types.ObjectNull(redshiftParamsAttrTypes), true)
	if err != nil {
		t.Fatal(err)
	}
	got.As(tctx, &out, objAsOpts)
	if len(out.ObjectIDs.Elements()) != 2 || out.SourceID.ValueInt64() != 7 {
		t.Fatalf("import: %v", out)
	}
}

func TestValidateObjInputs(t *testing.T) {
	empty := []int64{}
	one := []int64{1}
	s3, rs, pg := awsWorkloads["kAwsS3"], awsWorkloads["kAWSRedshift"], awsWorkloads["kRDSPostgresSnapshotManager"]
	for name, tc := range map[string]struct {
		w   awsWorkload
		in  objInputs
		bad bool
	}{
		"omitted list ok":                {s3, objInputs{}, false},
		"list ok":                        {s3, objInputs{IDs: &one}, false},
		"explicit empty":                 {s3, objInputs{IDs: &empty}, true},
		"empty with tags ok":             {rs, objInputs{IDs: &empty, Include: [][]int64{{1}}}, false},
		"empty without tags":             {rs, objInputs{IDs: &empty}, true},
		"tags where unsupported":         {pg, objInputs{IDs: &one, Include: [][]int64{{1}}}, true},
		"empty tag group":                {rs, objInputs{IDs: &one, Include: [][]int64{{}}}, true},
		"empty exclude tag group":        {rs, objInputs{IDs: &one, Exclude: [][]int64{{}}}, true},
		"postgres no tags, list ok":      {pg, objInputs{IDs: &one}, false},
		"postgres explicit empty":        {pg, objInputs{IDs: &empty}, true},
		"redshift tags and list ok":      {rs, objInputs{IDs: &one, Include: [][]int64{{1, 2}}, Exclude: [][]int64{{3}}}, false},
		"s3 gets no tags":                {s3, objInputs{IDs: &one, Exclude: [][]int64{{3}}}, true},
		"omitted list with tags is fine": {rs, objInputs{Include: [][]int64{{1}}}, false},
	} {
		if err := validateObjInputs(tc.w, tc.in); (err != nil) != tc.bad {
			t.Errorf("%s: err = %v, want error = %v", name, err, tc.bad)
		}
	}
}

func TestValidateWorkloadBlock(t *testing.T) {
	check := func(name string, w awsWorkload, pg pgModel, wantErr bool) {
		t.Helper()
		var resp resource.ValidateConfigResponse
		validateWorkload(tctx, pg, w, &resp)
		if resp.Diagnostics.HasError() != wantErr {
			t.Errorf("%s: diagnostics = %v, want error = %v", name, resp.Diagnostics, wantErr)
		}
	}
	s3w := awsWorkloads["kAwsS3"]
	good := fullS3(t)
	pg := emptyPG("kAwsS3")
	pg.S3Params = s3Obj(t, good)
	check("valid s3", s3w, pg, false)

	both := good
	both.InitialObjectIDs = idSet(t, 5)
	pg.S3Params = s3Obj(t, both)
	check("object_ids and initial_object_ids", s3w, pg, true)

	badFreq := good
	badFreq.BaselineIncrementalFrequency = types.StringValue("Hourly")
	pg.S3Params = s3Obj(t, badFreq)
	check("bad baseline frequency", s3w, pg, true)

	badInv := good
	badInv.InventoryReportFrequency = types.StringValue("Daily") // Daily is a baseline value, not an inventory one
	pg.S3Params = s3Obj(t, badInv)
	check("bad inventory frequency", s3w, pg, true)

	badClass := good
	badClass.StorageClass = strSet(t, "Glacier")
	pg.S3Params = s3Obj(t, badClass)
	check("bad storage class", s3w, pg, true)

	emptyList := good
	emptyList.ObjectIDs = idSet(t)
	pg.S3Params = s3Obj(t, emptyList)
	check("explicit empty list", s3w, pg, true)

	unknownSrc := good
	unknownSrc.SourceID = types.Int64Unknown()
	pg.S3Params = s3Obj(t, unknownSrc)
	check("unknown source is skipped", s3w, pg, false)

	pgw := awsWorkloads["kRDSPostgresSnapshotManager"]
	rm := newRDSModel()
	rm.SourceID = types.Int64Value(1)
	rm.ObjectIDs = idSet(t, 1)
	rm.IncludeTagIDs = tagList(t, [][]int64{{1}})
	pg2 := emptyPG("kRDSPostgresSnapshotManager")
	pg2.RDSParams = rdsObj(t, rm)
	check("tags on postgres", pgw, pg2, true)
	rm.IncludeTagIDs = types.ListNull(tagGroupsType)
	pg2.RDSParams = rdsObj(t, rm)
	check("postgres without tags", pgw, pg2, false)
}

func TestPlanWorkloadHasObjects(t *testing.T) {
	check := func(name string, env string, pg pgModel, wantErr bool) {
		t.Helper()
		var resp resource.ModifyPlanResponse
		planWorkloadHasObjects(tctx, pg, awsWorkloads[env], &resp)
		if resp.Diagnostics.HasError() != wantErr {
			t.Errorf("%s: diagnostics = %v, want error = %v", name, resp.Diagnostics, wantErr)
		}
	}
	s := newS3Model()
	s.SourceID = types.Int64Value(1)
	pg := emptyPG("kAwsS3")
	pg.S3Params = s3Obj(t, s)
	check("s3 with nothing", "kAwsS3", pg, true)
	s.InitialObjectIDs = idSet(t, 1)
	pg.S3Params = s3Obj(t, s)
	check("s3 with a seed", "kAwsS3", pg, false)

	r := newRedshiftModel()
	r.SourceID = types.Int64Value(1)
	pr := emptyPG("kAWSRedshift")
	pr.RedshiftParams = redshiftObj(t, r)
	check("redshift with nothing", "kAWSRedshift", pr, true)
	r.IncludeTagIDs = tagList(t, [][]int64{{1}})
	pr.RedshiftParams = redshiftObj(t, r)
	check("redshift with tags", "kAWSRedshift", pr, false)
	r.IncludeTagIDs = types.ListUnknown(tagGroupsType)
	pr.RedshiftParams = redshiftObj(t, r)
	check("redshift with unknown tags", "kAWSRedshift", pr, false)
}

func TestWorkloadMembers(t *testing.T) {
	for env, w := range awsWorkloads {
		g := parse(t, `{"environment":"`+env+`","awsParams":{"protectionType":"`+env+`","`+w.Key+`":{"objects":[{"id":1},{"id":2}]}}}`)
		if changed, err := addObject(g, 3); err != nil || !changed {
			t.Fatalf("%s add: %v %v", env, changed, err)
		}
		if got := objectIDs(t, g); len(got) != 3 {
			t.Fatalf("%s ids = %v", env, got)
		}
		if changed, err := removeObject(g, 1); err != nil || !changed {
			t.Fatalf("%s remove: %v %v", env, changed, err)
		}
		if got := objectIDs(t, g); len(got) != 2 || got[0] != 2 {
			t.Fatalf("%s ids = %v", env, got)
		}
	}
	if _, err := pgObjectParams(parse(t, `{"environment":"kAWSDocumentDB"}`)); err == nil {
		t.Error("an unmodeled environment must be rejected")
	}
}

func TestLeavesGroupEmptyWorkloads(t *testing.T) {
	for name, tc := range map[string]struct {
		js   string
		want bool
	}{
		"s3 empty":                   {`{"environment":"kAwsS3","awsParams":{"s3ProtectionTypeParams":{"objects":[]}}}`, true},
		"s3 one left":                {`{"environment":"kAwsS3","awsParams":{"s3ProtectionTypeParams":{"objects":[{"id":1}]}}}`, false},
		"redshift tags only":         {`{"environment":"kAWSRedshift","awsParams":{"redshiftProtectionTypeParams":{"objects":[],"redshiftTagIds":[[1]]}}}`, false},
		"redshift nothing":           {`{"environment":"kAWSRedshift","awsParams":{"redshiftProtectionTypeParams":{"objects":[],"redshiftTagIds":null}}}`, true},
		"rds tags only":              {`{"environment":"kRDSSnapshotManager","awsParams":{"rdsProtectionTypeParams":{"objects":[],"rdsTagIds":[[1]]}}}`, false},
		"mysql tags only":            {`{"environment":"kAWSMySQL","awsParams":{"mysqlProtectionTypeParams":{"objects":[],"rdsTagIds":[[1]]}}}`, false},
		"postgres has no tags":       {`{"environment":"kRDSPostgresSnapshotManager","awsParams":{"rdsPostgresProtectionTypeParams":{"objects":[],"rdsTagIds":[[1]]}}}`, true},
		"vmTagIds mean nothing here": {`{"environment":"kAwsS3","awsParams":{"s3ProtectionTypeParams":{"objects":[],"vmTagIds":[[1]]}}}`, true},
	} {
		if got := leavesGroupEmpty(parse(t, tc.js)); got != tc.want {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}

// The registry, the schema and the attribute-type maps must agree.
func TestWorkloadRegistryMatchesSchema(t *testing.T) {
	var sr resource.SchemaResponse
	NewProtectionGroupResource().Schema(tctx, resource.SchemaRequest{}, &sr)
	keys := map[string]string{}
	for env, w := range awsWorkloads {
		if w.Env != env {
			t.Errorf("%s: registered under %q", w.Env, env)
		}
		if !inList(env, pgEnvironments...) {
			t.Errorf("%s is not in pgEnvironments", env)
		}
		if prev, dup := keys[w.Key]; dup {
			t.Errorf("params key %s used by %s and %s", w.Key, prev, env)
		}
		keys[w.Key] = env
		if (w.IncludeTag == "") != (w.ExcludeTag == "") {
			t.Errorf("%s: include and exclude tag keys must both be set or both empty", env)
		}
		a, ok := sr.Schema.Attributes[w.Block].(rschema.SingleNestedAttribute)
		if !ok {
			t.Errorf("%s: schema has no nested attribute %s", env, w.Block)
			continue
		}
		for name := range a.Attributes {
			if _, ok := workloadAttrTypes(w.Block)[name]; !ok {
				t.Errorf("%s.%s is in the schema but not in the attribute types", w.Block, name)
			}
		}
		for name := range workloadAttrTypes(w.Block) {
			if _, ok := a.Attributes[name]; !ok {
				t.Errorf("%s.%s is in the attribute types but not in the schema", w.Block, name)
			}
		}
	}
}

// A state built from readWorkloadBlock must be accepted by the real schema (catches attr type mismatches).
func TestWorkloadStateSetsAgainstSchema(t *testing.T) {
	var sr resource.SchemaResponse
	NewProtectionGroupResource().Schema(tctx, resource.SchemaRequest{}, &sr)
	ot := sr.Schema.Type().TerraformType(tctx).(tftypes.Object)

	for env, w := range awsWorkloads {
		g := parse(t, `{"environment":"`+env+`","awsParams":{"protectionType":"`+env+`","`+w.Key+`":{"sourceId":7,"objects":[{"id":1}]}}}`)
		o, err := readWorkloadBlock(tctx, g, w, types.ObjectNull(workloadAttrTypes(w.Block)), true)
		if err != nil {
			t.Fatal(err)
		}
		pg := emptyPG(env)
		switch w.Block {
		case "s3_params":
			pg.S3Params = o
		case "redshift_params":
			pg.RedshiftParams = o
		default:
			pg.RDSParams = o
		}
		st := tfsdk.State{Schema: sr.Schema, Raw: tftypes.NewValue(ot, nil)}
		if d := st.Set(tctx, &pg); d.HasError() {
			t.Errorf("%s: %v", env, d)
		}
	}
}

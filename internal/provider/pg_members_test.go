package provider

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

// parse decodes JSON the way the client does (numbers as json.Number).
func parse(t *testing.T, s string) map[string]any {
	t.Helper()
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	var m map[string]any
	if err := d.Decode(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

const azureGroup = `{"environment":"kAzure","azureParams":{"protectionType":"kNative","nativeProtectionTypeParams":{
  "objects":[{"id":10,"diskExclusionParams":{"x":1}},{"id":11}],"indexingPolicy":{"enableIndexing":true}}}}`

const awsAgentGroup = `{"environment":"kAWS","awsParams":{"protectionType":"kAgent","agentProtectionTypeParams":{"objects":[{"id":5}],"sourceId":1}}}`

func objectIDs(t *testing.T, g map[string]any) []int64 {
	t.Helper()
	p, err := pgObjectParams(g)
	if err != nil {
		t.Fatal(err)
	}
	return idsOf(asSlice(p["objects"]))
}

func TestAddObject(t *testing.T) {
	g := parse(t, azureGroup)
	if changed, err := addObject(g, 12); err != nil || !changed {
		t.Fatalf("add new: changed=%v err=%v", changed, err)
	}
	if ids := objectIDs(t, g); len(ids) != 3 || ids[2] != 12 {
		t.Fatalf("ids = %v", ids)
	}
	if changed, _ := addObject(g, 11); changed {
		t.Fatal("adding an existing object must be a no-op")
	}
	if ids := objectIDs(t, g); len(ids) != 3 {
		t.Fatalf("ids = %v", ids)
	}
	// unmanaged settings next to the objects survive
	if dig(g, "azureParams", "nativeProtectionTypeParams", "indexingPolicy", "enableIndexing") != true {
		t.Fatal("indexingPolicy was lost")
	}
}

func TestRemoveObjectKeepsOthersSettings(t *testing.T) {
	g := parse(t, azureGroup)
	if changed, err := removeObject(g, 11); err != nil || !changed {
		t.Fatalf("remove: changed=%v err=%v", changed, err)
	}
	p, _ := pgObjectParams(g)
	objs := asSlice(p["objects"])
	if len(objs) != 1 || dig(objs[0], "diskExclusionParams") == nil {
		t.Fatalf("objects = %v", objs)
	}
	if changed, _ := removeObject(g, 99); changed {
		t.Fatal("removing an absent object must be a no-op")
	}
}

func TestRemoveLastObjectGivesEmptyList(t *testing.T) {
	g := parse(t, awsAgentGroup)
	if _, err := removeObject(g, 5); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(g)
	if !strings.Contains(string(b), `"objects":[]`) { // [] not null
		t.Fatalf("body = %s", b)
	}
}

func TestPgObjectParamsErrors(t *testing.T) {
	for name, js := range map[string]string{
		"vmware":         `{"environment":"kVMware"}`,
		"azure sql":      `{"environment":"kAzure","azureParams":{"protectionType":"kAzureSQL"}}`,
		"azure agent":    `{"environment":"kAzure","azureParams":{"protectionType":"kAgent","agentProtectionTypeParams":{"objects":[]}}}`,
		"aws odd type":   `{"environment":"kAWS","awsParams":{"protectionType":"kRDSPostgres"}}`,
		"no params":      `{"environment":"kAzure"}`,
		"aws no section": `{"environment":"kAWS","awsParams":{"protectionType":"kNative"}}`,
	} {
		if _, err := pgObjectParams(parse(t, js)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	// AWS with no protectionType is kNative
	g := parse(t, `{"environment":"kAWS","awsParams":{"nativeProtectionTypeParams":{"objects":[]}}}`)
	if _, err := addObject(g, 1); err != nil {
		t.Fatal(err)
	}
}

// vm_object_ids omitted: the group's own object list (with per-object settings) must come through untouched.
func TestUnmanagedVMListIsPreserved(t *testing.T) {
	g := parse(t, azureGroup)
	applyAzureParams(g, "kNative", true, nil, nil)
	if ids := objectIDs(t, g); len(ids) != 2 {
		t.Fatalf("azure ids = %v", ids)
	}
	fresh := map[string]any{}
	applyAzureParams(fresh, "kNative", true, nil, nil)
	if ids := objectIDs(t, map[string]any{"environment": "kAzure", "azureParams": fresh["azureParams"]}); ids == nil || len(ids) != 0 {
		t.Fatalf("a new unmanaged group should start with an empty list, got %v", ids)
	}

	a := parse(t, awsAgentGroup)
	in := awsInputs{SourceID: 1, ProtectionType: "kAgent"} // VMIDs nil
	if err := applyAWSParams(a, true, in, ""); err != nil {
		t.Fatal(err)
	}
	if ids := objectIDs(t, a); len(ids) != 1 || ids[0] != 5 {
		t.Fatalf("aws ids = %v", ids)
	}
	// an explicit list is still authoritative
	set := []int64{7}
	in.VMIDs = &set
	if err := applyAWSParams(a, true, in, ""); err != nil {
		t.Fatal(err)
	}
	if ids := objectIDs(t, a); len(ids) != 1 || ids[0] != 7 {
		t.Fatalf("aws ids = %v", ids)
	}
}

func TestValidateAWSInputsVMList(t *testing.T) {
	empty := []int64{}
	if err := validateAWSInputs(awsInputs{ProtectionType: "kNative"}); err != nil {
		t.Errorf("omitted list must be allowed: %v", err)
	}
	if err := validateAWSInputs(awsInputs{ProtectionType: "kNative", VMIDs: &empty}); err == nil {
		t.Error("an explicit empty list with no tags must be rejected")
	}
	if err := validateAWSInputs(awsInputs{ProtectionType: "kAgent", VMIDs: &empty}); err == nil {
		t.Error("an explicit empty kAgent list must be rejected")
	}
}

// Parallel members of one group must serialize on the lock (a plain counter would race / lose updates otherwise).
func TestLockGroupSerializes(t *testing.T) {
	var wg sync.WaitGroup
	n := 0
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer lockGroup("g1")()
			n++
		}()
	}
	wg.Wait()
	if n != 50 {
		t.Fatalf("n = %d", n)
	}
}

func TestLeavesGroupEmpty(t *testing.T) {
	for name, tc := range map[string]struct {
		js   string
		want bool
	}{
		"azure empty":        {`{"environment":"kAzure","azureParams":{"nativeProtectionTypeParams":{"objects":[]}}}`, true},
		"azure one left":     {`{"environment":"kAzure","azureParams":{"nativeProtectionTypeParams":{"objects":[{"id":1}]}}}`, false},
		"aws tags only":      {`{"environment":"kAWS","awsParams":{"protectionType":"kNative","nativeProtectionTypeParams":{"objects":[],"vmTagIds":[[1]]}}}`, false},
		"aws no tags":        {`{"environment":"kAWS","awsParams":{"protectionType":"kNative","nativeProtectionTypeParams":{"objects":[],"vmTagIds":null}}}`, true},
		"agent ignores tags": {`{"environment":"kAWS","awsParams":{"protectionType":"kAgent","agentProtectionTypeParams":{"objects":[],"vmTagIds":[[1]]}}}`, true},
	} {
		if got := leavesGroupEmpty(parse(t, tc.js)); got != tc.want {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}

func TestPgSeedIDs(t *testing.T) {
	ctx := context.Background()
	null := types.SetNull(types.Int64Type)
	vm, _ := types.SetValueFrom(ctx, types.Int64Type, []int64{1, 2})
	seed, _ := types.SetValueFrom(ctx, types.Int64Type, []int64{9})

	if ids, _ := pgSeedIDs(ctx, vm, null, false); ids == nil || len(*ids) != 2 {
		t.Errorf("vm_object_ids should be authoritative, got %v", ids)
	}
	if ids, _ := pgSeedIDs(ctx, null, seed, true); ids == nil || len(*ids) != 1 || (*ids)[0] != 9 {
		t.Errorf("seed should be used on create, got %v", ids)
	}
	if ids, _ := pgSeedIDs(ctx, null, seed, false); ids != nil {
		t.Errorf("seed must be ignored on update, got %v", *ids)
	}
	if ids, _ := pgSeedIDs(ctx, null, null, true); ids != nil {
		t.Errorf("nothing set -> nil, got %v", *ids)
	}
}

func TestAzureSnapshotManager(t *testing.T) {
	// a new group: its own params key, protectionType set, no indexingPolicy, nothing under nativeProtectionTypeParams
	body := map[string]any{}
	ids := []int64{3}
	applyAzureParams(body, "kSnapshotManager", true, &ids, nil)
	az := body["azureParams"].(map[string]any)
	if az["protectionType"] != "kSnapshotManager" {
		t.Fatalf("protectionType = %v", az["protectionType"])
	}
	if _, ok := az["nativeProtectionTypeParams"]; ok {
		t.Fatal("kSnapshotManager must not create nativeProtectionTypeParams")
	}
	sm := az["snapshotManagerProtectionTypeParams"].(map[string]any)
	if _, ok := sm["indexingPolicy"]; ok {
		t.Fatal("kSnapshotManager has no indexingPolicy")
	}
	if got := idsOf(asSlice(sm["objects"])); len(got) != 1 || got[0] != 3 {
		t.Fatalf("objects = %v", got)
	}

	// an existing group keeps its type and per-object settings on update
	g := parse(t, `{"environment":"kAzure","azureParams":{"protectionType":"kSnapshotManager","snapshotManagerProtectionTypeParams":{
	  "objects":[{"id":3,"diskExclusionParams":{"x":1}}],"cloudPrePostScript":{"y":2}}}}`)
	two := []int64{3, 4}
	applyAzureParams(g, "kSnapshotManager", false, &two, nil)
	sm = dig(g, "azureParams", "snapshotManagerProtectionTypeParams").(map[string]any)
	if len(asSlice(sm["objects"])) != 2 || sm["cloudPrePostScript"] == nil || dig(asSlice(sm["objects"])[0], "diskExclusionParams") == nil {
		t.Fatalf("unmanaged settings lost: %v", sm)
	}

	// members work on it too
	if changed, err := addObject(g, 9); err != nil || !changed {
		t.Fatalf("add: %v %v", changed, err)
	}
	if got := objectIDs(t, g); len(got) != 3 {
		t.Fatalf("ids = %v", got)
	}
}

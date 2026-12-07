package provider

import (
	"context"
	"fmt"
	"sort"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

// AWS workloads other than EC2 instances: S3 buckets, Redshift clusters and RDS databases.
//
// Unlike EC2 (environment kAWS, with a protection type under awsParams), the 7.5 createprotectiongroup reference gives each of these
// its own top-level `environment` value that is also its awsParams.protectionType (the enums list the same names). Each has its own
// `<x>ProtectionTypeParams` object under awsParams. The reference does NOT say which params key goes with which protection type; the
// table below is inferred from the names and is unverified against a cluster:
//
//	kAwsS3                       s3ProtectionTypeParams
//	kAWSRedshift                 redshiftProtectionTypeParams
//	kRDSSnapshotManager          rdsProtectionTypeParams
//	kRDSPostgresSnapshotManager  rdsPostgresProtectionTypeParams
//	kAWSMySQL                    mysqlProtectionTypeParams
//
// Left out because the key is ambiguous (see the README): kAwsRDSPostgres / kAwsRDSPostgresBackup / kAWSRDSPostgresDB
// (rdsPostgresDbProtectionTypeParams?), kRDSMySQLSnapshotManager, the Aurora, Oracle, MSSQL and MariaDB types, Redshift Serverless.
//
// All of these select their objects the same way as EC2: an `objects` list of {id}, `excludeObjectIds`, and (for some) tag groups.

type awsWorkload struct {
	Env        string // top-level environment and awsParams.protectionType
	Block      string // the aws workload attribute of cohesity_protection_group
	Key        string // key under awsParams holding the settings
	IncludeTag string // key of the include tag groups; "" when the type has no tag selection
	ExcludeTag string
}

var awsWorkloads = map[string]awsWorkload{
	"kAwsS3":                      {"kAwsS3", "s3_params", "s3ProtectionTypeParams", "", ""},
	"kAWSRedshift":                {"kAWSRedshift", "redshift_params", "redshiftProtectionTypeParams", "redshiftTagIds", "excludeRedshiftTagIds"},
	"kRDSSnapshotManager":         {"kRDSSnapshotManager", "rds_params", "rdsProtectionTypeParams", "rdsTagIds", "excludeRdsTagIds"},
	"kRDSPostgresSnapshotManager": {"kRDSPostgresSnapshotManager", "rds_params", "rdsPostgresProtectionTypeParams", "", ""},
	"kAWSMySQL":                   {"kAWSMySQL", "rds_params", "mysqlProtectionTypeParams", "rdsTagIds", "excludeRdsTagIds"},
}

// awsWorkloadEnvs is the sorted list of the workload environments.
var awsWorkloadEnvs = func() []string {
	out := make([]string, 0, len(awsWorkloads))
	for e := range awsWorkloads {
		out = append(out, e)
	}
	sort.Strings(out)
	return out
}()

// workloadBlocks is every workload attribute name -> the environments it serves.
var workloadBlocks = func() map[string][]string {
	out := map[string][]string{}
	for _, e := range awsWorkloadEnvs {
		b := awsWorkloads[e].Block
		out[b] = append(out[b], e)
	}
	return out
}()

// ------------------------------------------------------------------ models

// objBase is what every workload block has in common.
type objBase struct {
	SourceID         types.Int64
	ObjectIDs        types.Set
	InitialObjectIDs types.Set
	ExcludeObjectIDs types.Set
	Include          types.List // null when the type has no tags
	Exclude          types.List
}

func nullIDs() types.Set { return types.SetNull(types.Int64Type) }

type s3ParamsModel struct {
	SourceID                         types.Int64  `tfsdk:"source_id"`
	ObjectIDs                        types.Set    `tfsdk:"object_ids"`
	InitialObjectIDs                 types.Set    `tfsdk:"initial_object_ids"`
	ExcludeObjectIDs                 types.Set    `tfsdk:"exclude_object_ids"`
	BackupObjectLevelACLs            types.Bool   `tfsdk:"backup_object_level_acls"`
	BaselineIncrementalFrequency     types.String `tfsdk:"baseline_incremental_frequency"`
	InventoryReportDestination       types.String `tfsdk:"inventory_report_destination"`
	InventoryReportDestinationPrefix types.String `tfsdk:"inventory_report_destination_prefix"`
	InventoryReportFrequency         types.String `tfsdk:"inventory_report_frequency"`
	SkipOnError                      types.Bool   `tfsdk:"skip_on_error"`
	StorageClass                     types.Set    `tfsdk:"storage_class"`
}

type redshiftParamsModel struct {
	SourceID               types.Int64  `tfsdk:"source_id"`
	ObjectIDs              types.Set    `tfsdk:"object_ids"`
	InitialObjectIDs       types.Set    `tfsdk:"initial_object_ids"`
	ExcludeObjectIDs       types.Set    `tfsdk:"exclude_object_ids"`
	IncludeTagIDs          types.List   `tfsdk:"include_tag_ids"`
	ExcludeTagIDs          types.List   `tfsdk:"exclude_tag_ids"`
	BucketAutoCreate       types.Bool   `tfsdk:"bucket_auto_create"`
	CloudStorageBucketName types.String `tfsdk:"cloud_storage_bucket_name"`
}

type rdsParamsModel struct {
	SourceID         types.Int64 `tfsdk:"source_id"`
	ObjectIDs        types.Set   `tfsdk:"object_ids"`
	InitialObjectIDs types.Set   `tfsdk:"initial_object_ids"`
	ExcludeObjectIDs types.Set   `tfsdk:"exclude_object_ids"`
	IncludeTagIDs    types.List  `tfsdk:"include_tag_ids"`
	ExcludeTagIDs    types.List  `tfsdk:"exclude_tag_ids"`
}

var idSetType = types.SetType{ElemType: types.Int64Type}

var baseAttrTypes = map[string]attr.Type{
	"source_id":          types.Int64Type,
	"object_ids":         idSetType,
	"initial_object_ids": idSetType,
	"exclude_object_ids": idSetType,
}

func withAttrTypes(extra map[string]attr.Type) map[string]attr.Type {
	out := map[string]attr.Type{}
	for k, v := range baseAttrTypes {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

var tagListsType = types.ListType{ElemType: tagGroupsType}

var s3ParamsAttrTypes = withAttrTypes(map[string]attr.Type{
	"backup_object_level_acls":            types.BoolType,
	"baseline_incremental_frequency":      types.StringType,
	"inventory_report_destination":        types.StringType,
	"inventory_report_destination_prefix": types.StringType,
	"inventory_report_frequency":          types.StringType,
	"skip_on_error":                       types.BoolType,
	"storage_class":                       types.SetType{ElemType: types.StringType},
})

var redshiftParamsAttrTypes = withAttrTypes(map[string]attr.Type{
	"include_tag_ids":           tagListsType,
	"exclude_tag_ids":           tagListsType,
	"bucket_auto_create":        types.BoolType,
	"cloud_storage_bucket_name": types.StringType,
})

var rdsParamsAttrTypes = withAttrTypes(map[string]attr.Type{
	"include_tag_ids": tagListsType,
	"exclude_tag_ids": tagListsType,
})

// workloadAttrTypes returns the object type of a workload block by attribute name.
func workloadAttrTypes(block string) map[string]attr.Type {
	switch block {
	case "s3_params":
		return s3ParamsAttrTypes
	case "redshift_params":
		return redshiftParamsAttrTypes
	default:
		return rdsParamsAttrTypes
	}
}

func newS3Model() s3ParamsModel {
	return s3ParamsModel{ObjectIDs: nullIDs(), InitialObjectIDs: nullIDs(), ExcludeObjectIDs: nullIDs(), StorageClass: types.SetNull(types.StringType)}
}

func newRedshiftModel() redshiftParamsModel {
	return redshiftParamsModel{ObjectIDs: nullIDs(), InitialObjectIDs: nullIDs(), ExcludeObjectIDs: nullIDs(),
		IncludeTagIDs: types.ListNull(tagGroupsType), ExcludeTagIDs: types.ListNull(tagGroupsType)}
}

func newRDSModel() rdsParamsModel {
	return rdsParamsModel{ObjectIDs: nullIDs(), InitialObjectIDs: nullIDs(), ExcludeObjectIDs: nullIDs(),
		IncludeTagIDs: types.ListNull(tagGroupsType), ExcludeTagIDs: types.ListNull(tagGroupsType)}
}

func (s s3ParamsModel) base() objBase {
	return objBase{SourceID: s.SourceID, ObjectIDs: s.ObjectIDs, InitialObjectIDs: s.InitialObjectIDs, ExcludeObjectIDs: s.ExcludeObjectIDs,
		Include: types.ListNull(tagGroupsType), Exclude: types.ListNull(tagGroupsType)}
}
func (s *s3ParamsModel) setBase(b objBase) {
	s.SourceID, s.ObjectIDs, s.InitialObjectIDs, s.ExcludeObjectIDs = b.SourceID, b.ObjectIDs, b.InitialObjectIDs, b.ExcludeObjectIDs
}

func (s redshiftParamsModel) base() objBase {
	return objBase{SourceID: s.SourceID, ObjectIDs: s.ObjectIDs, InitialObjectIDs: s.InitialObjectIDs, ExcludeObjectIDs: s.ExcludeObjectIDs, Include: s.IncludeTagIDs, Exclude: s.ExcludeTagIDs}
}
func (s *redshiftParamsModel) setBase(b objBase) {
	s.SourceID, s.ObjectIDs, s.InitialObjectIDs, s.ExcludeObjectIDs = b.SourceID, b.ObjectIDs, b.InitialObjectIDs, b.ExcludeObjectIDs
	s.IncludeTagIDs, s.ExcludeTagIDs = b.Include, b.Exclude
}

func (s rdsParamsModel) base() objBase {
	return objBase{SourceID: s.SourceID, ObjectIDs: s.ObjectIDs, InitialObjectIDs: s.InitialObjectIDs, ExcludeObjectIDs: s.ExcludeObjectIDs, Include: s.IncludeTagIDs, Exclude: s.ExcludeTagIDs}
}
func (s *rdsParamsModel) setBase(b objBase) {
	s.SourceID, s.ObjectIDs, s.InitialObjectIDs, s.ExcludeObjectIDs = b.SourceID, b.ObjectIDs, b.InitialObjectIDs, b.ExcludeObjectIDs
	s.IncludeTagIDs, s.ExcludeTagIDs = b.Include, b.Exclude
}

// anyUnknown: some value is not known yet (plan time), so validation has to wait for apply.
func (b objBase) anyUnknown() bool {
	return b.SourceID.IsUnknown() || b.ObjectIDs.IsUnknown() || b.InitialObjectIDs.IsUnknown() || b.ExcludeObjectIDs.IsUnknown() ||
		b.Include.IsUnknown() || b.Exclude.IsUnknown()
}

// ------------------------------------------------------------------ plain-Go view

// objInputs is the plain-Go view of a workload block. nil pointers and empty lists mean "leave the cluster's value alone".
type objInputs struct {
	SourceID   int64
	IDs        *[]int64 // nil -> the object list is not managed (cohesity_protection_group_member owns it)
	ExcludeIDs *[]int64
	Include    [][]int64
	Exclude    [][]int64
	Fields     map[string]any // workload-specific settings that were set, by their API key
}

func idsFromSet(ctx context.Context, s types.Set, name string) (*[]int64, error) {
	if s.IsNull() || s.IsUnknown() {
		return nil, nil
	}
	ids := []int64{}
	if d := s.ElementsAs(ctx, &ids, false); d.HasError() {
		return nil, fmt.Errorf("reading %s: %v", name, d)
	}
	return &ids, nil
}

// inputs converts the shared attributes. isNew selects initial_object_ids as the list to send (see pgSeedIDs).
func (b objBase) inputs(ctx context.Context, w awsWorkload, isNew bool) (objInputs, error) {
	in := objInputs{SourceID: b.SourceID.ValueInt64()}
	var err error
	if in.IDs, err = pgSeedIDs(ctx, b.ObjectIDs, b.InitialObjectIDs, isNew); err != nil {
		return in, fmt.Errorf("reading object_ids: %w", err)
	}
	if in.ExcludeIDs, err = idsFromSet(ctx, b.ExcludeObjectIDs, "exclude_object_ids"); err != nil {
		return in, err
	}
	if w.IncludeTag == "" && ((!b.Include.IsNull() && !b.Include.IsUnknown()) || (!b.Exclude.IsNull() && !b.Exclude.IsUnknown())) {
		return in, fmt.Errorf("include_tag_ids / exclude_tag_ids are not available for %s; list the objects in object_ids", w.Env)
	}
	if w.IncludeTag != "" {
		if in.Include, err = tagGroupsFrom(ctx, b.Include); err != nil {
			return in, fmt.Errorf("reading include_tag_ids: %w", err)
		}
		if in.Exclude, err = tagGroupsFrom(ctx, b.Exclude); err != nil {
			return in, fmt.Errorf("reading exclude_tag_ids: %w", err)
		}
	}
	return in, nil
}

// validateObjInputs checks the shared settings for the workload.
func validateObjInputs(w awsWorkload, in objInputs) error {
	if w.IncludeTag == "" && (len(in.Include) > 0 || len(in.Exclude) > 0) {
		return fmt.Errorf("%s has no tag selection: list the objects in object_ids", w.Env)
	}
	// object_ids omitted means cohesity_protection_group_member resources own the objects; an explicit list is checked.
	if in.IDs != nil && len(*in.IDs) == 0 && len(in.Include) == 0 {
		if w.IncludeTag == "" {
			return fmt.Errorf("nothing to protect: object_ids is empty")
		}
		return fmt.Errorf("nothing to protect: set object_ids and/or include_tag_ids")
	}
	for _, g := range append(append([][]int64{}, in.Include...), in.Exclude...) {
		if len(g) == 0 {
			return fmt.Errorf("include_tag_ids / exclude_tag_ids must not contain an empty group")
		}
	}
	return nil
}

// applyObjWorkload overlays the managed fields onto body (a fresh map, or the group as last returned by the cluster, so
// per-object settings and fields Terraform doesn't manage survive). sourceName is only sent for a new group.
func applyObjWorkload(body map[string]any, w awsWorkload, in objInputs, sourceName string) error {
	if err := validateObjInputs(w, in); err != nil {
		return err
	}
	aws := ensureMap(body, "awsParams", map[string]any{})
	aws["protectionType"] = w.Env
	p := ensureMap(aws, w.Key, map[string]any{})
	if in.IDs != nil {
		p["objects"] = mergeObjects(asSlice(p["objects"]), *in.IDs)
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
	if w.IncludeTag != "" {
		setTags := func(k string, groups [][]int64) {
			if len(groups) > 0 {
				p[k] = groups
			} else if _, present := p[k]; present {
				p[k] = nil
			}
		}
		setTags(w.IncludeTag, in.Include)
		setTags(w.ExcludeTag, in.Exclude)
	}
	for k, v := range in.Fields {
		p[k] = v
	}
	return nil
}

// objBaseFromAPI reads the shared settings from the group's params object, following the "null = not managed" convention of
// vm_object_ids: a null object_ids stays null (no drift when members own the list) except when importing.
func objBaseFromAPI(ctx context.Context, p any, w awsWorkload, prior objBase, importing bool) (objBase, error) {
	out := prior
	if sid, ok := asInt64(dig(p, "sourceId")); ok {
		out.SourceID = types.Int64Value(sid)
	}
	ids := idsOf(asSlice(dig(p, "objects")))
	if prior.ObjectIDs.IsNull() && (len(ids) == 0 || !importing) {
		out.ObjectIDs = nullIDs()
	} else {
		s, d := types.SetValueFrom(ctx, types.Int64Type, ids)
		if d.HasError() {
			return out, fmt.Errorf("%v", d)
		}
		out.ObjectIDs = s
	}
	var err error
	if out.ExcludeObjectIDs, err = optIDs(ctx, prior.ExcludeObjectIDs, idsOfInts(asSlice(dig(p, "excludeObjectIds")))); err != nil {
		return out, fmt.Errorf("reading excludeObjectIds: %w", err)
	}
	if w.IncludeTag != "" {
		if out.Include, err = tagGroupsToList(ctx, parseTagGroups(dig(p, w.IncludeTag)), prior.Include); err != nil {
			return out, fmt.Errorf("reading %s: %w", w.IncludeTag, err)
		}
		if out.Exclude, err = tagGroupsToList(ctx, parseTagGroups(dig(p, w.ExcludeTag)), prior.Exclude); err != nil {
			return out, fmt.Errorf("reading %s: %w", w.ExcludeTag, err)
		}
	}
	return out, nil
}

func putBool(f map[string]any, key string, v types.Bool) {
	if !v.IsNull() && !v.IsUnknown() {
		f[key] = v.ValueBool()
	}
}

func putString(f map[string]any, key string, v types.String) {
	if !v.IsNull() && !v.IsUnknown() {
		f[key] = v.ValueString()
	}
}

// keepStringSet is keepString for a set of strings: follows the cluster only when the attribute is already set.
func keepStringSet(ctx context.Context, prior types.Set, api any) (types.Set, error) {
	if prior.IsNull() {
		return prior, nil
	}
	vals := []string{}
	for _, v := range asSlice(api) {
		if s := asString(v); s != "" {
			vals = append(vals, s)
		}
	}
	s, d := types.SetValueFrom(ctx, types.StringType, vals)
	if d.HasError() {
		return s, fmt.Errorf("%v", d)
	}
	return s, nil
}

var (
	s3Frequencies    = []string{"Daily", "Weekly", "Monthly"}
	s3InventoryFreqs = []string{"Weekly", "Monthly"}
	s3StorageClasses = []string{"AmazonS3Standard", "AmazonS3IntelligentTiering", "AmazonS3StandardIA", "AmazonS3OneZoneIA"}
)

func (s s3ParamsModel) fields(ctx context.Context) (map[string]any, error) {
	f := map[string]any{}
	putBool(f, "backupObjectLevelACLs", s.BackupObjectLevelACLs)
	putString(f, "baselineIncrementalFrequency", s.BaselineIncrementalFrequency)
	putString(f, "inventoryReportDestination", s.InventoryReportDestination)
	putString(f, "inventoryReportDestinationPrefix", s.InventoryReportDestinationPrefix)
	putString(f, "inventoryReportFrequency", s.InventoryReportFrequency)
	putBool(f, "skipOnError", s.SkipOnError)
	if !s.StorageClass.IsNull() && !s.StorageClass.IsUnknown() {
		var sc []string
		if d := s.StorageClass.ElementsAs(ctx, &sc, false); d.HasError() {
			return nil, fmt.Errorf("reading storage_class: %v", d)
		}
		sort.Strings(sc)
		f["storageClass"] = sc
	}
	return f, nil
}

// validate checks the enums on the 7.5 page (AwsS3ProtectionGroupParams).
func (s s3ParamsModel) validate(ctx context.Context) error {
	if known(s.BaselineIncrementalFrequency) && !inList(s.BaselineIncrementalFrequency.ValueString(), s3Frequencies...) {
		return fmt.Errorf("baseline_incremental_frequency must be one of %v, got %q", s3Frequencies, s.BaselineIncrementalFrequency.ValueString())
	}
	if known(s.InventoryReportFrequency) && !inList(s.InventoryReportFrequency.ValueString(), s3InventoryFreqs...) {
		return fmt.Errorf("inventory_report_frequency must be one of %v, got %q", s3InventoryFreqs, s.InventoryReportFrequency.ValueString())
	}
	if !s.StorageClass.IsNull() && !s.StorageClass.IsUnknown() {
		var sc []string
		if d := s.StorageClass.ElementsAs(ctx, &sc, false); !d.HasError() {
			for _, c := range sc {
				if !inList(c, s3StorageClasses...) {
					return fmt.Errorf("storage_class %q is not valid; use any of %v", c, s3StorageClasses)
				}
			}
		}
	}
	return nil
}

// ------------------------------------------------------------------ build / read a block

// workloadInputs converts the block for w into plain Go values.
func workloadInputs(ctx context.Context, m pgModel, w awsWorkload, isNew bool) (objInputs, error) {
	var b objBase
	var fields map[string]any
	switch w.Block {
	case "s3_params":
		var s s3ParamsModel
		if d := m.S3Params.As(ctx, &s, basetypes.ObjectAsOptions{}); d.HasError() {
			return objInputs{}, fmt.Errorf("reading s3_params: %v", d)
		}
		var err error
		if fields, err = s.fields(ctx); err != nil {
			return objInputs{}, err
		}
		b = s.base()
	case "redshift_params":
		var s redshiftParamsModel
		if d := m.RedshiftParams.As(ctx, &s, basetypes.ObjectAsOptions{}); d.HasError() {
			return objInputs{}, fmt.Errorf("reading redshift_params: %v", d)
		}
		fields = map[string]any{}
		putBool(fields, "bucketAutoCreate", s.BucketAutoCreate)
		putString(fields, "cloudStorageBucketName", s.CloudStorageBucketName)
		b = s.base()
	case "rds_params":
		var s rdsParamsModel
		if d := m.RDSParams.As(ctx, &s, basetypes.ObjectAsOptions{}); d.HasError() {
			return objInputs{}, fmt.Errorf("reading rds_params: %v", d)
		}
		fields = map[string]any{}
		b = s.base()
	default:
		return objInputs{}, fmt.Errorf("unknown workload block %q", w.Block)
	}
	in, err := b.inputs(ctx, w, isNew)
	if err != nil {
		return in, err
	}
	in.Fields = fields
	return in, nil
}

// workloadBlock returns the object holding the block for w.
func (m pgModel) workloadBlock(w awsWorkload) types.Object {
	switch w.Block {
	case "s3_params":
		return m.S3Params
	case "redshift_params":
		return m.RedshiftParams
	default:
		return m.RDSParams
	}
}

// readWorkloadBlock builds the block's state from a GET of the group. prior is the block as in state (null when
// importing); "not managed" attributes stay null so they never show as drift.
func readWorkloadBlock(ctx context.Context, g map[string]any, w awsWorkload, prior types.Object, importing bool) (types.Object, error) {
	p := dig(g, "awsParams", w.Key)
	hasPrior := !prior.IsNull() && !prior.IsUnknown()
	switch w.Block {
	case "s3_params":
		pr := newS3Model()
		if hasPrior {
			if d := prior.As(ctx, &pr, basetypes.ObjectAsOptions{}); d.HasError() {
				return prior, fmt.Errorf("%v", d)
			}
		}
		b, err := objBaseFromAPI(ctx, p, w, pr.base(), importing)
		if err != nil {
			return prior, err
		}
		pr.setBase(b)
		pr.BackupObjectLevelACLs = keepBool(pr.BackupObjectLevelACLs, dig(p, "backupObjectLevelACLs"))
		pr.BaselineIncrementalFrequency = keepString(pr.BaselineIncrementalFrequency, dig(p, "baselineIncrementalFrequency"))
		pr.InventoryReportDestination = keepString(pr.InventoryReportDestination, dig(p, "inventoryReportDestination"))
		pr.InventoryReportDestinationPrefix = keepString(pr.InventoryReportDestinationPrefix, dig(p, "inventoryReportDestinationPrefix"))
		pr.InventoryReportFrequency = keepString(pr.InventoryReportFrequency, dig(p, "inventoryReportFrequency"))
		pr.SkipOnError = keepBool(pr.SkipOnError, dig(p, "skipOnError"))
		if pr.StorageClass, err = keepStringSet(ctx, pr.StorageClass, dig(p, "storageClass")); err != nil {
			return prior, err
		}
		obj, d := types.ObjectValueFrom(ctx, s3ParamsAttrTypes, pr)
		if d.HasError() {
			return prior, fmt.Errorf("%v", d)
		}
		return obj, nil
	case "redshift_params":
		pr := newRedshiftModel()
		if hasPrior {
			if d := prior.As(ctx, &pr, basetypes.ObjectAsOptions{}); d.HasError() {
				return prior, fmt.Errorf("%v", d)
			}
		}
		b, err := objBaseFromAPI(ctx, p, w, pr.base(), importing)
		if err != nil {
			return prior, err
		}
		pr.setBase(b)
		pr.BucketAutoCreate = keepBool(pr.BucketAutoCreate, dig(p, "bucketAutoCreate"))
		pr.CloudStorageBucketName = keepString(pr.CloudStorageBucketName, dig(p, "cloudStorageBucketName"))
		obj, d := types.ObjectValueFrom(ctx, redshiftParamsAttrTypes, pr)
		if d.HasError() {
			return prior, fmt.Errorf("%v", d)
		}
		return obj, nil
	default:
		pr := newRDSModel()
		if hasPrior {
			if d := prior.As(ctx, &pr, basetypes.ObjectAsOptions{}); d.HasError() {
				return prior, fmt.Errorf("%v", d)
			}
		}
		b, err := objBaseFromAPI(ctx, p, w, pr.base(), importing)
		if err != nil {
			return prior, err
		}
		pr.setBase(b)
		obj, d := types.ObjectValueFrom(ctx, rdsParamsAttrTypes, pr)
		if d.HasError() {
			return prior, fmt.Errorf("%v", d)
		}
		return obj, nil
	}
}

// ------------------------------------------------------------------ schema

func workloadBaseAttributes(noun string, tags bool) map[string]schema.Attribute {
	a := map[string]schema.Attribute{
		"source_id": schema.Int64Attribute{
			Required:      true,
			PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			Description:   "ID of the registered AWS protection source (`cohesity_aws_source.x.id` or `data.cohesity_aws_source`). Cannot be changed.",
		},
		"object_ids": schema.SetAttribute{
			Optional: true, ElementType: types.Int64Type,
			Description: "Object IDs of the " + noun + " to protect (`data.cohesity_source_object`, `id`). Authoritative when set: objects added to the group outside Terraform are removed on the next apply. " +
				"Leave it out to not manage the list after creation: use `initial_object_ids` for the objects a new group starts with and `cohesity_protection_group_member` for the rest (do not use members together with this).",
		},
		"initial_object_ids": schema.SetAttribute{
			Optional: true, ElementType: types.Int64Type,
			Description: "The " + noun + " a NEW group starts with, used only when the group is created (a protection group cannot exist with nothing to protect) and ignored afterwards. " +
				"Not authoritative: further objects are added with `cohesity_protection_group_member`. Use this OR `object_ids`, not both.",
		},
		"exclude_object_ids": schema.SetAttribute{
			Optional: true, ElementType: types.Int64Type,
			Description: "Object IDs to exclude from the group (`excludeObjectIds`). Not managed when omitted.",
		},
	}
	if tags {
		a["include_tag_ids"] = schema.ListAttribute{
			Optional: true, ElementType: tagGroupsType,
			Description: "Auto-protect by tag: a list of groups of tag IDs. An object is protected if it matches ALL tags in ANY one group (AND within a group, OR across groups). Not managed when omitted.",
		}
		a["exclude_tag_ids"] = schema.ListAttribute{
			Optional: true, ElementType: tagGroupsType,
			Description: "Same shape as `include_tag_ids`; objects matching any group are excluded. Not managed when omitted.",
		}
	}
	return a
}

func workloadAttribute(desc string, attrs map[string]schema.Attribute) schema.Attribute {
	return schema.SingleNestedAttribute{Optional: true, Description: desc, Attributes: attrs}
}

func s3ParamsAttribute() schema.Attribute {
	a := workloadBaseAttributes("S3 buckets", false)
	a["backup_object_level_acls"] = schema.BoolAttribute{Optional: true, Description: "Also back up the objects' ACLs. Not managed when omitted."}
	a["baseline_incremental_frequency"] = schema.StringAttribute{Optional: true, Description: "How often a new baseline is taken between incrementals: `Daily`, `Weekly` or `Monthly`. Not managed when omitted."}
	a["inventory_report_destination"] = schema.StringAttribute{Optional: true, Description: "Bucket that receives the S3 inventory report. Not managed when omitted."}
	a["inventory_report_destination_prefix"] = schema.StringAttribute{Optional: true, Description: "Prefix within `inventory_report_destination`. Not managed when omitted."}
	a["inventory_report_frequency"] = schema.StringAttribute{Optional: true, Description: "`Weekly` or `Monthly`. Not managed when omitted."}
	a["skip_on_error"] = schema.BoolAttribute{Optional: true, Description: "Skip objects that fail to back up instead of failing the run. Not managed when omitted."}
	a["storage_class"] = schema.SetAttribute{Optional: true, ElementType: types.StringType,
		Description: "Storage classes to back up: any of `AmazonS3Standard`, `AmazonS3IntelligentTiering`, `AmazonS3StandardIA`, `AmazonS3OneZoneIA`. Not managed when omitted."}
	return workloadAttribute("S3 bucket settings. Required when `environment = \"kAwsS3\"`, not allowed otherwise.", a)
}

func redshiftParamsAttribute() schema.Attribute {
	a := workloadBaseAttributes("Redshift clusters", true)
	a["bucket_auto_create"] = schema.BoolAttribute{Optional: true, Description: "Let Cohesity create the S3 bucket it stages backups in. Not managed when omitted."}
	a["cloud_storage_bucket_name"] = schema.StringAttribute{Optional: true, Description: "Name of the S3 bucket to stage backups in (when not auto-created). Not managed when omitted."}
	return workloadAttribute("Redshift settings. Required when `environment = \"kAWSRedshift\"`, not allowed otherwise.", a)
}

func rdsParamsAttribute() schema.Attribute {
	a := workloadBaseAttributes("RDS databases", true)
	return workloadAttribute("RDS settings. Required when `environment` is `kRDSSnapshotManager`, `kRDSPostgresSnapshotManager` or `kAWSMySQL`, not allowed otherwise. "+
		"`include_tag_ids` / `exclude_tag_ids` are not available for `kRDSPostgresSnapshotManager`.", a)
}

// ------------------------------------------------------------------ validation

func nullWorkloadBlocks(st *pgModel) {
	st.S3Params = types.ObjectNull(s3ParamsAttrTypes)
	st.RedshiftParams = types.ObjectNull(redshiftParamsAttrTypes)
	st.RDSParams = types.ObjectNull(rdsParamsAttrTypes)
}

// decodeWorkloadBase reads the shared attributes of a block (and, for S3, the block itself for its enum checks).
func decodeWorkloadBase(ctx context.Context, obj types.Object, w awsWorkload) (objBase, *s3ParamsModel, error) {
	switch w.Block {
	case "s3_params":
		var s s3ParamsModel
		if d := obj.As(ctx, &s, basetypes.ObjectAsOptions{}); d.HasError() {
			return objBase{}, nil, fmt.Errorf("%v", d)
		}
		return s.base(), &s, nil
	case "redshift_params":
		var s redshiftParamsModel
		if d := obj.As(ctx, &s, basetypes.ObjectAsOptions{}); d.HasError() {
			return objBase{}, nil, fmt.Errorf("%v", d)
		}
		return s.base(), nil, nil
	default:
		var s rdsParamsModel
		if d := obj.As(ctx, &s, basetypes.ObjectAsOptions{}); d.HasError() {
			return objBase{}, nil, fmt.Errorf("%v", d)
		}
		return s.base(), nil, nil
	}
}

// validateWorkload is the plan-time check of a workload block (anything still unknown is skipped and checked at apply).
func validateWorkload(ctx context.Context, m pgModel, w awsWorkload, resp *resource.ValidateConfigResponse) {
	obj := m.workloadBlock(w)
	if obj.IsNull() || obj.IsUnknown() {
		return
	}
	b, s3, err := decodeWorkloadBase(ctx, obj, w)
	if err != nil {
		return
	}
	at := path.Root(w.Block)
	if !b.ObjectIDs.IsNull() && !b.InitialObjectIDs.IsNull() {
		resp.Diagnostics.AddAttributeError(at, "Conflicting settings", "Set either object_ids or initial_object_ids, not both.")
		return
	}
	if s3 != nil {
		if err := s3.validate(ctx); err != nil {
			resp.Diagnostics.AddAttributeError(at, "Invalid "+w.Block, err.Error())
			return
		}
	}
	if b.anyUnknown() {
		return
	}
	in, err := b.inputs(ctx, w, false)
	if err == nil {
		err = validateObjInputs(w, in)
	}
	if err != nil {
		resp.Diagnostics.AddAttributeError(at, "Invalid "+w.Block, err.Error())
	}
}

// planWorkloadHasObjects: a group cannot be created with nothing to protect (object_ids, initial_object_ids, or tags where the
// workload has them).
func planWorkloadHasObjects(ctx context.Context, m pgModel, w awsWorkload, resp *resource.ModifyPlanResponse) {
	obj := m.workloadBlock(w)
	if obj.IsNull() || obj.IsUnknown() {
		return
	}
	b, _, err := decodeWorkloadBase(ctx, obj, w)
	if err != nil || b.ObjectIDs.IsUnknown() || b.InitialObjectIDs.IsUnknown() || b.Include.IsUnknown() {
		return
	}
	if len(b.ObjectIDs.Elements())+len(b.InitialObjectIDs.Elements()) == 0 && (w.IncludeTag == "" || len(b.Include.Elements()) == 0) {
		msg := "A protection group cannot be created without at least one object: set object_ids, or initial_object_ids if cohesity_protection_group_member resources add the rest"
		if w.IncludeTag != "" {
			msg += " (include_tag_ids also counts)"
		}
		resp.Diagnostics.AddAttributeError(path.Root(w.Block), "Nothing to protect", msg+".")
	}
}

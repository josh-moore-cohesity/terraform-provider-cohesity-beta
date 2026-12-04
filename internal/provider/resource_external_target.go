package provider

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	dsschema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"terraform-provider-cohesity/internal/client"
)

var (
	_ resource.Resource                   = &externalTarget{}
	_ resource.ResourceWithImportState    = &externalTarget{}
	_ resource.ResourceWithValidateConfig = &externalTarget{}
)

// Shapes follow the official v2 spec for /data-protect/external-targets
// (ExternalTarget -> archivalParams/tieringParams -> awsParams/azureParams).

// AWS storage class -> the nested params key (all share CommonAWSCategoryParams
// + awsCloudStandardParams per the spec).
var awsClassKeys = map[string]string{
	"AmazonS3Standard":           "awsS3StandardParams",
	"AmazonS3StandardIA":         "awsS3StandardIAParams",
	"AmazonS3OneZoneIA":          "awsS3OneZoneIAParams",
	"AmazonS3IntelligentTiering": "awsS3IntelligentParams",
	"AmazonS3Glacier":            "awsS3GlacierParams",
	"AmazonS3GlacierDeepArchive": "awsS3GlacierDeepArchiveParams",
	"AmazonGlacier":              "awsGlacierParams",
	"AmazonS3GlacierIR":          "awsS3GlacierIRParams",
}

var awsTieringClasses = []string{"AmazonS3Standard", "AmazonS3StandardIA", "AmazonS3IntelligentTiering"}

var azureClassKeys = map[string]string{
	"AzureHotBlob":     "hotBlobParams",
	"AzureCoolBlob":    "coolBlobParams",
	"AzureColdBlob":    "coldBlobParams",
	"AzureArchiveBlob": "archiveBlobParams",
}

// Other providers: archival storage classes (tiering allows only the first of each).
var (
	gcpClasses    = []string{"GCPStandard", "GCPColdline", "GCPNearline", "GCPArchive"}
	s3CompClasses = []string{"S3CompatibleRegular", "S3CompatibleTapeBased"}
	oracleClasses = []string{"OracleObjectStorage", "OracleArchiveStorage"}
)

// storageTypes are the accepted storage_type values (the spec calls GCP "Google").
var storageTypes = []string{"AWS", "Azure", "Google", "S3Compatible", "Oracle"}

type externalTarget struct{ c *client.Client }

func NewExternalTargetResource() resource.Resource { return &externalTarget{} }

type etModel struct {
	ID                 types.Int64  `tfsdk:"id"`
	Name               types.String `tfsdk:"name"`
	PurposeType        types.String `tfsdk:"purpose_type"`
	StorageType        types.String `tfsdk:"storage_type"`
	StorageClass       types.String `tfsdk:"storage_class"`
	BucketName         types.String `tfsdk:"bucket_name"`
	Region             types.String `tfsdk:"region"`
	AWSAuthMethod      types.String `tfsdk:"aws_auth_method"`
	AccessKeyID        types.String `tfsdk:"access_key_id"`
	SecretAccessKey    types.String `tfsdk:"secret_access_key"`
	IAMRole            types.String `tfsdk:"iam_role"`
	IAMRoleAccountID   types.String `tfsdk:"iam_role_account_id"`
	ContainerName      types.String `tfsdk:"container_name"`
	StorageAccountName types.String `tfsdk:"storage_account_name"`
	StorageAccessKey   types.String `tfsdk:"storage_access_key"`
	AzureCategory      types.String `tfsdk:"azure_category"`
	ProjectID          types.String `tfsdk:"project_id"`
	ClientEmail        types.String `tfsdk:"client_email"`
	ClientPrivateKey   types.String `tfsdk:"client_private_key"`
	Endpoint           types.String `tfsdk:"endpoint"`
	SecureConnection   types.Bool   `tfsdk:"secure_connection"`
	SignatureVersion   types.Int64  `tfsdk:"signature_version"`
	Tenancy            types.String `tfsdk:"tenancy"`
	Compression        types.String `tfsdk:"compression"`
	EncryptionLevel    types.String `tfsdk:"encryption_level"`
	IncrementalArchive types.Bool   `tfsdk:"incremental_archival"`
	SourceSideDedup    types.Bool   `tfsdk:"source_side_dedup"`
}

func (r *externalTarget) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_external_target"
}

func (r *externalTarget) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		Description: "An external (cloud) target Cohesity archives to (`purpose_type = \"Archival\"`, referenced from " +
			"`cohesity_policy.archival_targets`) or tiers cold data to (`purpose_type = \"Tiering\"`). Supports AWS S3, Azure " +
			"blob, Google Cloud Storage (GCS), S3-compatible object stores and Oracle object storage, selected by `storage_type`; " +
			"each provider uses its own subset of the attributes below. v2 data-protect/external-targets. " +
			"Only credentials, the authentication method and the incremental/dedup flags can be edited in place; changing anything else " +
			"replaces the target -- which fails while a policy still archives to it.",
		Attributes: map[string]schema.Attribute{
			"id":   schema.Int64Attribute{Computed: true, PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()}},
			"name": schema.StringAttribute{Required: true, PlanModifiers: replace},
			"purpose_type": schema.StringAttribute{
				Required: true, PlanModifiers: replace, Description: "`Archival` or `Tiering`.",
			},
			"storage_type": schema.StringAttribute{
				Required: true, PlanModifiers: replace,
				Description: "`AWS`, `Azure`, `Google` (GCS), `S3Compatible` or `Oracle`.",
			},
			"storage_class": schema.StringAttribute{
				Required: true, PlanModifiers: replace,
				Description: "AWS: AmazonS3Standard, AmazonS3StandardIA, AmazonS3OneZoneIA, AmazonS3IntelligentTiering, AmazonS3Glacier, " +
					"AmazonS3GlacierDeepArchive, AmazonGlacier, AmazonS3GlacierIR (Tiering: Standard, StandardIA or IntelligentTiering only). " +
					"Azure: AzureHotBlob, AzureCoolBlob, AzureColdBlob, AzureArchiveBlob (Tiering: AzureHotBlob only). " +
					"Google: GCPStandard, GCPColdline, GCPNearline, GCPArchive (Tiering: GCPStandard only). " +
					"S3Compatible: S3CompatibleRegular, S3CompatibleTapeBased (Tiering: S3CompatibleRegular; the class isn't sent). " +
					"Oracle: OracleObjectStorage, OracleArchiveStorage (Tiering: OracleObjectStorage only).",
			},
			"bucket_name": schema.StringAttribute{Optional: true, PlanModifiers: replace, Description: "AWS, Google, S3Compatible, Oracle: the bucket (must already exist)."},
			"region": schema.StringAttribute{
				Optional: true, PlanModifiers: replace,
				Description: "AWS and Oracle: required. Azure, Google and S3Compatible: optional.",
			},
			"project_id":   schema.StringAttribute{Optional: true, PlanModifiers: replace, Description: "Google: the GCP project ID."},
			"client_email": schema.StringAttribute{Optional: true, Description: "Google: the service account's email address."},
			"client_private_key": schema.StringAttribute{
				Optional: true, Sensitive: true,
				Description: "Google: the service account's private key (PEM). Never returned by the API; stored (marked sensitive) in Terraform state.",
			},
			"endpoint": schema.StringAttribute{Optional: true, PlanModifiers: replace, Description: "S3Compatible: the endpoint host or URL."},
			"secure_connection": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(true),
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.RequiresReplace()},
				Description:   "S3Compatible: use HTTPS (default true).",
			},
			"signature_version": schema.Int64Attribute{
				Optional: true, PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
				Description: "S3Compatible: S3 signature version (e.g. 2 or 4); omitted from the request when unset.",
			},
			"tenancy": schema.StringAttribute{Optional: true, PlanModifiers: replace, Description: "Oracle: the tenancy."},
			"aws_auth_method": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString("iam_user"),
				Description: "AWS only: `iam_user` (access_key_id + secret_access_key) or `iam_role` (iam_role).",
			},
			"access_key_id": schema.StringAttribute{Optional: true, Description: "AWS (iam_user), S3Compatible, Oracle: the access key ID."},
			"secret_access_key": schema.StringAttribute{
				Optional: true, Sensitive: true,
				Description: "AWS (iam_user), S3Compatible: the secret key. Never returned by the API, so it is taken from config/state; stored (marked sensitive) in Terraform state.",
			},
			"iam_role":             schema.StringAttribute{Optional: true, Description: "AWS iam_role: the role ARN."},
			"iam_role_account_id":  schema.StringAttribute{Optional: true, Description: "AWS iam_role: the account ID that owns the role."},
			"container_name":       schema.StringAttribute{Optional: true, PlanModifiers: replace, Description: "Azure: blob container."},
			"storage_account_name": schema.StringAttribute{Optional: true, PlanModifiers: replace, Description: "Azure: storage account."},
			"storage_access_key": schema.StringAttribute{
				Optional: true, Sensitive: true,
				Description: "Azure: storage account access key; Oracle: the secret key. Never returned by the API; stored (marked sensitive) in Terraform state.",
			},
			"azure_category": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString("AzureStandard"), PlanModifiers: replace,
				Description: "Azure cloud: `AzureStandard` (commercial; default), `AzureGovCloud`, or `Azure`.",
			},
			"compression": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString("Low"), PlanModifiers: replace,
				Description: "`None`, `Low` or `High`.",
			},
			"encryption_level": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString("Strong"), PlanModifiers: replace,
				Description: "`None`, `Weak` or `Strong`.",
			},
			"incremental_archival": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true), Description: "Archival only."},
			"source_side_dedup":    schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true), Description: "Archival only."},
		},
	}
}

func (r *externalTarget) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *externalTarget) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	n, err := strconv.ParseInt(req.ID, 10, 64)
	if err != nil {
		resp.Diagnostics.AddError("Invalid import ID", "expected the numeric external target ID")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), n)...)
}

func (r *externalTarget) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m etModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || m.PurposeType.IsUnknown() || m.StorageType.IsUnknown() || m.StorageClass.IsUnknown() {
		return
	}
	fail := func(attrName, msg string) {
		resp.Diagnostics.AddAttributeError(path.Root(attrName), "Invalid configuration", msg)
	}
	purpose, stype, class := m.PurposeType.ValueString(), m.StorageType.ValueString(), m.StorageClass.ValueString()
	if !inList(purpose, "Archival", "Tiering") {
		fail("purpose_type", `must be "Archival" or "Tiering"`)
		return
	}
	for _, kv := range []struct {
		n string
		v types.String
		a []string
	}{{"compression", m.Compression, []string{"None", "Low", "High"}}, {"encryption_level", m.EncryptionLevel, []string{"None", "Weak", "Strong"}}} {
		if known(kv.v) && !inList(kv.v.ValueString(), kv.a...) {
			fail(kv.n, "must be one of: "+strings.Join(kv.a, ", "))
		}
	}
	missing := func(attrName string, v types.String) {
		if v.IsNull() {
			fail(attrName, attrName+" is required for storage_type = "+stype)
		}
	}
	// checkClass validates a class against an archival list; tiering allows only tierClass.
	checkClass := func(label string, valid []string, tierClass, attrName string) {
		if !inList(class, valid...) {
			fail(attrName, "not a valid "+label+" storage class: "+class+" (use one of "+strings.Join(valid, ", ")+")")
		} else if purpose == "Tiering" && class != tierClass {
			fail(attrName, "Tiering supports only "+tierClass)
		}
	}
	switch stype {
	case "AWS":
		if _, ok := awsClassKeys[class]; !ok {
			fail("storage_class", "not a valid AWS storage class: "+class)
		} else if purpose == "Tiering" && !inList(class, awsTieringClasses...) {
			fail("storage_class", "Tiering supports only "+strings.Join(awsTieringClasses, ", "))
		}
		missing("bucket_name", m.BucketName)
		missing("region", m.Region)
		switch m.AWSAuthMethod.ValueString() {
		case "iam_user", "":
			if !m.AWSAuthMethod.IsUnknown() {
				missing("access_key_id", m.AccessKeyID)
				missing("secret_access_key", m.SecretAccessKey)
			}
		case "iam_role":
			missing("iam_role", m.IAMRole)
		default:
			fail("aws_auth_method", `must be "iam_user" or "iam_role"`)
		}
	case "Azure":
		if _, ok := azureClassKeys[class]; !ok {
			fail("storage_class", "not a valid Azure storage class: "+class)
		} else if purpose == "Tiering" && class != "AzureHotBlob" {
			fail("storage_class", "Tiering supports only AzureHotBlob")
		}
		missing("container_name", m.ContainerName)
		missing("storage_account_name", m.StorageAccountName)
		missing("storage_access_key", m.StorageAccessKey)
	case "Google":
		checkClass("Google", gcpClasses, "GCPStandard", "storage_class")
		missing("bucket_name", m.BucketName)
		missing("project_id", m.ProjectID)
		missing("client_email", m.ClientEmail)
		missing("client_private_key", m.ClientPrivateKey)
	case "S3Compatible":
		checkClass("S3Compatible", s3CompClasses, "S3CompatibleRegular", "storage_class")
		missing("bucket_name", m.BucketName)
		missing("endpoint", m.Endpoint)
		missing("access_key_id", m.AccessKeyID)
		missing("secret_access_key", m.SecretAccessKey)
	case "Oracle":
		checkClass("Oracle", oracleClasses, "OracleObjectStorage", "storage_class")
		missing("bucket_name", m.BucketName)
		missing("region", m.Region)
		missing("tenancy", m.Tenancy)
		missing("access_key_id", m.AccessKeyID)
		missing("storage_access_key", m.StorageAccessKey)
	default:
		fail("storage_type", "must be one of: "+strings.Join(storageTypes, ", "))
	}
}

// setIf copies v into m[key] when it is set.
func setIf(m map[string]any, key string, v types.String) {
	if !v.IsNull() && !v.IsUnknown() {
		m[key] = v.ValueString()
	}
}

// keepOrSet refreshes an optional attribute from the cluster: it takes the cluster's value when there is one,
// and otherwise leaves the attribute as it was (null stays null, so an unset optional never shows a diff).
func keepOrSet(dst *types.String, v string) {
	if v != "" {
		*dst = types.StringValue(v)
	}
}

// buildTarget produces the ExternalTarget request body.
func buildTarget(m etModel) map[string]any {
	purpose, stype, class := m.PurposeType.ValueString(), m.StorageType.ValueString(), m.StorageClass.ValueString()
	body := map[string]any{
		"name":        m.Name.ValueString(),
		"purposeType": purpose,
		"compression": m.Compression.ValueString(),
	}

	params := map[string]any{"storageType": stype}
	if purpose == "Archival" {
		params["encryption"] = map[string]any{"encryptionLevel": m.EncryptionLevel.ValueString()}
	} else {
		params["encryptionLevel"] = m.EncryptionLevel.ValueString()
	}

	var sub map[string]any
	switch stype {
	case "AWS":
		var auth map[string]any
		if m.AWSAuthMethod.ValueString() == "iam_role" {
			role := map[string]any{"iAmRole": m.IAMRole.ValueString()}
			if !m.IAMRoleAccountID.IsNull() {
				role["accountId"] = m.IAMRoleAccountID.ValueString()
			}
			auth = map[string]any{"authenticationType": "kUseIAMRole", "iAmRoleParams": role}
		} else {
			auth = map[string]any{"authenticationType": "kUseIAMUser", "iAmUserParams": map[string]any{
				"accessKeyId": m.AccessKeyID.ValueString(), "secretAccessKey": m.SecretAccessKey.ValueString(),
			}}
		}
		sub = map[string]any{
			"bucketName":   m.BucketName.ValueString(),
			"region":       m.Region.ValueString(),
			"storageClass": class,
			awsClassKeys[class]: map[string]any{
				"cloudType":              "AmazonStandard",
				"awsCloudStandardParams": map[string]any{"authenticationMethod": auth},
			},
		}
		params["awsParams"] = sub
	case "Azure":
		sub = map[string]any{
			"containerName":       m.ContainerName.ValueString(),
			"storageAccountName":  m.StorageAccountName.ValueString(),
			"storageAccessKey":    m.StorageAccessKey.ValueString(),
			"storageClass":        class,
			azureClassKeys[class]: map[string]any{"category": m.AzureCategory.ValueString()},
		}
		if !m.Region.IsNull() {
			sub["region"] = m.Region.ValueString()
		}
		params["azureParams"] = sub
	case "Google":
		sub = map[string]any{
			"bucketName":         m.BucketName.ValueString(),
			"projectId":          m.ProjectID.ValueString(),
			"clientEmailAddress": m.ClientEmail.ValueString(),
			"clientPrivateKey":   m.ClientPrivateKey.ValueString(),
			"storageClass":       class,
		}
		setIf(sub, "region", m.Region)
		params["gcpParams"] = sub
	case "S3Compatible":
		sub = map[string]any{
			"bucketName":       m.BucketName.ValueString(),
			"endPoint":         m.Endpoint.ValueString(),
			"accessKeyId":      m.AccessKeyID.ValueString(),
			"secretAccessKey":  m.SecretAccessKey.ValueString(),
			"secureConnection": m.SecureConnection.ValueBool(),
		}
		if purpose == "Archival" { // the tiering schema has no storageClass
			sub["storageClass"] = class
		}
		setIf(sub, "region", m.Region)
		if !m.SignatureVersion.IsNull() {
			sub["signatureVersion"] = m.SignatureVersion.ValueInt64()
		}
		params["s3CompParams"] = sub
	case "Oracle":
		sub = map[string]any{
			"bucketName":       m.BucketName.ValueString(),
			"region":           m.Region.ValueString(),
			"tenancy":          m.Tenancy.ValueString(),
			"accessKeyId":      m.AccessKeyID.ValueString(),
			"storageAccessKey": m.StorageAccessKey.ValueString(),
			"storageClass":     class,
		}
		params["oracleParams"] = sub
	}
	if purpose == "Archival" {
		sub["isIncrementalArchivalEnabled"] = m.IncrementalArchive.ValueBool()
		sub["sourceSideDeduplication"] = m.SourceSideDedup.ValueBool()
		body["archivalParams"] = params
	} else {
		body["tieringParams"] = params
	}
	return body
}

func (r *externalTarget) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan etModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var out map[string]any
	if err := r.c.Do(ctx, "POST", "v2", "data-protect/external-targets", buildTarget(plan), &out); err != nil {
		resp.Diagnostics.AddError("Creating external target failed", err.Error())
		return
	}
	id, ok := asInt64(out["id"])
	if !ok {
		resp.Diagnostics.AddError("Create succeeded but response had no id", fmt.Sprintf("%v", out))
		return
	}
	plan.ID = types.Int64Value(id)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *externalTarget) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var st etModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var g map[string]any
	if err := r.c.Do(ctx, "GET", "v2", fmt.Sprintf("data-protect/external-targets/%d", st.ID.ValueInt64()), nil, &g); err != nil {
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Reading external target failed", err.Error())
		return
	}

	st.Name = types.StringValue(asString(g["name"]))
	purpose := asString(g["purposeType"])
	st.PurposeType = types.StringValue(purpose)
	if c := asString(g["compression"]); c != "" {
		st.Compression = types.StringValue(c)
	}
	var p any
	if purpose == "Tiering" {
		p = g["tieringParams"]
		if lv := asString(dig(p, "encryptionLevel")); lv != "" {
			st.EncryptionLevel = types.StringValue(lv)
		}
	} else {
		p = g["archivalParams"]
		if lv := asString(dig(p, "encryption", "encryptionLevel")); lv != "" {
			st.EncryptionLevel = types.StringValue(lv)
		}
	}
	stype := asString(dig(p, "storageType"))
	st.StorageType = types.StringValue(stype)

	var sub any
	switch stype {
	case "AWS":
		sub = dig(p, "awsParams")
		st.BucketName = types.StringValue(asString(dig(sub, "bucketName")))
		st.Region = types.StringValue(asString(dig(sub, "region")))
	case "Azure":
		sub = dig(p, "azureParams")
		st.ContainerName = types.StringValue(asString(dig(sub, "containerName")))
		st.StorageAccountName = types.StringValue(asString(dig(sub, "storageAccountName")))
	case "Google":
		sub = dig(p, "gcpParams")
		st.BucketName = types.StringValue(asString(dig(sub, "bucketName")))
		st.ProjectID = types.StringValue(asString(dig(sub, "projectId")))
		st.ClientEmail = types.StringValue(asString(dig(sub, "clientEmailAddress")))
		keepOrSet(&st.Region, asString(dig(sub, "region")))
	case "S3Compatible":
		sub = dig(p, "s3CompParams")
		st.BucketName = types.StringValue(asString(dig(sub, "bucketName")))
		st.Endpoint = types.StringValue(asString(dig(sub, "endPoint")))
		keepOrSet(&st.AccessKeyID, asString(dig(sub, "accessKeyId")))
		keepOrSet(&st.Region, asString(dig(sub, "region")))
		if b, ok := dig(sub, "secureConnection").(bool); ok {
			st.SecureConnection = types.BoolValue(b)
		}
		if n, ok := asInt64(dig(sub, "signatureVersion")); ok && !st.SignatureVersion.IsNull() {
			st.SignatureVersion = types.Int64Value(n)
		}
	case "Oracle":
		sub = dig(p, "oracleParams")
		st.BucketName = types.StringValue(asString(dig(sub, "bucketName")))
		st.Region = types.StringValue(asString(dig(sub, "region")))
		st.Tenancy = types.StringValue(asString(dig(sub, "tenancy")))
		keepOrSet(&st.AccessKeyID, asString(dig(sub, "accessKeyId")))
	}
	keepOrSet(&st.StorageClass, asString(dig(sub, "storageClass")))
	if b, ok := dig(sub, "isIncrementalArchivalEnabled").(bool); ok {
		st.IncrementalArchive = types.BoolValue(b)
	}
	if b, ok := dig(sub, "sourceSideDeduplication").(bool); ok {
		st.SourceSideDedup = types.BoolValue(b)
	}
	// Credentials are never returned; keep what's in state. Fill defaults for an import.
	if st.AWSAuthMethod.IsNull() {
		st.AWSAuthMethod = types.StringValue("iam_user")
	}
	if st.SecureConnection.IsNull() {
		st.SecureConnection = types.BoolValue(true)
	}
	if st.AzureCategory.IsNull() {
		st.AzureCategory = types.StringValue("AzureStandard")
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &st)...)
}

func (r *externalTarget) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, st etModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ep := fmt.Sprintf("data-protect/external-targets/%d", st.ID.ValueInt64())
	var body map[string]any
	if err := r.c.Do(ctx, "GET", "v2", ep, nil, &body); err != nil {
		resp.Diagnostics.AddError("Reading external target before update failed", err.Error())
		return
	}
	// Overlay the managed fields onto what the cluster has, so anything we don't model survives.
	body = deepMerge(body, buildTarget(plan))
	if err := r.c.Do(ctx, "PUT", "v2", ep, body, nil); err != nil {
		resp.Diagnostics.AddError("Updating external target failed", err.Error())
		return
	}
	plan.ID = st.ID
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *externalTarget) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var st etModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.Do(ctx, "DELETE", "v2", fmt.Sprintf("data-protect/external-targets/%d", st.ID.ValueInt64()), nil, nil); err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Deleting external target failed", err.Error())
	}
}

// ------------------------------------------------------------ data source

type externalTargetDS struct{ c *client.Client }

type externalTargetDSModel struct {
	Name        types.String `tfsdk:"name"`
	ID          types.Int64  `tfsdk:"id"`
	PurposeType types.String `tfsdk:"purpose_type"`
	StorageType types.String `tfsdk:"storage_type"`
}

func NewExternalTargetDataSource() datasource.DataSource { return &externalTargetDS{} }

func (d *externalTargetDS) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_external_target"
}

func (d *externalTargetDS) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = dsschema.Schema{
		Description: "Looks up an existing external target by name, e.g. to reference one in `cohesity_policy.archival_targets` without managing it.",
		Attributes: map[string]dsschema.Attribute{
			"name":         dsschema.StringAttribute{Required: true},
			"id":           dsschema.Int64Attribute{Computed: true},
			"purpose_type": dsschema.StringAttribute{Computed: true},
			"storage_type": dsschema.StringAttribute{Computed: true},
		},
	}
}

func (d *externalTargetDS) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (d *externalTargetDS) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m externalTargetDSModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var out map[string]any
	if err := d.c.Do(ctx, "GET", "v2", "data-protect/external-targets", nil, &out); err != nil {
		resp.Diagnostics.AddError("Listing external targets failed", err.Error())
		return
	}
	for _, t := range asSlice(out["externalTargets"]) {
		if asString(dig(t, "name")) != m.Name.ValueString() {
			continue
		}
		id, ok := asInt64(dig(t, "id"))
		if !ok {
			continue
		}
		m.ID = types.Int64Value(id)
		purpose := asString(dig(t, "purposeType"))
		m.PurposeType = types.StringValue(purpose)
		key := "archivalParams"
		if purpose == "Tiering" {
			key = "tieringParams"
		}
		m.StorageType = types.StringValue(asString(dig(t, key, "storageType")))
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
		return
	}
	resp.Diagnostics.AddError("External target not found", fmt.Sprintf("no external target named %q", m.Name.ValueString()))
}

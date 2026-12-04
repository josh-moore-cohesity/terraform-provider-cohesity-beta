# Example: external targets (archive / tier to AWS S3, Azure, GCP GCS, S3-compatible, Oracle)

> Provided as-is and untested against a live cluster -- see the top-level README. The request bodies follow Cohesity's
> published v2 API reference for `/data-protect/external-targets` (`ExternalTarget` -> `archivalParams` / `tieringParams` ->
> `awsParams` / `azureParams` / `gcpParams` / `s3CompParams` / `oracleParams`). Which fields the cluster accepts can vary by
> software version.

One resource, `cohesity_external_target`, registers any of these. `storage_type` selects the provider and with it the
attributes that apply:

| `storage_type` | Target | Required attributes | `storage_class` values |
|---|---|---|---|
| `AWS` | S3 bucket | `bucket_name`, `region`, and `access_key_id` + `secret_access_key` **or** `aws_auth_method = "iam_role"` + `iam_role` | `AmazonS3Standard`, `AmazonS3StandardIA`, `AmazonS3OneZoneIA`, `AmazonS3IntelligentTiering`, `AmazonS3Glacier`, `AmazonS3GlacierDeepArchive`, `AmazonGlacier`, `AmazonS3GlacierIR` |
| `Azure` | Blob container | `storage_account_name`, `container_name`, `storage_access_key` | `AzureHotBlob`, `AzureCoolBlob`, `AzureColdBlob`, `AzureArchiveBlob` |
| `Google` | GCS bucket | `bucket_name`, `project_id`, `client_email`, `client_private_key` | `GCPStandard`, `GCPColdline`, `GCPNearline`, `GCPArchive` |
| `S3Compatible` | any S3-API object store (MinIO, Ceph, Cloudian, Wasabi, ...) | `bucket_name`, `endpoint`, `access_key_id`, `secret_access_key` (optional: `region`, `secure_connection`, `signature_version`) | `S3CompatibleRegular`, `S3CompatibleTapeBased` |
| `Oracle` | OCI object storage bucket | `bucket_name`, `region`, `tenancy`, `access_key_id`, `storage_access_key` | `OracleObjectStorage`, `OracleArchiveStorage` |

The bucket / container must already exist. The spec calls Google Cloud `Google`, not `GCP`. For `Tiering`, only the first
class of each provider is allowed (AWS: Standard, StandardIA or IntelligentTiering). Wrong or missing attributes are reported
at `terraform plan` time. IBM Cloud Object Storage, NAS and tape targets exist in the API but are not modeled here.

## What the two purposes mean

| `purpose_type` | Use | Referenced from |
|---|---|---|
| `Archival` | keep a copy of backups in the target | a policy's `archival_targets` (see `cohesity_policy`) |
| `Tiering`  | move cold data to the target | the cluster's tiering configuration |

This provider creates and manages the **target** only.

## Add

The example always creates an AWS S3 archive target (and a policy that archives to it); each other provider is opt-in:

```bash
export TF_VAR_s3_secret_access_key=...
terraform apply -var s3_bucket=my-bucket -var s3_region=us-east-1 -var s3_access_key_id=AKIA...

# add more -- any combination
export TF_VAR_azure_storage_access_key=...
export TF_VAR_gcs_private_key="$(cat private-key.pem)"
export TF_VAR_s3compat_secret_access_key=...
terraform apply ... \
  -var add_azure_target=true  -var azure_storage_account=... -var azure_container=... \
  -var add_gcs_target=true    -var gcs_bucket=... -var gcs_project_id=... -var gcs_client_email=sa@proj.iam.gserviceaccount.com \
  -var add_s3compat_target=true -var s3compat_bucket=... -var s3compat_endpoint=minio.example.com:9000 -var s3compat_access_key_id=... \
  -var add_s3_tier_target=true -var s3_tier_bucket=...
```

## Edit

| Change | Result |
|---|---|
| `access_key_id`, `secret_access_key`, `storage_access_key`, `client_email`, `client_private_key`, `aws_auth_method`, `iam_role*` | **in place** (rotate credentials) |
| `incremental_archival`, `source_side_dedup` | **in place** |
| `name`, `purpose_type`, `storage_type`, `storage_class`, bucket / container / account, `region`, `project_id`, `endpoint`, `tenancy`, `secure_connection`, `signature_version`, `compression`, `encryption_level` | **replaced** |

A replacement means delete-then-create, and a cluster will normally refuse to delete a target a policy still archives to
(the test mock does; not verified against a real cluster), so move the policy to another target first.

```bash
TF_VAR_s3_secret_access_key=NEWSECRET terraform apply -var s3_access_key_id=AKIANEW...   # rotate in place
```

## Delete

```bash
terraform destroy -target=cohesity_external_target.s3_archive   # also destroys the policy that depends on it
terraform destroy                                               # everything (policy first, then targets)
```

Remove policies that archive to a target before (or together with) the target itself; in this example Terraform does that
ordering for you because the policy references the target. Deleting a target that still holds archived data may be refused
or may orphan that data -- check Cohesity's documentation for your version before destroying a target in production.

## Notes

- Cloud secrets are never returned by the API, so Terraform keeps them (marked sensitive) in **state**: protect your state file.
- `terraform import cohesity_external_target.s3_archive <numeric id>`; credentials then show up as an in-place update on the next plan.
- Encryption keys: for `encryption_level = "Strong"` Cohesity may expect you to download the key file after creating the target.
  That step isn't automated here.
- To use a target you didn't create with Terraform, look it up with `data "cohesity_external_target"` (by name).

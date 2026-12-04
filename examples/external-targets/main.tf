# External targets: cloud / object storage that Cohesity archives backups to, or tiers cold data to.
# One resource, `cohesity_external_target`, covers every provider; `storage_type` picks which
# attributes apply:
#
#   AWS           S3                       bucket_name, region, access_key_id + secret_access_key (or iam_role)
#   Azure         Blob container           storage_account_name, container_name, storage_access_key
#   Google        Cloud Storage (GCS)      bucket_name, project_id, client_email, client_private_key
#   S3Compatible  any S3 API object store  bucket_name, endpoint, access_key_id, secret_access_key
#   Oracle        OCI object storage       bucket_name, region, tenancy, access_key_id, storage_access_key
#
# purpose_type:
#   Archival  a copy of backups is written to the bucket; referenced from a policy's `archival_targets`
#   Tiering   cold data is moved to the bucket
#
# This example always creates the AWS target (needed to show a policy using it) and the others only
# when you turn them on with -var add_<provider>_target=true.
#
# Provider credentials come from the environment (COHESITY_API_KEY, ...). Cloud secrets: use TF_VAR_*:
#   export TF_VAR_s3_secret_access_key=...
#   export TF_VAR_azure_storage_access_key=...
#   export TF_VAR_gcs_private_key="$(cat sa-key-private-key.pem)"
#
# See README.md in this directory for the add -> edit -> delete walk-through.

terraform {
  required_providers {
    cohesity = {
      source = "registry.terraform.io/local/cohesity"
    }
  }
}

provider "cohesity" {}

# --- 1. AWS S3 archival target -------------------------------------------------------
variable "s3_bucket" {
  type    = string
  default = "my-cohesity-archive"
}

variable "s3_region" {
  type    = string
  default = "us-east-1"
}

variable "s3_access_key_id" {
  type    = string
  default = ""
}

variable "s3_secret_access_key" {
  type      = string
  sensitive = true
  default   = ""
}

resource "cohesity_external_target" "s3_archive" {
  name          = "tf-s3-archive"
  purpose_type  = "Archival"
  storage_type  = "AWS"
  storage_class = "AmazonS3Standard" # or AmazonS3StandardIA, AmazonS3GlacierDeepArchive, ...

  bucket_name = var.s3_bucket
  region      = var.s3_region

  aws_auth_method   = "iam_user"
  access_key_id     = var.s3_access_key_id
  secret_access_key = var.s3_secret_access_key
  # For an IAM role instead:
  #   aws_auth_method     = "iam_role"
  #   iam_role            = "arn:aws:iam::123456789012:role/CohesityArchive"
  #   iam_role_account_id = "123456789012"

  compression          = "Low"
  encryption_level     = "Strong"
  incremental_archival = true
  source_side_dedup    = true
}

# A tiering target uses the same resource with purpose_type = "Tiering" (and a tiering-capable class).
variable "add_s3_tier_target" {
  type    = bool
  default = false
}

variable "s3_tier_bucket" {
  type    = string
  default = "my-cohesity-tier"
}

resource "cohesity_external_target" "s3_tier" {
  count = var.add_s3_tier_target ? 1 : 0

  name          = "tf-s3-tier"
  purpose_type  = "Tiering"
  storage_type  = "AWS"
  storage_class = "AmazonS3StandardIA" # Tiering allows Standard, StandardIA or IntelligentTiering

  bucket_name       = var.s3_tier_bucket
  region            = var.s3_region
  access_key_id     = var.s3_access_key_id
  secret_access_key = var.s3_secret_access_key
}

# --- 2. Azure blob container (optional) -----------------------------------------------
variable "add_azure_target" {
  type    = bool
  default = false
}

variable "azure_storage_account" {
  type    = string
  default = ""
}

variable "azure_container" {
  type    = string
  default = ""
}

variable "azure_storage_access_key" {
  type      = string
  sensitive = true
  default   = ""
}

resource "cohesity_external_target" "azure_archive" {
  count = var.add_azure_target ? 1 : 0

  name          = "tf-azure-archive"
  purpose_type  = "Archival"
  storage_type  = "Azure"
  storage_class = "AzureCoolBlob" # AzureHotBlob, AzureCoolBlob, AzureColdBlob, AzureArchiveBlob

  storage_account_name = var.azure_storage_account
  container_name       = var.azure_container
  storage_access_key   = var.azure_storage_access_key
}

# --- 3. Google Cloud Storage (GCS) bucket (optional) -----------------------------------
variable "add_gcs_target" {
  type    = bool
  default = false
}

variable "gcs_bucket" {
  type    = string
  default = ""
}

variable "gcs_project_id" {
  type    = string
  default = ""
}

variable "gcs_client_email" {
  type    = string
  default = ""
}

variable "gcs_private_key" {
  type      = string
  sensitive = true
  default   = ""
}

resource "cohesity_external_target" "gcs_archive" {
  count = var.add_gcs_target ? 1 : 0

  name          = "tf-gcs-archive"
  purpose_type  = "Archival"
  storage_type  = "Google"
  storage_class = "GCPNearline" # GCPStandard, GCPColdline, GCPNearline, GCPArchive

  bucket_name        = var.gcs_bucket
  project_id         = var.gcs_project_id
  client_email       = var.gcs_client_email # the service account
  client_private_key = var.gcs_private_key
}

# --- 4. S3-compatible object store (optional) -------------------------------------------
# MinIO, Ceph, Cloudian, Wasabi, StorageGRID, ... anything that speaks the S3 API.
variable "add_s3compat_target" {
  type    = bool
  default = false
}

variable "s3compat_bucket" {
  type    = string
  default = ""
}

variable "s3compat_endpoint" {
  type    = string
  default = ""
}

variable "s3compat_access_key_id" {
  type    = string
  default = ""
}

variable "s3compat_secret_access_key" {
  type      = string
  sensitive = true
  default   = ""
}

resource "cohesity_external_target" "s3compat_archive" {
  count = var.add_s3compat_target ? 1 : 0

  name          = "tf-s3compat-archive"
  purpose_type  = "Archival"
  storage_type  = "S3Compatible"
  storage_class = "S3CompatibleRegular"

  bucket_name       = var.s3compat_bucket
  endpoint          = var.s3compat_endpoint
  access_key_id     = var.s3compat_access_key_id
  secret_access_key = var.s3compat_secret_access_key
  # secure_connection = true   # HTTPS (default)
  # signature_version = 4
  # region            = "us-east-1"
}

# --- 5. A policy that archives to the S3 target -----------------------------------------
# Referencing the target by ID makes Terraform create the target first and, on destroy, remove the
# policy before the target (a cluster won't delete a target a policy still archives to). Point
# target_id at any of the targets above the same way.
resource "cohesity_policy" "archive_to_s3" {
  name               = "tf-example-archive"
  schedule_unit      = "Days"
  retention_duration = 14
  retention_unit     = "Days"

  archival_targets = [
    {
      target_id          = cohesity_external_target.s3_archive.id
      schedule_unit      = "Runs"
      retention_unit     = "Months"
      retention_duration = 6
    },
  ]
}

output "s3_archive_target_id" {
  value = cohesity_external_target.s3_archive.id
}

output "other_target_ids" {
  value = {
    s3_tier  = [for t in cohesity_external_target.s3_tier : t.id]
    azure    = [for t in cohesity_external_target.azure_archive : t.id]
    gcs      = [for t in cohesity_external_target.gcs_archive : t.id]
    s3compat = [for t in cohesity_external_target.s3compat_archive : t.id]
  }
}

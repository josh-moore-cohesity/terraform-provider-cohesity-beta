# AWS workloads other than EC2: S3 buckets, Redshift clusters and RDS databases, each its own environment.
#
# UNVERIFIED: written from the 7.5 API reference, never run against a cluster. The protection type -> params key mapping for
# these is inferred (see "AWS workloads: S3, Redshift and RDS" in the README). Try one throwaway group per type first.
#
# Credentials come from the environment (nothing secret in this file):
#   COHESITY_AUTH_METHOD=helios_api_key
#   COHESITY_API_KEY=...
#   COHESITY_ACCESS_CLUSTER_ID=...

terraform {
  required_providers {
    cohesity = {
      source = "registry.terraform.io/local/cohesity"
    }
  }
}

provider "cohesity" {}

variable "aws_source_name" { type = string }
variable "policy_name" { type = string }
variable "storage_domain_name" {
  type    = string
  default = ""
}

# Names as they appear under the AWS source in Cohesity. The node `type` values below are the usual ones; if a lookup misses,
# the error lists the node types and names that exist.
variable "bucket_name" {
  type    = string
  default = ""
}
variable "rds_instance_name" {
  type    = string
  default = ""
}

data "cohesity_aws_source" "src" {
  name = var.aws_source_name
}

data "cohesity_policy" "p" {
  name = var.policy_name
}

data "cohesity_storage_domain" "sd" {
  count = data.cohesity_policy.p.is_cloud_archive_direct ? 0 : 1
  name  = var.storage_domain_name
}

data "cohesity_source_object" "bucket" {
  count       = var.bucket_name == "" ? 0 : 1
  environment = "kAWS"
  source_name = var.aws_source_name
  name        = var.bucket_name
  type        = "kS3Bucket"
}

data "cohesity_source_object" "rds" {
  count       = var.rds_instance_name == "" ? 0 : 1
  environment = "kAWS"
  source_name = var.aws_source_name
  name        = var.rds_instance_name
  type        = "kRDSInstance"
}

# S3: the objects are buckets; settings are optional and not managed while omitted.
resource "cohesity_protection_group" "s3" {
  count             = var.bucket_name == "" ? 0 : 1
  name              = "tf-s3-example"
  environment       = "kAwsS3"
  policy_id         = data.cohesity_policy.p.id
  storage_domain_id = try(data.cohesity_storage_domain.sd[0].id, null)

  s3_params = {
    source_id  = data.cohesity_aws_source.src.id
    object_ids = [data.cohesity_source_object.bucket[0].id]

    # skip_on_error                  = true
    # baseline_incremental_frequency = "Weekly" # Daily | Weekly | Monthly
    # storage_class                  = ["AmazonS3Standard", "AmazonS3StandardIA"]
  }
}

# RDS: kRDSSnapshotManager, kRDSPostgresSnapshotManager or kAWSMySQL. Tags (include_tag_ids / exclude_tag_ids) are available for
# every RDS type except kRDSPostgresSnapshotManager.
resource "cohesity_protection_group" "rds" {
  count             = var.rds_instance_name == "" ? 0 : 1
  name              = "tf-rds-example"
  environment       = "kRDSSnapshotManager"
  policy_id         = data.cohesity_policy.p.id
  storage_domain_id = try(data.cohesity_storage_domain.sd[0].id, null)

  rds_params = {
    source_id  = data.cohesity_aws_source.src.id
    object_ids = [data.cohesity_source_object.rds[0].id]
  }
}

# Redshift: environment = "kAWSRedshift" with redshift_params { source_id, object_ids, include_tag_ids, bucket_auto_create, ... }.
# Add objects one at a time with cohesity_protection_group_member (leave object_ids out and seed with initial_object_ids).

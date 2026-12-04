# Provider-based equivalent of cohesity-api-module2/.../example-protect-ec2-vms:
# protect named EC2 instances and/or auto-protect by tag (with tag exclusions).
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
variable "vm_names" {
  type    = list(string)
  default = []
}

# Tags as they appear under the AWS source in Cohesity. Each inner list is an
# AND group; the outer list is OR. A wrong name errors and lists the tags that
# do exist.
variable "include_tag_groups" {
  type    = list(list(string))
  default = []
}
variable "exclude_tag_groups" {
  type    = list(list(string))
  default = []
}

data "cohesity_aws_source" "src" {
  name = var.aws_source_name
}

data "cohesity_policy" "p" {
  name = var.policy_name
}

data "cohesity_storage_domain" "sd" {
  # CloudArchiveDirect policies must not send a storage domain.
  count = data.cohesity_policy.p.is_cloud_archive_direct ? 0 : 1
  name  = var.storage_domain_name
}

data "cohesity_aws_vm" "vm" {
  for_each    = toset(var.vm_names)
  source_name = var.aws_source_name
  vm_name     = each.key
}

data "cohesity_aws_tag" "include" {
  for_each    = toset(flatten(var.include_tag_groups))
  source_name = var.aws_source_name
  name        = each.key
}

data "cohesity_aws_tag" "exclude" {
  for_each    = toset(flatten(var.exclude_tag_groups))
  source_name = var.aws_source_name
  name        = each.key
}

resource "cohesity_protection_group" "g" {
  name              = "tf-ec2-example"
  environment       = "kAWS"
  policy_id         = data.cohesity_policy.p.id
  storage_domain_id = try(data.cohesity_storage_domain.sd[0].id, null)

  aws_params = {
    source_id = data.cohesity_aws_source.src.id
    # protection_type = "kNative" (default) | "kAgent" | "kSnapshotManager"

    vm_object_ids = [for v in data.cohesity_aws_vm.vm : v.object_id]

    include_tag_ids = length(var.include_tag_groups) > 0 ? [
      for g in var.include_tag_groups : [for t in g : data.cohesity_aws_tag.include[t].id]
    ] : null
    exclude_tag_ids = length(var.exclude_tag_groups) > 0 ? [
      for g in var.exclude_tag_groups : [for t in g : data.cohesity_aws_tag.exclude[t].id]
    ] : null
  }
}

output "protection_group_id" {
  value = cohesity_protection_group.g.id
}

# Provider-based equivalent of cohesity-api-module2/.../example-protect-vm:
# five lookup modules + ~100 lines of body-merging HCL become three data
# sources and one resource.
#
# Credentials come from the environment (nothing secret in this file):
#   COHESITY_AUTH_METHOD=helios_api_key
#   COHESITY_API_KEY=...            (e.g. from `az keyvault secret show ...`)
#   COHESITY_ACCESS_CLUSTER_ID=...

terraform {
  required_providers {
    cohesity = {
      source = "registry.terraform.io/local/cohesity"
    }
  }
}

provider "cohesity" {}

variable "azure_source_name" { type = string }
variable "vm_name"           { type = string }
variable "policy_name"       { type = string }
variable "storage_domain_name" {
  type    = string
  default = ""
}

data "cohesity_policy" "p" {
  name = var.policy_name
}

data "cohesity_storage_domain" "sd" {
  # CloudArchiveDirect policies must not send a storage domain.
  count = data.cohesity_policy.p.is_cloud_archive_direct ? 0 : 1
  name  = var.storage_domain_name
}

data "cohesity_azure_vm" "vm" {
  source_name = var.azure_source_name
  vm_name     = var.vm_name
}

resource "cohesity_protection_group" "g" {
  name              = "tf-${var.vm_name}"
  environment       = "kAzure"
  policy_id         = data.cohesity_policy.p.id
  storage_domain_id = try(data.cohesity_storage_domain.sd[0].id, null)

  azure_params = {
    vm_object_ids = [data.cohesity_azure_vm.vm.object_id]
  }
}

output "protection_group_id" {
  value = cohesity_protection_group.g.id
}

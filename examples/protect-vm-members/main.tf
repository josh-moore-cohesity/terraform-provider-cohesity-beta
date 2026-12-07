# Additive membership: the group does not set vm_object_ids, each VM is its own
# cohesity_protection_group_member. Adding or removing a VM from var.vm_names touches
# only that VM's entry; VMs added to the group by other means are left alone.
#
# Credentials come from the environment (COHESITY_AUTH_METHOD, COHESITY_API_KEY, ...).

terraform {
  required_providers {
    cohesity = {
      source = "registry.terraform.io/local/cohesity"
    }
  }
}

provider "cohesity" {}

variable "azure_source_name" { type = string }
variable "vm_names" { type = set(string) }
variable "policy_name" { type = string }

data "cohesity_policy" "p" {
  name = var.policy_name
}

data "cohesity_azure_vm" "vm" {
  for_each    = var.vm_names
  source_name = var.azure_source_name
  vm_name     = each.value
}

resource "cohesity_protection_group" "g" {
  name        = "tf-azure-vms"
  environment = "kAzure"
  policy_id   = data.cohesity_policy.p.id

  # Add storage_domain_id unless the policy is CloudArchiveDirect (see ../protect-azure-vm).
  azure_params = {
    # vm_object_ids intentionally omitted: the members below own the list.
  }
}

resource "cohesity_protection_group_member" "vm" {
  for_each            = data.cohesity_azure_vm.vm
  protection_group_id = cohesity_protection_group.g.id
  object_id           = each.value.object_id
}

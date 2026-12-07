# Additive membership: the group does not set vm_object_ids (which would be authoritative);
# each VM is its own cohesity_protection_group_member. Adding or removing a VM from var.vm_names
# touches only that VM's entry; VMs added to the group by other means are left alone.
#
# A protection group cannot exist without a VM, so initial_vm_object_ids gives the new group
# its starting VMs. It is read only when the group is created. The members then adopt those
# VMs (no change on the cluster) and add any later ones. On destroy the last VM is left in
# the group (with a warning) and goes away when the group is deleted.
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
    initial_vm_object_ids = [for v in data.cohesity_azure_vm.vm : v.object_id]
  }
}

resource "cohesity_protection_group_member" "vm" {
  for_each            = data.cohesity_azure_vm.vm
  protection_group_id = cohesity_protection_group.g.id
  object_id           = each.value.object_id
}

# Recover Azure VMs from their newest Cohesity snapshot, into a new resource group / network.
#
# Recovery is an ACTION, not a resource: it runs once when you ask it to, leaves nothing in Terraform state, and
# is never re-run by a later `terraform apply`. Needs Terraform 1.14 or later.
#
#   terraform apply -invoke=action.cohesity_recover_azure_vms.restore -var ...
#
# See README.md in this directory for what to expect and how to run it from a pipeline.

variable "azure_source_name" {
  type        = string
  description = "The registered Azure source the VMs are protected from"
}

variable "azure_vm_names" {
  type        = list(string)
  description = "VMs to recover"
}

variable "azure_new_resource_group" {
  type        = string
  description = "Resource group (as shown under the source) to recover into"
}

variable "azure_new_vnet" {
  type = string
}

variable "azure_new_subnet" {
  type = string
}

variable "recovery_name" {
  type    = string
  default = "tf-recover-azure"
}

# The VMs to recover (object IDs) ...
data "cohesity_azure_vm" "vm" {
  for_each    = toset(var.azure_vm_names)
  source_name = var.azure_source_name
  vm_name     = each.key
}

# ... and the places to put them (node IDs under the source), found by name.
data "cohesity_source_object" "rg" {
  environment = "kAzure"
  source_name = var.azure_source_name
  name        = var.azure_new_resource_group
  type        = "kResourceGroup"
}

data "cohesity_source_object" "vnet" {
  environment = "kAzure"
  source_name = var.azure_source_name
  name        = var.azure_new_vnet
  type        = "kVirtualNetwork"
}

data "cohesity_source_object" "subnet" {
  environment = "kAzure"
  source_name = var.azure_source_name
  name        = var.azure_new_subnet
  type        = "kSubnet"
}

action "cohesity_recover_azure_vms" "restore" {
  config {
    name          = var.recovery_name
    vm_object_ids = [for v in data.cohesity_azure_vm.vm : v.object_id]

    # Newest snapshot by default. To recover as of a point in time instead:
    #   snapshot_time = "2026-03-01T02:00:00Z"   # newest snapshot taken at or before this
    #   protection_group_id = cohesity_protection_group.x.id

    new_location = {
      source_id          = data.cohesity_source_object.rg.source_id
      resource_group_id  = data.cohesity_source_object.rg.id
      virtual_network_id = data.cohesity_source_object.vnet.id
      subnet_id          = data.cohesity_source_object.subnet.id
      # storage_account_id = ..., region_id = ..., availability_set_id = ...
    }
    rename_suffix = "-restored"
    power_on      = true

    # recover_to_original_location = true   # instead of new_location; see the README's warning
    # wait = false                          # return as soon as the cluster accepts it
  }
}

# Recover EC2 instances from their newest Cohesity snapshot, into another VPC / region.
# (Delete this file if you only recover Azure VMs: its data sources need a registered AWS source.)
#
#   terraform apply -invoke=action.cohesity_recover_aws_vms.restore -var ...

variable "aws_source_name" {
  type        = string
  description = "The registered AWS source the instances are protected from"
}

variable "aws_vm_names" {
  type        = list(string)
  description = "EC2 instances to recover"
}

variable "aws_new_region" {
  type    = string
  default = "us-west-2"
}

variable "aws_new_vpc" {
  type = string
}

variable "aws_new_subnet" {
  type = string
}

variable "aws_new_security_group" {
  type = string
}

data "cohesity_aws_vm" "vm" {
  for_each    = toset(var.aws_vm_names)
  source_name = var.aws_source_name
  vm_name     = each.key
}

data "cohesity_source_object" "region" {
  environment = "kAWS"
  source_name = var.aws_source_name
  name        = var.aws_new_region
  type        = "kRegion"
}

data "cohesity_source_object" "vpc" {
  environment = "kAWS"
  source_name = var.aws_source_name
  name        = var.aws_new_vpc
  type        = "kVPC"
}

data "cohesity_source_object" "subnet" {
  environment = "kAWS"
  source_name = var.aws_source_name
  name        = var.aws_new_subnet
  type        = "kSubnet"
}

data "cohesity_source_object" "sg" {
  environment = "kAWS"
  source_name = var.aws_source_name
  name        = var.aws_new_security_group
  type        = "kSecurityGroup"
}

action "cohesity_recover_aws_vms" "restore" {
  config {
    name          = "tf-recover-aws"
    vm_object_ids = [for v in data.cohesity_aws_vm.vm : v.object_id]

    new_location = {
      source_id          = data.cohesity_source_object.region.source_id
      region_id          = data.cohesity_source_object.region.id
      vpc_id             = data.cohesity_source_object.vpc.id
      subnet_id          = data.cohesity_source_object.subnet.id
      security_group_ids = [data.cohesity_source_object.sg.id]
      # key_pair_id      = ...
    }
    rename_suffix = "-restored"
    custom_tags   = { restored-by = "terraform" }
  }
}

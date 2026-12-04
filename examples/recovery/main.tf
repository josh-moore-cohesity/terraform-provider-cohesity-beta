# Recovery actions: one-shot restores of Azure VMs / EC2 instances. See azure.tf, aws.tf and README.md.
#
# Provider credentials come from the environment (COHESITY_API_KEY, ...).

terraform {
  required_version = ">= 1.14.0" # actions

  required_providers {
    cohesity = {
      source = "registry.terraform.io/local/cohesity"
    }
  }
}

provider "cohesity" {}

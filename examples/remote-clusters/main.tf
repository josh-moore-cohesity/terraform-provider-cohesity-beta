# Remote clusters: register another Cohesity cluster with this one so policies can replicate to it.
#
#   cohesity_remote_cluster   registers (and edits / unregisters) the remote cluster
#   cohesity_policy           `replication_targets` refer to it by the registration's id
#
# Registration is one-directional. To replicate both ways, run this against the other cluster too.
#
# Provider credentials for THIS cluster come from the environment (COHESITY_API_KEY, ...).
# The remote cluster's credentials are variables; keep the password out of files:
#   export TF_VAR_remote_password=...
#   export TF_VAR_replication_key=...      # optional, replication encryption key
#
# See README.md in this directory for the register -> edit -> unregister walk-through.

terraform {
  required_providers {
    cohesity = {
      source = "registry.terraform.io/local/cohesity"
    }
  }
}

provider "cohesity" {}

variable "remote_addresses" {
  type        = list(string)
  description = "VIP(s) or node IPs of the remote cluster (hostnames are not supported)"
}

variable "remote_username" {
  type    = string
  default = "admin"
}

variable "remote_password" {
  type      = string
  sensitive = true
}

variable "replication_key" {
  type      = string
  sensitive = true
  default   = ""
}

# --- 1. Register the remote cluster ---------------------------------------------------
resource "cohesity_remote_cluster" "dr" {
  node_addresses = var.remote_addresses
  username       = var.remote_username
  password       = var.remote_password

  purpose     = ["Replication"] # and/or "RemoteAccess"
  description = "DR site, managed by Terraform"

  compression_enabled = true
  encryption_key      = var.replication_key == "" ? null : var.replication_key # same key on both clusters

  # Optional: which local storage domain replicates into which remote one.
  # storage_domain_pairs = [
  #   { local_storage_domain_id = 1234, remote_storage_domain_id = 5678 },
  # ]
}

# --- 2. A policy that replicates to it ---------------------------------------------------
# Referencing the registration's id makes Terraform register the cluster first and, on destroy,
# remove the policy before unregistering (a cluster won't unregister one a policy still replicates to).
resource "cohesity_policy" "replicate_to_dr" {
  name               = "tf-example-replicate"
  schedule_unit      = "Days"
  retention_duration = 14
  retention_unit     = "Days"

  replication_targets = [
    {
      cluster_id         = cohesity_remote_cluster.dr.id
      schedule_unit      = "Runs" # replicate after every run
      retention_unit     = "Days"
      retention_duration = 30 # how long the replica is kept on the remote cluster
    },
  ]
}

# An already-registered cluster can be used without managing it:
#   data "cohesity_remote_cluster" "existing" { name = "dr-cluster" }
#   ... cluster_id = data.cohesity_remote_cluster.existing.id

output "remote_cluster_id" {
  value = cohesity_remote_cluster.dr.id
}

output "remote_cluster_name" {
  value = cohesity_remote_cluster.dr.cluster_name
}

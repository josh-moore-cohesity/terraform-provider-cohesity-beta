# Create / edit / delete a protection policy.
#
# Credentials come from the environment (nothing secret in this file):
#   COHESITY_AUTH_METHOD=helios_api_key
#   COHESITY_API_KEY=...
#   COHESITY_ACCESS_CLUSTER_ID=...
#
# See README.md in this directory for the create -> edit -> delete walk-through.

terraform {
  required_providers {
    cohesity = {
      source = "registry.terraform.io/local/cohesity"
    }
  }
}

provider "cohesity" {}

variable "policy_name" {
  type    = string
  default = "tf-example-daily"
}

variable "retention_days" {
  type        = number
  default     = 30
  description = "Edit this and run `terraform apply` to see an in-place policy edit."
}

variable "archive_target_name" {
  type        = string
  default     = ""
  description = "Name of an EXISTING external target to archive to (see ../external-targets). Leave empty for no archive."
}

data "cohesity_external_target" "archive" {
  count = var.archive_target_name != "" ? 1 : 0
  name  = var.archive_target_name
}

# --- 1. A daily policy -------------------------------------------------------
resource "cohesity_policy" "daily" {
  name        = var.policy_name
  description = "Managed by Terraform"

  # Base backup: every day, keep 30 days.
  schedule_unit      = "Days"
  schedule_frequency = 1
  retention_duration = var.retention_days
  retention_unit     = "Days"

  # Failed runs are retried 3 times, 5 minutes apart (these are the defaults).
  retries                = 3
  retry_interval_minutes = 5

  # Keep the weekly run for 6 months and the monthly run for a year.
  extended_retention = [
    {
      schedule_unit      = "Weeks"
      schedule_frequency = 1
      retention_unit     = "Months"
      retention_duration = 6
    },
    {
      schedule_unit      = "Months"
      schedule_frequency = 1
      retention_unit     = "Years"
      retention_duration = 1
    },
  ]

  # Optionally archive every run to an external target.
  archival_targets = var.archive_target_name == "" ? null : [
    {
      target_id          = data.cohesity_external_target.archive[0].id
      schedule_unit      = "Runs"
      retention_unit     = "Months"
      retention_duration = 3
    },
  ]

  # Log backups (databases): every 15 minutes, keep 7 days. Not managed until set; once set,
  # removing the block removes log backups from the policy. (Commented out: try on a throwaway policy.)
  # log_backup = {
  #   schedule_unit      = "Minutes"
  #   schedule_frequency = 15
  #   retention_unit     = "Days"
  #   retention_duration = 7
  # }

  # No backups on weekday mornings 08:00-10:30 -- one window per day; time_zone defaults to America/New_York.
  # (Commented out: it really does stop backups in that window.)
  # blackout_windows = [
  #   for d in ["Monday", "Tuesday", "Wednesday", "Thursday", "Friday"] : {
  #     day          = d
  #     start_hour   = 8
  #     start_minute = 0
  #     end_hour     = 10
  #     end_minute   = 30
  #   }
  # ]

  # WORM data lock -- UNCOMMENT ONLY IF YOU MEAN IT. A Compliance lock cannot be
  # shortened or removed by anyone (including Cohesity support) until it expires,
  # and it applies to the base and every extended retention.
  # data_lock_duration = 30
  # data_lock_unit     = "Days"
}

# --- 2. A weekly policy, to show the other schedule shapes --------------------
resource "cohesity_policy" "weekly" {
  name               = "${var.policy_name}-weekly"
  schedule_unit      = "Weeks"
  schedule_days_of_week = ["Saturday"]
  retention_duration = 12
  retention_unit     = "Weeks"
}

# Replicating to the cloud and CDP -- shapes only; the IDs come from your own sources
# (cohesity_aws_source / cohesity_azure_source, and data.cohesity_source_object for the region / resource group nodes):
#
#   cloud_replication_targets = [{
#     type               = "AWS"                 # or "Azure" (then resource_group_id instead of region_id)
#     source_id          = cohesity_aws_source.main.id
#     region_id          = data.cohesity_source_object.region.id
#     schedule_unit      = "Runs"
#     retention_unit     = "Weeks"
#     retention_duration = 4
#     # data_lock = { duration = 4, unit = "Weeks" }   # Compliance by default -- irreversible until it expires
#   }]
#
#   cdp = { retention_unit = "Hours", retention_duration = 24 }   # keep 24 hours of continuous protection
#
# A data_lock block is also accepted on each replication_targets entry and on log_backup / cdp.

# Monthly would be:   schedule_unit = "Months", schedule_days_of_week = ["Sunday"], schedule_week_of_month = "First"
# Hourly would be:    schedule_unit = "Hours",  schedule_frequency = 4

output "daily_policy_id" {
  value = cohesity_policy.daily.id
}

output "weekly_policy_id" {
  value = cohesity_policy.weekly.id
}

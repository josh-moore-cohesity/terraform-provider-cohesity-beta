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

# Monthly would be:   schedule_unit = "Months", schedule_days_of_week = ["Sunday"], schedule_week_of_month = "First"
# Hourly would be:    schedule_unit = "Hours",  schedule_frequency = 4

output "daily_policy_id" {
  value = cohesity_policy.daily.id
}

output "weekly_policy_id" {
  value = cohesity_policy.weekly.id
}

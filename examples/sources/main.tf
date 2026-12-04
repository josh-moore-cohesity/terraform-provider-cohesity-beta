# Register / edit / unregister protection sources: an AWS account and an Azure subscription.
#
# Credentials for the provider come from the environment:
#   COHESITY_AUTH_METHOD=helios_api_key
#   COHESITY_API_KEY=...
#   COHESITY_ACCESS_CLUSTER_ID=...
#
# Cloud credentials: pass them as TF_VAR_* environment variables, not in a checked-in file:
#   export TF_VAR_aws_secret_access_key=...
#   export TF_VAR_azure_application_key=...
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

# --- AWS (IAM user) ------------------------------------------------------------
variable "register_aws" {
  type    = bool
  default = true
}

variable "aws_source_name" {
  type    = string
  default = "aws-prod"
}

variable "aws_access_key" {
  type    = string
  default = ""
}

variable "aws_secret_access_key" {
  type      = string
  sensitive = true
  default   = ""
}

variable "aws_user_arn" {
  type        = string
  default     = ""
  description = "ARN of the IAM user the access key belongs to."
}

resource "cohesity_aws_source" "prod" {
  count = var.register_aws ? 1 : 0

  name              = var.aws_source_name
  subscription_type = "kAWSCommercial"
  auth_method       = "iam_user"
  access_key        = var.aws_access_key
  secret_access_key = var.aws_secret_access_key
  user_arn          = var.aws_user_arn

  # For an IAM role instead:
  #   auth_method  = "iam_role"
  #   iam_role_arn = "arn:aws:iam::123456789012:role/CohesityRole"
}

# --- Azure subscription ---------------------------------------------------------
# Needs an Azure AD App Registration with a client secret, with access granted to the subscription.
variable "register_azure" {
  type    = bool
  default = false
}

variable "azure_subscription_id" {
  type    = string
  default = ""
}

variable "azure_application_id" {
  type    = string
  default = ""
}

variable "azure_tenant_id" {
  type    = string
  default = ""
}

variable "azure_application_key" {
  type      = string
  sensitive = true
  default   = ""
}

resource "cohesity_azure_source" "main" {
  count = var.register_azure ? 1 : 0

  subscription_id = var.azure_subscription_id
  application_id  = var.azure_application_id
  tenant_id       = var.azure_tenant_id
  application_key = var.azure_application_key
}

# Protection groups reference the source by ID:
#   aws_params = { source_id = cohesity_aws_source.prod[0].id, ... }    (cohesity_protection_group)
output "aws_source_id" {
  value = one(cohesity_aws_source.prod[*].id)
}

output "azure_source_id" {
  value = one(cohesity_azure_source.main[*].id)
}

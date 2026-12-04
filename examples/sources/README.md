# Example: protection sources (register / edit / unregister)

> Provided as-is and untested against a live cluster -- see the top-level README.
> Where each call comes from:
> - **AWS register**: the documented v2 `POST /data-protect/sources/registrations`.
> - **Edit credentials** (AWS and Azure): the v1 `PUT /backupsources/{id}` flow used by the community
>   [`updateAWSCredentials.py`](https://github.com/bseltz-cohesity/scripts/tree/master/python/updateAWSCredentials)
>   (the v2 PATCH only supports Cassandra). The Azure edit follows the same pattern but has not been checked against a real cluster.
> - **Unregister**: v1 `DELETE protectionSources/{id}`, as in the community `unregisterProtectionSource.ps1`.
> - **Azure register**: v1 `POST /backupsources`, as in the community `registerAzureSource.ps1`.

## Register

```bash
export TF_VAR_aws_secret_access_key=...     # keep secrets out of files
terraform apply \
  -var aws_access_key=AKIA... \
  -var aws_user_arn=arn:aws:iam::123456789012:user/cohesity

# Azure as well:
export TF_VAR_azure_application_key=...
terraform apply -var register_azure=true -var azure_subscription_id=... -var azure_application_id=... -var azure_tenant_id=...
```

The output `aws_source_id` / `azure_source_id` is what `cohesity_protection_group`'s `aws_params.source_id` takes.

## Edit

| Change | Result |
|---|---|
| AWS `access_key` / `secret_access_key` | **in place** (rotate keys without re-registering) |
| Azure `application_id` / `tenant_id` / `application_key` | **in place** |
| AWS `name`, `user_arn`, `auth_method`, `subscription_type`; Azure `subscription_id` | **replaced**: unregisters, then re-registers |

```bash
TF_VAR_aws_secret_access_key=NEWSECRET terraform apply -var aws_access_key=AKIANEW... -var aws_user_arn=...
```

Read the plan: "must be replaced" on a source means protection groups that use it will lose their source.

## Unregister

```bash
terraform destroy -target=cohesity_aws_source.prod
```

or set `-var register_aws=false` (drops the resource) and apply. A cluster will normally refuse to unregister a source that
protection groups still use (not verified here), so remove those groups first.

## Notes

- Secrets are never returned by the API, so Terraform keeps them (marked sensitive) in **state**: protect your state file.
- After an `import`, the secrets are unknown; the first plan will show them as an in-place update.
  `terraform import cohesity_aws_source.prod <source id>` / `cohesity_azure_source.main <source id>`.

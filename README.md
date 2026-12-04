# terraform-provider-cohesity (proof of concept)

> **Status: experimental. Not tested against a live Cohesity cluster.** This is a starting point for discussion,
> not a supported product. See [Verification status](#verification-status).

A Terraform provider for Cohesity (cluster or Helios), written in Go with the
[terraform-plugin-framework](https://developer.hashicorp.com/terraform/plugin/framework).

## Why

The previous approach was a shell script (`curl` + `jq`) wrapped in Terraform modules: a `data "external"` source
for GETs and a `terraform_data` + `local-exec` wrapper for one-time POST/PUTs. It works, but it can't give you
what a real provider does:

| Limitation of the script/module approach | With a provider |
|---|---|
| No delete on `terraform destroy` | `Delete` is part of the resource lifecycle |
| No drift detection (an object changed or removed on the cluster is invisible) | `Read` refreshes state; out-of-band changes show up in `plan` |
| "Fire once" is emulated with `triggers_replace`; response captured via a temp file | State holds the real object, with computed attributes |
| Credentials end up in `triggers_replace` (plaintext in state) | Sensitive provider attributes and env vars |
| Every module call repeats 10 auth variables | One `provider "cohesity" {}` block |
| Needs `bash`, `curl`, `jq`, `az` on the runner | A single binary; works on Windows |
| ~100 lines of HCL to merge a VM into an existing group's JSON | Update = GET, overlay managed fields, PUT |

## What's implemented

**Provider block** (every argument also settable via `COHESITY_*` env var):
`auth_method` (`password` / `cluster_api_key` / `helios_api_key`), `cluster_vip`, `username`, `password`,
`domain`, `api_key`, `helios_url`, `access_cluster_id`, `insecure`. Authentication is lazy: nothing contacts the
cluster until a resource or data source needs it, and password-auth tokens are refreshed once on a 401.

| Type | Name | Notes |
|---|---|---|
| data source | `cohesity_policy` | Look up by name; exposes `is_cloud_archive_direct` |
| data source | `cohesity_storage_domain` | Look up by name |
| data source | `cohesity_azure_vm` | Find a VM's object ID under a registered Azure source |
| resource | `cohesity_protection_group` | Azure (`kNative`) VM groups: create, read, update, delete, import |
| resource | `cohesity_azure_source` | Register an Azure subscription as a source |

```
main.go
internal/client/      HTTP client: auth, v1/v2 URL rules, error types (unit-tested)
internal/provider/    provider, resources, data sources
examples/             example configuration
```

## Try it locally

Requires Go and Terraform. No release is published yet, so use `dev_overrides`:

```powershell
go build -o terraform-provider-cohesity.exe .
go test ./...
```

`~/.terraformrc` (`%APPDATA%\terraform.rc` on Windows):

```hcl
provider_installation {
  dev_overrides { "registry.terraform.io/local/cohesity" = "/path/to/this/repo" }
  direct {}
}
```

Then, in `examples/protect-azure-vm/` (skip `terraform init` when using `dev_overrides`):

```bash
export COHESITY_AUTH_METHOD=helios_api_key
export COHESITY_API_KEY=...
export COHESITY_ACCESS_CLUSTER_ID=...
terraform plan -var azure_source_name=... -var vm_name=... -var policy_name=... -var storage_domain_name=...
```

## Verification status

- **Tested:** client unit tests (URL building, all three auth methods' headers, token refresh, 404 handling,
  large-ID precision), plus a full Terraform 1.17 cycle for `cohesity_protection_group` and the three data
  sources: create, no-op re-plan, drift detection, in-place update, out-of-band delete then recreate, destroy,
  the CloudArchiveDirect path (no `storageDomainId` sent), and preservation of fields Terraform doesn't manage.
  **This was run against a mock API, not a real cluster.** A mock only proves the provider's own logic; it
  can't catch a wrong endpoint or field name.
- **Not exercised at all:** `cohesity_azure_source`.
- **Unverified endpoints/shapes** (the field names for create/update come from public community scripts and a
  working HCL implementation; these did not):
  - `DELETE v2 data-protect/protection-groups/{id}?deleteSnapshots=`
  - `DELETE v1 protectionSources/{id}` to unregister a source
  - the response shape of `POST v1 /backupsources` (the code tries a few places for the ID, then looks the
    source up by subscription ID)

Please try the resources against a throwaway group/source first.

## Behavior to be aware of

- **The VM list is authoritative.** `cohesity_protection_group` owns the whole `azure_vm_object_ids` set; VMs
  added to the group elsewhere are removed on the next apply. (The earlier module-based approach only *added* a
  VM to an existing group.) An additive membership resource is a natural follow-up.
- Only Azure `kNative` groups are modeled. Fields Terraform doesn't manage (advanced configs, per-object
  settings) are preserved on update.
- Every `cohesity_azure_source` argument forces replacement (no known update endpoint). Rotating the
  application key will unregister and re-register the source -- read the plan first.
- There is no Key Vault integration; export `COHESITY_API_KEY` yourself (e.g. from `az keyvault secret show`).

## Roadmap / open questions for discussion

- Should this extend/contribute to the existing `cohesity/cohesity` provider on the Registry rather than live
  separately? How much of this does that provider already cover?
- AWS (EC2) protection groups; recovery as a Terraform **action** (a one-shot rather than a stateful resource)
- Additive VM-membership resource vs. authoritative group
- Ephemeral resource / write-only attribute for secrets (keeps them out of state entirely)
- Acceptance tests with `terraform-plugin-testing`, generated docs with `tfplugindocs`, signed releases
- Which resources matter most to real users? (policies, sources, views, remote clusters, ...)

> **Warning:** this code is provided on a best effort basis and is not in any way officially supported or sanctioned by Cohesity. The code is intentionally kept simple to retain value as example code. The code in this repository is provided as-is and the author accepts no liability for damages resulting from its use.

# terraform-provider-cohesity-beta (proof of concept)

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
| data source | `cohesity_aws_source` | Look up a registered AWS source by name (case-insensitive) |
| data source | `cohesity_aws_vm` | Find an EC2 instance's object ID under an AWS source; exact case-insensitive match, ambiguity is an error |
| data source | `cohesity_aws_tag` | Resolve a tag name to its ID (walks the source tree to any depth); not-found errors list the tags that exist |
| resource | `cohesity_protection_group` | Azure (`kNative`) VM groups: create, read, update, delete, import |
| resource | `cohesity_aws_protection_group` | EC2 groups: named instances and/or auto-protect by tag with AND/OR include and exclude groups; `kNative` / `kAgent` / `kSnapshotManager` |
| resource | `cohesity_azure_source` | Register an Azure subscription as a source |

```
main.go
internal/client/      HTTP client: auth, v1/v2 URL rules, error types (unit-tested)
internal/provider/    provider, resources, data sources
examples/             protect-azure-vm/, protect-aws-ec2/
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
  large-ID precision), plus full Terraform 1.17 cycles for both `cohesity_protection_group` (Azure) and
  `cohesity_aws_protection_group`, and their data sources: create, no-op re-plan, drift detection, in-place
  update, out-of-band delete then recreate, destroy, the CloudArchiveDirect path (no `storageDomainId` sent),
  and preservation of fields Terraform doesn't manage. For AWS also: nested tag lists round-trip with no diff,
  tags found 3 levels deep, tags-only groups, `protection_type` / `source_id` changes force replacement,
  `terraform import` followed by a zero-diff plan, the ambiguous-VM / ambiguous-tag / tag-not-found errors,
  and "nothing to protect" caught at plan time.
  **All of this was run against a mock API I wrote, not a real cluster.** A mock only proves the provider's own
  logic; it can't catch a wrong endpoint or field name.
- **Not exercised at all:** `cohesity_azure_source`.
- **AWS-specific caveats.** The AWS field names follow the community `protectEC2VMs.ps1` script, but the
  EC2 side was untested even in the HCL modules this was ported from. Specifically unverified: that the v2
  object search returns EC2 objects shaped like Azure's (`objectProtectionInfos[0].objectId`), how AWS tags
  appear in the `protectionSources` tree (assumed `awsProtectionSource.type == "kTag"`), and the
  `vmTagIds` / `excludeVmTagIds` shapes (taken from the VMware script). New objects are sent as `{id}` only;
  the HCL sent `{id, name}`. Check `terraform plan` output and the first create on a throwaway group.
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
- Azure groups model `kNative` only; AWS groups support all three protection types. Fields Terraform doesn't
  manage (advanced configs, per-object settings) are preserved on update. For AWS, the tag lists are authoritative
  too (the HCL module only ever appended tag groups), and VM names/tags are resolved with data sources rather than
  inside the resource. New AWS groups get the script's standard file-indexing exclusion list.
- Every `cohesity_azure_source` argument forces replacement (no known update endpoint). Rotating the
  application key will unregister and re-register the source -- read the plan first.
- There is no Key Vault integration; export `COHESITY_API_KEY` yourself (e.g. from `az keyvault secret show`).

## Roadmap / open questions for discussion

- Should this extend/contribute to the existing `cohesity/cohesity` provider on the Registry rather than live
  separately? How much of this does that provider already cover?
- Recovery as a Terraform **action** (a one-shot rather than a stateful resource)
- Additive VM-membership resource vs. authoritative group
- Ephemeral resource / write-only attribute for secrets (keeps them out of state entirely)
- Acceptance tests with `terraform-plugin-testing`, generated docs with `tfplugindocs`, signed releases
- Which resources matter most to real users? (policies, sources, views, remote clusters, ...)

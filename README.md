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
| resource | `cohesity_protection_group` | One protection group resource for every supported environment. Common settings (name, policy, storage domain, start time, SLAs, pause, indexing) plus `environment = "kAzure"` with `azure_params` (the VMs to protect; `kNative` or `kSnapshotManager`) or `environment = "kAWS"` with `aws_params` (source, protection type, named EC2 instances and/or auto-protect by tag with AND/OR include and exclude groups; `kNative`, `kAgent` and `kSnapshotManager`), or one of the other AWS workloads: `kAwsS3` (`s3_params`), `kAWSRedshift` (`redshift_params`), `kRDSSnapshotManager` / `kRDSPostgresSnapshotManager` / `kAWSMySQL` (`rds_params`). Full lifecycle (create, read/refresh, update, delete, import) |
| data source | `cohesity_external_target` | Look up an external target by name |
| resource | `cohesity_azure_source` | Register / edit credentials / unregister an Azure subscription |
| resource | `cohesity_aws_source` | Register / rotate IAM-user keys / unregister an AWS account (IAM user or IAM role) |
| resource | `cohesity_policy` | Protection policy: schedule, retention, optional WORM data lock, extended retention, archival targets, replication targets (remote clusters, and AWS / Azure cloud replication), log backups, CDP, blackout windows, data lock on replicas |
| resource | `cohesity_remote_cluster` | Register / edit / unregister a remote Cohesity cluster (e.g. a replication target) |
| data source | `cohesity_remote_cluster` | Look up an already-registered remote cluster by name |
| data source | `cohesity_source_object` | Find a node (resource group, virtual network, subnet, VPC, region, ...) in a registered Azure/AWS source's tree by name |
| **action** | `cohesity_recover_azure_vms` | One-shot recovery of Azure VMs from a snapshot (newest, or as of a time) to a new or the original location; waits and fails if the recovery fails |
| **action** | `cohesity_recover_aws_vms` | The same for EC2 instances (new region / VPC, or original location) |
| resource | `cohesity_external_target` | Archival or tiering target on AWS S3, Azure blob, Google Cloud Storage (GCS), S3-compatible object stores or Oracle object storage |

```
main.go
internal/client/      HTTP client: auth, v1/v2 URL rules, error types (unit-tested)
internal/provider/    provider, resources, data sources
examples/             protect-azure-vm/  protect-aws-ec2/  policies/  sources/  external-targets/  remote-clusters/  recovery/
```

The `policies/`, `sources/`, `external-targets/` and `remote-clusters/` examples each have their own README walking through
create -> edit -> delete, and say which edits happen in place and which replace the object. `recovery/` shows the recovery
**actions**, which are run on demand (`terraform apply -invoke=action.<type>.<name>`) and need **Terraform 1.14 or later**;
everything else works on older Terraform versions.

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
  large-ID precision), plus full Terraform 1.17 cycles for `cohesity_protection_group` with both `environment = "kAzure"` and
  `"kAWS"`, and their data sources: create, no-op re-plan, drift detection, in-place
  update, out-of-band delete then recreate, destroy, the CloudArchiveDirect path (no `storageDomainId` sent),
  and preservation of fields Terraform doesn't manage. For AWS also: nested tag lists round-trip with no diff,
  tags found 3 levels deep, tags-only groups, `protection_type` / `source_id` changes force replacement,
  `terraform import` followed by a zero-diff plan, the ambiguous-VM / ambiguous-tag / tag-not-found errors,
  and "nothing to protect" caught at plan time.
  **All of this was run against a mock API I wrote, not a real cluster.** A mock only proves the provider's own
  logic; it can't catch a wrong endpoint or field name.
- **Also tested the same way (mock API only):** the `policies/`, `sources/`, `external-targets/` and
  `remote-clusters/` examples: create, no-op re-plan, in-place edits (retention, extended retention, adding/removing
  an archive or replication target, credential rotation on sources, targets and remote clusters), forced replacement
  (rename, bucket change), a replace or unregister being refused by the mock while a policy still uses the target or
  remote cluster, out-of-band deletes recreated on the next plan, plan-time validation errors, and destroy ordering.
  External targets were exercised for AWS, Azure, Google (GCS), S3-compatible and Oracle, archival and tiering. The
  request bodies were checked against the sources below.
- **Recovery actions (mock API only):** `terraform apply -invoke=...` for both actions: snapshot selection (newest, as of a
  time, limited to a protection group, a VM with no snapshot rejected before anything is submitted), recover to a new
  location and to the original location, rename, the status polling (`Running` -> `Succeeded`, `SucceededWithWarning` with
  warnings shown, `Failed` failing the run with the cluster's messages), `wait = false`, plan-time validation (exactly one of
  new/original location, bad time, empty list), the same action triggered by a resource's `action_trigger`, and a re-apply
  not running it again. The mock checks the request body for the required fields of the published schema.
- **Where the new request bodies come from** (none were run against a real cluster):

  | Resource | Source | Confidence |
  |---|---|---|
  | `cohesity_protection_group`: the four calls | the [create](https://developers.cohesity.com/v1-cluster-7.5/reference/createprotectiongroup), [get](https://developers.cohesity.com/v1-cluster-7.5/reference/getprotectiongroupbyid), [update](https://developers.cohesity.com/v1-cluster-7.5/reference/updateprotectiongroup) and [delete](https://developers.cohesity.com/v1-cluster-7.5/reference/deleteprotectiongroup) reference pages: `POST /data-protect/protection-groups`, `GET`/`PUT`/`DELETE /data-protect/protection-groups/{id}`, `deleteSnapshots` is a documented delete query parameter | high for the endpoints and field names: the request schema on the create page (`CreateOrUpdateProtectionGroupRequest`, `AzureNativeProtectionGroupParams`, `AwsNativeProtectionGroupParams`, the agent and snapshot-manager variants) was diffed field by field against what the resource sends, see [Protection group fields against the 7.5 reference](#protection-group-fields-against-the-75-reference). Defaults (indexing exclusion list, schedule, SLAs) come from the community scripts and the original HCL modules |
  | `cohesity_policy` create / edit / delete, extended retention, archive targets | community [`policyTool.ps1`](https://github.com/bseltz-cohesity/scripts/tree/master/powershell/policyTool), field for field | high -- the script is widely used |
  | `cohesity_external_target` (AWS / Azure / Google / S3-compatible / Oracle; archival / tiering) | Cohesity's published v2 API reference for `/data-protect/external-targets` (GCP's field names also match the community `registerGCPTargets.ps1`, which uses the older v1 API) | medium -- spec only |
  | `cohesity_remote_cluster` register / edit / unregister | published v2 reference for `/remote-clusters` | medium -- spec only |
  | `cohesity_policy` `log_backup`, `cdp`, `blackout_windows`, `cloud_replication_targets`, `data_lock` on replicas | published v2 reference for `POST /data-protect/policies` (`LogBackupPolicy`, `CdpBackupPolicy`, `BlackoutWindow`, `ReplicationConfig` / `AWSTargetConfig` / `AzureTargetConfig`, `DataLockConfig`), schemas read from the spec | medium -- spec only. The reference marks Azure's `storageAccount` / `storageContainer` / `storageResourceGroup` read-only; the provider sends them if set, which is unverified. Not run against a cluster or mock |
  | `cohesity_policy` `replication_targets` | community `policyTool.ps1` (`addreplica`), field for field; the remote cluster's name is looked up for you | high for the policy body; the cluster ID/name come from the spec above |
  | `cohesity_recover_azure_vms` / `cohesity_recover_aws_vms` | published v2 reference for `POST /data-protect/recoveries`, `GET /data-protect/recoveries/{id}` and `GET /data-protect/objects/{id}/snapshots` (schema read directly from the spec) | medium -- spec only |
  | `cohesity_protection_group` S3 / Redshift / RDS (`s3_params`, `redshift_params`, `rds_params`) | the same `createprotectiongroup` page: `AwsS3ProtectionGroupParams`, `AwsRedshiftProtectionGroupParams`, `AwsRdsProtectionGroupParams`, `AwsRdsPostgresProtectionGroupParams`, `AwsMysqlProtectionGroupParams`, field names and enums read from the spec | **low-medium -- spec only, and the protection-type to params-key mapping is inferred** (the page doesn't state it). Not run against a cluster or mock; no AWS test cluster |
  | `cohesity_source_object` | `GET v1 protectionSources` tree, as the AWS tag lookup | medium-low -- node `type` names are examples and the tree contents are assumed |
  | `cohesity_aws_source` register | published v2 reference for `POST /data-protect/sources/registrations` | medium -- spec only |
  | source credential edit (AWS) | `PUT /backupsources/{id}` flow from the community `updateAWSCredentials.py` | medium-high |
  | source credential edit (Azure) | the same flow with the Azure credentials path | **low -- extrapolated** |
  | source unregister | `DELETE protectionSources/{id}`, as in the community `unregisterProtectionSource.ps1` | high |

- **AWS-specific caveats.** The AWS field names follow the community `protectEC2VMs.ps1` script, but the
  EC2 side was untested even in the HCL modules this was ported from. Specifically unverified: that the v2
  object search returns EC2 objects shaped like Azure's (`objectProtectionInfos[0].objectId`), how AWS tags
  appear in the `protectionSources` tree (assumed `awsProtectionSource.type == "kTag"`), and the
  `vmTagIds` / `excludeVmTagIds` shapes (taken from the VMware script). New objects are sent as `{id}` only;
  the HCL sent `{id, name}`. Check `terraform plan` output and the first create on a throwaway group.
- **Other unverified endpoints/shapes** (the field names for create/update come from public community scripts, a
  working HCL implementation and the published API reference; these did not):
  - the response shape of `POST v1 /backupsources` (Azure register; the code tries a few places for the ID, then
    looks the source up by subscription ID)
  - the AWS registration response: the code uses `sourceId` as the protection source ID (falling back to a lookup by
    name), and assumes it is the same ID `registrationInfo` and protection groups use
  - external targets: that `GET` omits the secret keys (the provider keeps them from state either way), that a
    `PUT` of the fetched object with the new credentials merged in is accepted, and the `azure_category` default
    (`AzureStandard`); creating a target with `Strong` encryption may also expect a key-file download that isn't automated
  - policies are read by listing `data-protect/policies` and picking the ID (as `policyTool.ps1` does), not `GET .../{id}`
  - remote clusters: that `POST /v2/remote-clusters` returns the new `clusterId` (the code falls back to a lookup by node
    address), that `GET` omits the password and encryption key (the provider keeps them from state either way), that a `PUT`
    of the fetched object with the new values merged in is accepted, and whether the cluster validates the remote
    credentials/connectivity at register time
  - recovery: that the registered source's ID is what the recovery's `source` identifier wants; that the node IDs under the
    source tree (resource groups, virtual networks, subnets, VPCs, regions, security groups, ...) are the ones `networkConfig`
    expects, and what `type` strings those nodes have (the data source's `type` examples are guesses until seen on a
    cluster -- its not-found error lists the real ones); that a snapshot's `id` is accepted as `objects[].snapshotId`; that
    recovering to the original location needs no `originalSourceConfig` (it is omitted); and the exact behaviour of
    "recover to original" over a VM that still exists
  - whether a cluster will refuse to delete a target/source/remote cluster that is still in use (the mock does for targets and
    remote clusters). A cluster does deny deleting a policy that is in use; the provider surfaces the cluster's error

Please try the resources against a throwaway group/source first.

## Protection group fields against the 7.5 reference

The request body of `cohesity_protection_group` was compared with the schemas on the
[createprotectiongroup](https://developers.cohesity.com/v1-cluster-7.5/reference/createprotectiongroup) page.

| API field (`CreateOrUpdateProtectionGroupRequest`) | Terraform |
|---|---|
| `name`, `policyId`, `environment` (the only required fields) | `name`, `policy_id`, `environment` |
| `description`, `isPaused`, `priority` (`kLow`/`kMedium`/`kHigh`), `qosPolicy` (`kBackupHDD`/`kBackupSSD`/`kTestAndDevHigh`/`kBackupAll`), `storageDomainId` | same names in snake case; enums are checked at plan time |
| `startTime` (`hour` 0-23, `minute` 0-59, `timeZone`), `sla` (`kFull`/`kIncremental`, minutes >= 1) | `start_hour`, `start_minute`, `time_zone`, `sla_full_minutes`, `sla_incremental_minutes`; ranges checked at plan time |
| `abortInBlackouts`, `pauseInBlackouts`, `advancedConfigs`, `alertPolicy`, `endTimeUsecs`, `pausedNote` | not modeled; kept as the cluster has them on update (`abortInBlackouts` and `alertPolicy` get a default on create) |
| `isActive`, `permissions`, `missingEntities` | **not sent**. They are not part of the 7.5 request schema; the community scripts send them, earlier revisions of this provider copied that |

`azureParams`: which fields each protection type accepts, and what the resource does about it:

| API field | `kNative` | `kSnapshotManager` |
|---|---|---|
| `objects[].id` | `vm_object_ids` / `initial_vm_object_ids` | same |
| `excludeObjectIds` | `exclude_object_ids` | `exclude_object_ids` |
| `indexingPolicy.enableIndexing` | `enable_indexing` | **not in the schema**; not sent, `enable_indexing` has no effect |
| `sourceId`, `sourceName` | not sent (read-only in the schema; the cluster derives them) | same |
| `vmTagIds`, `excludeVmTagIds` | not modeled | not modeled |
| `cloudPrePostScript` | not modeled | not modeled |
| `diskExclusionParams` (group and per-object), `cloudMigration`, `dataTransferInfo` | not modeled | **not in the schema** at group level; per-object `diskExclusionParams` not modeled |

`protection_type` selects the type and forces replacement. The other Azure types the API lists (`kAgent`, `kAzureSQL`,
`kAzureBlobStorage`, `kAzureCosmosDB*`, `kKubernetes`, ...) are not modeled; `kAgent` has not been checked against the schema.

`awsParams`: which fields each protection type accepts, and what the resource does about it:

| API field | `kNative` | `kAgent` | `kSnapshotManager` |
|---|---|---|---|
| `objects[].id` | `vm_object_ids` | `vm_object_ids` (**required** by the API) | `vm_object_ids` |
| `sourceId` / `sourceName` | `source_id` / looked up | same | same |
| `excludeObjectIds` | `exclude_object_ids` | `exclude_object_ids` | `exclude_object_ids` |
| `vmTagIds`, `excludeVmTagIds` | `include_tag_ids`, `exclude_tag_ids` | **not in the schema**; setting tags is a plan-time error | `include_tag_ids`, `exclude_tag_ids` |
| `indexingPolicy` | `enable_indexing` | `enable_indexing` | **not in the schema**; not sent, `enable_indexing` has no effect |
| `retentionPolicy` | `retention_policy` | n/a | n/a |
| `appConsistentSnapshot` | n/a | `app_consistent_snapshot` | n/a |
| `createAmi`, `amiCreationFrequency` | n/a | n/a | `create_ami`, `ami_creation_frequency` |
| `volumeExclusionParams`, per-object `volumeExclusionParams` | not modeled | n/a | not modeled |

This table is EC2 (`environment = "kAWS"`). The other AWS workloads are separate environments, covered in [AWS workloads: S3, Redshift and RDS](#aws-workloads-s3-redshift-and-rds); Aurora, DynamoDB, EBS volumes, DocumentDB, Neptune and Bedrock are not modeled. The default
file-indexing exclusion list sent for new `kNative`/`kAgent` groups is the community script's, not an API default.

## AWS workloads: S3, Redshift and RDS

Besides EC2, `cohesity_protection_group` protects these AWS workloads. Each is its own `environment` (the API gives them their own
top-level value, which is also `awsParams.protectionType`) with its own settings block:

| `environment` | Block | Params object under `awsParams` | Tags | Settings beyond the object list |
|---|---|---|---|---|
| `kAwsS3` | `s3_params` | `s3ProtectionTypeParams` | no | `backup_object_level_acls`, `baseline_incremental_frequency` (`Daily`/`Weekly`/`Monthly`), `inventory_report_destination`, `inventory_report_destination_prefix`, `inventory_report_frequency` (`Weekly`/`Monthly`), `skip_on_error`, `storage_class` |
| `kAWSRedshift` | `redshift_params` | `redshiftProtectionTypeParams` | `redshiftTagIds` | `bucket_auto_create`, `cloud_storage_bucket_name` |
| `kRDSSnapshotManager` | `rds_params` | `rdsProtectionTypeParams` | `rdsTagIds` | none |
| `kRDSPostgresSnapshotManager` | `rds_params` | `rdsPostgresProtectionTypeParams` | no | none |
| `kAWSMySQL` | `rds_params` | `mysqlProtectionTypeParams` | `rdsTagIds` | none |

Every block has `source_id`, `object_ids` / `initial_object_ids` (the same authoritative-or-not rules as `vm_object_ids`, see below),
`exclude_object_ids` and, where the type has tags, `include_tag_ids` / `exclude_tag_ids`. `cohesity_protection_group_member` works on
these groups too. Optional settings are *not managed* while omitted. `enable_indexing` has no effect on these groups (none has a file
indexing policy). Look the object IDs up with `data.cohesity_source_object` (`environment = "kAWS"`, `type` = the node type, e.g.
`kS3Bucket` or `kRDSInstance`); the error for a miss lists the node types and names that exist.

**Unverified, and the reason this is a first cut.** There is no AWS test cluster, so none of this has run against a cluster. The 7.5
reference lists 33 AWS protection types and 19 params objects but does **not** say which params key belongs to which protection
type, and the `environment` values were taken from the enum as written. The table above is inferred from the names. The types where
the name matches exactly are the more likely to be right (`kAwsS3`, `kAWSRedshift`, `kAWSMySQL`); the RDS snapshot-manager
mappings are less certain. Also unverified: that the object IDs from `data.cohesity_source_object` are the IDs these groups take,
and which of the per-type settings the cluster requires on create. Left out on purpose, because the key is ambiguous:
`kAwsRDSPostgres` / `kAwsRDSPostgresBackup` / `kAWSRDSPostgresDB` (logical PostgreSQL backups), `kRDSMySQLSnapshotManager`, the
Aurora, Oracle, SQL Server and MariaDB types, and Redshift Serverless. Start with one throwaway group per type, and send a
`GET /v2/data-protect/protection-groups/{id}` of a group created in the UI to settle the mapping.

## Behavior to be aware of

- **The VM list is authoritative -- unless you leave it out.** When `azure_params.vm_object_ids` (or
  `aws_params.vm_object_ids`) is set, `cohesity_protection_group` owns the whole set: VMs added to the group elsewhere are
  removed on the next apply. When it is omitted the list is *not managed* and whatever the cluster has is kept. For the
  additive case (the earlier module-based approach only *added* a VM to an existing group) use one
  `cohesity_protection_group_member` per VM: it adds just its own entry to the group's `objects` and removes just that
  entry on destroy. See [`examples/protect-vm-members`](examples/protect-vm-members/main.tf). Rules:
  - **Don't use both on one group.** A group that sets `vm_object_ids` removes members it doesn't list.
  - The cluster has no per-member endpoint, so each change is a GET and a PUT of the whole group. Members (and the group's own
    updates) of one group are serialized inside the provider, so parallel applies don't lose each other's changes; another
    tool editing the group in the same instant still can.
  - A member already in the group is adopted without a change (and removed on destroy). `terraform import` takes
    `<protection_group_id>/<object_id>`. A member removed from the group elsewhere is re-added on the next apply.
  - **A group cannot exist without a VM**, so a new group needs `vm_object_ids` or `initial_vm_object_ids` (checked at plan
    time; for AWS `include_tag_ids` also counts, except for `kAgent`). `initial_vm_object_ids` is the non-authoritative
    way to seed a group that members then fill: it is read only on create and ignored afterwards. Give both a member and the
    seed for the same VM and the member just adopts it. Set `vm_object_ids` or `initial_vm_object_ids`, not both.
  - For the same reason the cluster would refuse to remove a group's **last** object, so destroying that member leaves the
    VM in the group with a warning; it goes when the group is deleted.
- Azure groups support `kNative` and `kSnapshotManager` (`azure_params.protection_type`, default `kNative`); AWS groups support
  `kNative`, `kAgent` and `kSnapshotManager`. Each type accepts only the fields the API defines for it (see
  [Protection group fields against the 7.5 reference](#protection-group-fields-against-the-75-reference)). Azure `kAgent` and the
  database / storage / Kubernetes protection types the API also lists are not modeled; reading or importing such a group is an
  error rather than a silent rewrite. Fields Terraform doesn't manage (advanced configs, per-object and per-volume/disk
  exclusions, tags on Azure) are preserved on update.
- The optional extras (`exclude_object_ids`, `retention_policy`, `create_ami`, `ami_creation_frequency`,
  `app_consistent_snapshot`) are *not managed* while omitted. Once set, drift is detected; removing one from the
  configuration stops managing it but does not reset the value on the cluster. For AWS, the tag lists are authoritative
  too (the HCL module only ever appended tag groups), and VM names/tags are resolved with data sources rather than
  inside the resource. New AWS groups get the script's standard file-indexing exclusion list.
- Sources: credentials (AWS access/secret key; Azure application ID, tenant ID and secret) edit **in place**.
  Changing a source's name, ARN, auth method or subscription ID **replaces** it (unregister, then re-register),
  which breaks protection groups that use it -- read the plan first.
- External targets: only credentials (keys, service-account key, IAM method) and the incremental/dedup flags edit in
  place; anything else replaces the target. Cloud secrets (source and target) are kept, marked sensitive, in Terraform **state**.
- Remote clusters: all attributes edit in place; the remote user's password and the replication key are kept (sensitive) in
  state. A policy's `replication_targets` (like `archival_targets`) is authoritative. Remove a policy's replica before
  removing the registration it points at, in two applies -- a cluster won't unregister a cluster in use.
- Recovery is an **action**, not a resource: it runs only when invoked, never from a plain `plan`/`apply`, and keeps nothing in
  state. Recovering "to the original location" and powering VMs on are real operations -- try them on a throwaway VM first.
- `data_lock_*` on a policy is a Compliance (WORM) lock that nobody can shorten or remove until it expires.
- There is no Key Vault integration; export `COHESITY_API_KEY` yourself (e.g. from `az keyvault secret show`).

## Path into the official provider

This repository is a proof of concept, not a replacement for the official
[`cohesity/terraform-provider-cohesity`](https://github.com/cohesity/terraform-provider-cohesity) (published to the Terraform
Registry). Organizations that only allow official providers need the work to land there: fork it, add the resources, open a
pull request. Things worth knowing before doing that:

- **What the official provider has today:** backup policy, VMware job/source, GCP and NetApp sources, GCP external target,
  job run, notification/SMTP/SNMP/syslog settings and NGCE cluster. It has **no** Azure or AWS protection groups, sources for
  those clouds, remote clusters, replication targets, S3/Azure/other external targets or recovery. This repository covers those.
- **The framework differs.** The official provider is built on `terraform-plugin-sdk/v2`; this one is on
  `terraform-plugin-framework`. Either port the resources to SDKv2, or serve both from one provider with
  [`terraform-plugin-mux`](https://developer.hashicorp.com/terraform/plugin/mux) and write new resources in the framework.
  Terraform **actions** (the recovery actions here) are only available in the framework.
- **Contributions:** their [CONTRIBUTING.md](https://github.com/cohesity/terraform-provider-cohesity/blob/master/CONTRIBUTING.md)
  asks for an issue with a proposal before a major feature, then a pull request.
- **Resource shape.** The cluster API is organized by object type with create / get / update / delete for each, and the resources
  here follow that: there is a single `cohesity_protection_group` whose `environment` attribute selects the matching nested
  settings (`azure_params` or `aws_params`), mirroring the API's one protection-group object with per-environment params.
  Supporting another environment means adding another nested block, not another resource. (An earlier revision of this
  repository had a separate `cohesity_aws_protection_group`; it was merged into this one, and Azure's `azure_vm_object_ids`
  moved to `azure_params.vm_object_ids`.)
- **Docs and tests.** The official repository generates docs from the schema (`tfplugindocs`) and has acceptance tests; this one
  has neither yet, only the mock-based runs described above.

## Roadmap / open questions for discussion

- How to get this into the official provider: fork + pull request, with a mux or an SDKv2 port (see above)
- More actions: run a protection group now, recover files/folders and databases, cancel a recovery
- `cohesity_protection_group_member` (additive) is in; open: should the group refuse a `vm_object_ids` that conflicts with members
  (needs a read of every member at plan time), and per-member settings (disk / volume exclusions)?
- Ephemeral resource / write-only attribute for secrets (keeps them out of state entirely)
- Acceptance tests with `terraform-plugin-testing`, generated docs with `tfplugindocs`, signed releases
- Policy features not modeled yet: cascaded replication, extended retention per target, rpaas / cloud-spin / tiering targets, `storageArraySnapshot` and `bmr` backups, `runTimeouts`, `rpoPolicySettings`, data lock on archival targets and the `Administrative` mode on the base retention
- More AWS workloads: Aurora, DynamoDB, EBS volumes, DocumentDB, Neptune, Bedrock, the other RDS engines (Oracle, SQL Server, MariaDB, logical PostgreSQL backups) and Redshift Serverless; and confirming the S3 / Redshift / RDS mappings against a real cluster
- More external-target types (IBM Cloud Object Storage, NAS, tape); more source types (vCenter, physical, ...)
- Which resources matter most to real users? (views, storage domains, ...)

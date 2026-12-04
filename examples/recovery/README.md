# Example: recovering VMs with Terraform actions (Azure VMs and EC2 instances)

> Provided as-is and untested against a live cluster -- see the top-level README. The request bodies follow Cohesity's
> published v2 API reference: `POST /data-protect/recoveries` (`CreateRecoveryRequest` -> `azureParams` / `awsParams` ->
> `recoverVmParams`), `GET /data-protect/recoveries/{id}` for status and `GET /data-protect/objects/{id}/snapshots` to find
> the snapshot. **Which snapshot, where it lands and whether it powers on are real operations on your environment -- try it
> on a throwaway VM first.**

## Why an action and not a resource

A recovery is something you *do*, once, on purpose. A resource would claim to manage a long-lived object (what would
`plan` show? what does `destroy` undo?) and would be one careless re-apply away from restoring production VMs again.
A Terraform **action** (Terraform **1.14 or later**) runs only when invoked, shows progress while it runs, fails the
run if the recovery fails, and leaves nothing in state. A plain `terraform plan` / `apply` never runs it.

| Action | Recovers |
|---|---|
| `cohesity_recover_azure_vms` | Azure VMs (`RecoverVMs`) |
| `cohesity_recover_aws_vms` | EC2 instances (`RecoverVMs`) |

## Run it

```bash
terraform apply -invoke=action.cohesity_recover_azure_vms.restore \
  -var azure_source_name=my-azure -var 'azure_vm_names=["web01","web02"]' \
  -var azure_new_resource_group=rg-dr -var azure_new_vnet=vnet-dr -var azure_new_subnet=snet-dr
```

(PowerShell: quote the flag, `"-invoke=action.cohesity_recover_azure_vms.restore"`.) `terraform plan -invoke=...` shows
what would run without running it. You'll see, as it goes:

```
object 1001: recovering snapshot 1:1001:3 (taken 2026-03-01T00:00:00Z)
recovery "tf-recover-azure" started (id 1:5:1, status Accepted)
recovery 1:5:1: Running
recovery 1:5:1: Succeeded
```

The action waits for the recovery and **fails the run** if the cluster reports `Failed`, `Canceled`, `Missed` or `Skipped`
(with the cluster's error messages); `SucceededWithWarning` passes and prints the warnings. Set `wait = false` to return as
soon as the cluster accepts the request, or `timeout_minutes` (default 60) to bound the wait -- the recovery itself keeps
running on the cluster if the timeout expires.

### From a pipeline, or after something else happens

An action can also be attached to a resource and run on its lifecycle events, e.g. a DR drill that runs when a drill resource
is created:

```hcl
resource "terraform_data" "drill" {
  lifecycle {
    action_trigger {
      events  = [after_create]
      actions = [action.cohesity_recover_azure_vms.restore]
    }
  }
}
```

`terraform apply -invoke=...` is the right default; it can't be triggered by accident.

## Choosing the snapshot

By default each VM is recovered from its **newest** snapshot. To recover as of a time, set `snapshot_time` (RFC 3339): each
VM uses its newest snapshot taken **at or before** that time, and the action fails (before anything is submitted) if a VM has
none. `protection_group_id` limits the choice to one protection group's snapshots.

## Where it goes

Exactly one of these is required (checked at plan time):

- `new_location = { ... }` -- a different resource group / network (Azure) or region / VPC (AWS). The IDs are node IDs in the
  registered source's tree; `data "cohesity_source_object"` finds each by name:

  ```hcl
  data "cohesity_source_object" "rg" {
    environment = "kAzure"
    source_name = "my-azure"
    name        = "rg-dr"
    type        = "kResourceGroup"   # optional: needed if several nodes share the name
  }
  ```

  If the name isn't found, the error lists the node types the source has; if several nodes match, it lists them.
- `recover_to_original_location = true` -- back to where the VMs were protected from. **That targets the live environment**;
  use `rename_prefix` / `rename_suffix` if the originals still exist.

Other settings: `power_on` (default true), `continue_on_error` (default false), `rename_prefix`, `rename_suffix`, and for AWS
`custom_tags`.

## Notes

- Needs Terraform 1.14+. The provider block and credentials are the same as for every other resource.
- The IDs for `vm_object_ids` come from `data.cohesity_azure_vm` / `data.cohesity_aws_vm` (their `object_id`).
- Nothing about a recovery is stored in state. To see what ran, use Cohesity's Recoveries page; the task ID is printed above.
- Only VM recovery is implemented. Files/folders, databases and other recovery types exist in the API but aren't modeled.

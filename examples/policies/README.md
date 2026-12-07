# Example: protection policies (create / edit / delete)

> Provided as-is and untested against a live cluster -- see the top-level README. The policy request bodies follow the
> community [`policyTool.ps1`](https://github.com/bseltz-cohesity/scripts/tree/master/powershell/policyTool), which is
> widely used against real clusters.

Credentials come from `COHESITY_*` environment variables (see the top-level README).

## Create

```bash
terraform plan      # read it: two policies "will be created"
terraform apply
```

## Edit

Everything on `cohesity_policy` edits **in place** (a GET, overlay, PUT of the policy). Try:

```bash
terraform apply -var retention_days=45     # base retention 30 -> 45 days
terraform plan                              # clean again: no diff
```

Other edits: add/remove entries in `extended_retention` or `archival_targets`, change `schedule_unit`, change `retries`.
Settings the resource doesn't model are left untouched on the cluster. `log_backup`, `cdp`, `blackout_windows` and
`cloud_replication_targets` follow an "adopt" rule: while you have never set them, whatever the cluster has is kept; once
set, they are authoritative, and removing the attribute from the configuration removes the setting from the policy.

To replicate to another cluster, register it first with `cohesity_remote_cluster` and add a `replication_targets` entry
(see [`../remote-clusters`](../remote-clusters)).

To archive to an external target, create one first (see [`../external-targets`](../external-targets)), then:

```bash
terraform apply -var archive_target_name=my-s3-archive
```

If someone edits or deletes a policy in the UI, `terraform plan` shows the drift (or a re-create).

## Delete

```bash
terraform destroy                                  # removes both policies
terraform destroy -target=cohesity_policy.weekly   # or just one
```

or delete the `resource` block and `terraform apply`. A cluster **denies** deleting a policy that is in use, so
detach or destroy the protection groups that use it first (Terraform orders this for you when the group references the
policy, e.g. via `policy_id = cohesity_policy.daily.id`); otherwise the delete fails with the cluster's error.

## Notes

- `data_lock_*` is a **Compliance** (WORM) lock: irreversible until it expires. It's commented out on purpose.
- Archive targets are matched by ID; the target's name (which the API also wants) is looked up for you.
- Adopt an existing policy: `terraform import cohesity_policy.daily <policy id>`, then write the matching config.

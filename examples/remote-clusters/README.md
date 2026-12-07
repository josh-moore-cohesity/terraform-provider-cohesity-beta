# Example: remote clusters (register / edit / unregister) and replicating to them

> Provided as-is and untested against a live cluster -- see the top-level README. The remote-cluster request bodies follow
> Cohesity's published v2 API reference for `/remote-clusters` (RegisterRemoteCluster, GetRemoteClusters, UpdateRemoteCluster,
> DeleteRemoteCluster). The policy side (`remoteTargetPolicy.replicationTargets`, `targetType: "RemoteCluster"`) follows the
> community [`policyTool.ps1`](https://github.com/bseltz-cohesity/scripts/tree/master/powershell/policyTool), which is widely used.

A policy can only replicate to a cluster that is **registered** with the source cluster. This example does both: it registers
the remote cluster (`cohesity_remote_cluster`) and creates a policy whose `replication_targets` point at it.

Registration is one-directional: it lets *this* cluster send to the remote one. To replicate in both directions (or to
fail back after a DR event), run the same configuration against the other cluster too.

## Register

```bash
export TF_VAR_remote_password=...          # the remote cluster user's password
export TF_VAR_replication_key=...          # optional: replication encryption key (must match on both clusters)
terraform apply -var 'remote_addresses=["10.0.0.5","10.0.0.6"]' -var remote_username=admin
```

`remote_addresses` are the remote cluster's VIPs or node IPs -- hostnames are not supported. The output
`remote_cluster_id` is what `cohesity_policy.replication_targets[*].cluster_id` takes; `remote_cluster_name` is the name the
remote cluster reports for itself.

Already registered (by hand or elsewhere)? Look it up instead of managing it:

```hcl
data "cohesity_remote_cluster" "existing" { name = "dr-cluster" }
# cluster_id = data.cohesity_remote_cluster.existing.id
```

or adopt it: `terraform import cohesity_remote_cluster.dr <cluster id>` (the password then shows up as an in-place update).

## Edit

Every attribute of `cohesity_remote_cluster` edits **in place** (a GET, overlay, PUT of the registration):

| Change | Result |
|---|---|
| `node_addresses`, `username`, `password` | in place (e.g. rotate the password) |
| `purpose`, `description`, `network_interface`, `tls_enabled` | in place |
| `compression_enabled`, `encryption_key`, `all_endpoints_reachable`, `storage_domain_pairs` | in place |

```bash
TF_VAR_remote_password=NEWPASSWORD terraform apply -var 'remote_addresses=["10.0.0.5"]'
```

Replication policies edit in place too: add, change or remove entries in `replication_targets` (schedule, retention,
`copy_on_run_success`). Several entries may point at the same cluster, e.g. every run for 30 days *and* weekly for 6 months.

## Unregister

```bash
terraform destroy      # policy first, then the remote cluster
```

A cluster will not unregister a remote cluster that a policy still replicates to (the test mock enforces this; it is not verified
against a real cluster). In a `destroy`, Terraform orders this for you because the policy references the registration. If instead you
just delete the `cohesity_remote_cluster` block while the policy still has `replication_targets` pointing at it, fix the policy
first -- do it in two applies: (1) remove the `replication_targets` entry, apply; (2) remove the `cohesity_remote_cluster`, apply.
Unregistering also stops replication of data already sent; check Cohesity's documentation for what happens to existing replicas.

## Notes

- The remote cluster's `password` and `encryption_key` are never returned by the API, so Terraform keeps them (marked sensitive)
  in **state**: protect your state file.
- `replication_targets` is authoritative: replication targets added to the policy elsewhere are removed on the next apply
  (like `archival_targets`). `replication_targets` covers `RemoteCluster` replicas only; AWS / Azure replicas are `cloud_replication_targets` on the policy.
- Replication schedule units are `Runs`, `Days`, `Weeks`, `Months` or `Years` (not `Minutes`). Data lock on a replica isn't modeled.
- `storage_domain_pairs` (optional) names which local storage domain replicates into which remote one; look the IDs up on each cluster.

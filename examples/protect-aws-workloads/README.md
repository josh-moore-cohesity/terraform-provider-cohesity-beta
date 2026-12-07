# Protect S3 buckets and RDS databases

Shows `environment = "kAwsS3"` (`s3_params`) and `environment = "kRDSSnapshotManager"` (`rds_params`). Redshift
(`kAWSRedshift`, `redshift_params`) and the other RDS types (`kRDSPostgresSnapshotManager`, `kAWSMySQL`) work the same way.

**Unverified.** This was written from the 7.5 API reference and has not run against a cluster (there is no AWS test cluster). The
mapping of protection type to the params object is inferred, so apply it to a throwaway group first and compare with a group made
in the UI (`GET /v2/data-protect/protection-groups/{id}`). See "AWS workloads: S3, Redshift and RDS" in the top-level README.

```
terraform init
terraform plan -var aws_source_name=my-aws -var policy_name=Bronze -var storage_domain_name=DefaultStorageDomain -var bucket_name=my-bucket
```

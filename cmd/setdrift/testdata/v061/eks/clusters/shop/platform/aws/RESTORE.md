# Restoring shop: AWS steps

For a new cluster on AWS too, these are the AWS side of the restore that applies to any cluster on AWS: volumes copied from EBS snapshots, secrets in AWS's secret managers, and the AWS resources the manifests name. RESTORE.md in the cluster's directory
says when to follow these; on another platform, skip them. Commands run from
the cluster's directory (clusters/shop), like RESTORE.md's. Set these first:

```sh
SRC=fake   # kubeconfig context of shop
DST=<target-context>   # kubeconfig context of the new cluster
REGION='<region>'
```

This cluster needs no steps here.

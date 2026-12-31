# Restoring shop: GKE steps

For a new cluster on GKE too, these are the GKE settings that are not Kubernetes objects: the cluster's settings, add-ons, and the IAM service accounts that ServiceAccounts act as (workload identity). RESTORE.md in the cluster's directory
says when to follow these; on another platform, skip them. Commands run from
the cluster's directory (clusters/shop), like RESTORE.md's. Set these first:

```sh
SRC=fake   # kubeconfig context of shop
DST=<target-context>   # kubeconfig context of the new cluster
DST_CLUSTER=<target-gke-cluster-name>
DST_LOCATION=<target-region-or-zone>
DST_PROJECT=<target-project-id>
```


## 1. Cluster settings outside Kubernetes

Networking, add-ons and node pools are GKE settings, not Kubernetes objects.
Export with `--cloud` to have them listed here, or show them on the source:

```sh
gcloud container clusters describe shop --location <source-location>
```


## 2. Workload identity

These service accounts act as a Google service account: shop/orders. Export with
`--cloud` to have who may act as each, and their roles, listed here, or see
them on the source with `gcloud iam service-accounts get-iam-policy`.

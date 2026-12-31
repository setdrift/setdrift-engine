# Restoring shop: AKS steps

For a new cluster on AKS too, these are the AKS settings that are not Kubernetes objects: the cluster's settings, add-ons, and the managed identities ServiceAccounts use (workload identity). RESTORE.md in the cluster's directory
says when to follow these; on another platform, skip them. Commands run from
the cluster's directory (clusters/shop), like RESTORE.md's. Set these first:

```sh
SRC=fake   # kubeconfig context of shop
DST=<target-context>   # kubeconfig context of the new cluster
DST_CLUSTER=<target-aks-cluster-name>
DST_RG=<target-resource-group>
```


## 1. Cluster settings outside Kubernetes

Networking, add-ons and node pools are AKS settings, not Kubernetes objects.
Export with `--cloud` to have them listed here, or show them on the source:

```sh
az aks show -g <source-resource-group> -n shop
```


## 2. Workload identity

These service accounts use a managed identity: shop/orders. Export with `--cloud`
to have each identity's federated credential and roles listed here, or list
them on the source with `az identity federated-credential list`.

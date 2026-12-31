# The AKS set

The source cluster ran on AKS (eastus), high confidence. This directory is the
export for a cluster on the same platform: kustomization.yaml includes the
generic set (the cluster's directory, which applies to any cluster). This export
has no objects that only this platform serves, so the two are the same.

On AKS, point Argo CD or Flux at this directory, or apply it:

    kubectl apply --server-side -k platform/azure/aks

Anywhere else, use the cluster's directory.

How SetDrift identified the platform: API server on this machine (127.0.0.1);
node provider IDs azure://; node label kubernetes.azure.com/agentpool; node
label kubernetes.azure.com/cluster; node label kubernetes.azure.com/role.

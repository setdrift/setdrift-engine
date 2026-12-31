# The kind set

The source cluster ran on kind, high confidence. This directory is the export
for a cluster on the same platform: kustomization.yaml includes the generic set
(the cluster's directory, which applies to any cluster). This export has no
objects that only this platform serves, so the two are the same.

On kind, point Argo CD or Flux at this directory, or apply it:

    kubectl apply --server-side -k platform/local/kind

Anywhere else, use the cluster's directory.

How SetDrift identified the platform: API server on this machine (127.0.0.1);
context name kind-sd-g3-clean (kind's format); node provider IDs kind://;
objects written by field manager kubeadm; ConfigMap kube-system/kubeadm-config
(built with kubeadm); DaemonSet kube-system/kindnet; RBAC named kubeadm:
(kubeadm's bootstrap roles).

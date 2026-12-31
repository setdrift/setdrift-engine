# The EKS set

The source cluster ran on EKS (us-east-1), high confidence. This directory is
the export for a cluster on the same platform: kustomization.yaml includes the
generic set (the cluster's directory, which applies to any cluster). This export
has no objects that only this platform serves, so the two are the same.

On EKS, point Argo CD or Flux at this directory, or apply it:

    kubectl apply --server-side -k platform/aws/eks

Anywhere else, use the cluster's directory.

RESTORE.md here and in platform/aws/ has the steps for restoring onto EKS that
are not Kubernetes objects; the cluster's RESTORE.md says when.

How SetDrift identified the platform: API server on this machine (127.0.0.1);
node provider IDs aws://; node label eks.amazonaws.com/nodegroup; node label
eks.amazonaws.com/nodegroup-image.

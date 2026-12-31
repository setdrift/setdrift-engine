# shop

Exported by SetDrift. kustomization.yaml includes everything that can be
applied: CRDs first, then cluster-scoped resources, then each namespace.
redacted/ and external-secrets/ are not included; see their READMEs.

## What SetDrift found

**Applied by hand: 5 resources.** No GitOps tool, Helm or operator manages
these, so this export is the only record of them. Adopt them into Git (export
with `--unmanaged-only` to write just these):

| Namespace | Resources |
|---|---|
| (cluster-scoped) | Namespace shop; StorageClass fast |
| shop | ConfigMap app; Deployment orders; ServiceAccount orders |

**Bound to one region or account: 1 value.** They work here and break in another
region, account or cloud. RESTORE.md lists where each one is:

- `arn:aws:iam::000000000000:role/shop-orders`: AWS ARN (iam), bound to account 000000000000

## Applying to a new cluster

RESTORE.md is the full checklist: secrets to fill in, volumes to copy,
controllers to install first, and what lives outside Kubernetes. In short:

Point Argo CD or Flux at this directory, or:

    kubectl apply --server-side -k .

## Cluster profile

cluster_profile/README.md describes the cluster as infrastructure: its cloud,
networks (pod, service and node ranges, VPC, subnets), DNS, storage and system
components, each with where it was found. Start there to recreate the cluster on
another platform or cloud.

## The platform/aws/eks set

This directory is generic: it applies to any Kubernetes cluster. The source ran
on EKS (us-east-1), high confidence. For a cluster on the same platform,
platform/aws/eks/ is the same export plus what only that platform serves (see
its README), and RESTORE.md says which of its steps are for that platform.

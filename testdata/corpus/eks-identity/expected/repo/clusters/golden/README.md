# golden

Exported by SetDrift. kustomization.yaml includes everything that can be
applied: CRDs first, then cluster-scoped resources, then each namespace.
redacted/ and external-secrets/ are not included; see their READMEs.

## What SetDrift found

**Applied by hand: 4 resources.** No GitOps tool, Helm or operator manages
these, so this export is the only record of them. Adopt them into Git (export
with `--unmanaged-only` to write just these):

| Namespace | Resources |
|---|---|
| shop | Pod debug, reports, worker; ServiceAccount reports |

**Bound to one region or account: 1 value.** They work here and break in another
region, account or cloud. RESTORE.md lists where each one is:

- `arn:aws:iam::111122223333:role/shop-reports`: AWS ARN (iam), bound to account 111122223333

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

# golden

Exported by SetDrift. kustomization.yaml includes everything that can be
applied: CRDs first, then cluster-scoped resources, then each namespace.
redacted/ and external-secrets/ are not included; see their READMEs.

## What SetDrift found

**Applied by hand: 18 resources.** No GitOps tool, Helm or operator manages
these, so this export is the only record of them. Adopt them into Git (export
with `--unmanaged-only` to write just these):

| Namespace | Resources |
|---|---|
| (cluster-scoped) | Namespace apps, argocd, flux-system, team-a |
| apps | ConfigMap billing, kept, legacy, manual, old-queue, payments-backup, static |
| argocd | Application billing, payments |
| flux-system | GitRepository flux-system; HelmRelease redis; HelmRepository bitnami; Kustomization apps |
| team-a | Application web |

**Warnings:**

- ConfigMap apps/kept: carries the markers of Helm release apps/old, which is not in the cluster; it was probably deleted without deleting this object, so no tool manages it now (MANAGER_NOT_FOUND)
- ConfigMap apps/legacy: carries the markers of Argo CD Application retired, which is not in the cluster; it was probably deleted without deleting this object, so no tool manages it now (MANAGER_NOT_FOUND)
- ConfigMap apps/old-queue: carries the markers of Flux Kustomization flux-system/retired, which is not in the cluster; it was probably deleted without deleting this object, so no tool manages it now (MANAGER_NOT_FOUND)
- ConfigMap apps/payments-backup: the argocd.argoproj.io/tracking-id annotation "payments:/ConfigMap:apps/payments" names another object, so Argo CD does not manage this one; it was probably copied from that object (ARGOCD_TRACKING_ID_MISMATCH)

## Applying to a new cluster

RESTORE.md is the full checklist: secrets to fill in, volumes to copy,
controllers to install first, and what lives outside Kubernetes. In short:

Point Argo CD or Flux at this directory, or:

    kubectl apply --server-side -k .

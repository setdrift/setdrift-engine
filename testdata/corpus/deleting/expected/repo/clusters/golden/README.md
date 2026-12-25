# golden

Exported by SetDrift. kustomization.yaml includes everything that can be
applied: CRDs first, then cluster-scoped resources, then each namespace.
redacted/ and external-secrets/ are not included; see their READMEs.

## What SetDrift found

**Applied by hand: 2 resources.** No GitOps tool, Helm or operator manages
these, so this export is the only record of them. Adopt them into Git (export
with `--unmanaged-only` to write just these):

| Namespace | Resources |
|---|---|
| (cluster-scoped) | Namespace app |
| app | ConfigMap settings |

**Cleanup suggestions** (SetDrift doesn't change the cluster):

- ConfigMap old-team/stuck: stuck in deletion for 6 hours, waiting on finalizer example.com/cleanup; the controller that added it must be running to remove it
- Namespace old-team: stuck in deletion for 3 days, waiting on finalizer example.com/cleanup; the controller that added it must be running to remove it

## Applying to a new cluster

RESTORE.md is the full checklist: secrets to fill in, volumes to copy,
controllers to install first, and what lives outside Kubernetes. In short:

Point Argo CD or Flux at this directory, or:

    kubectl apply --server-side -k .

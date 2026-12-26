# golden

Exported by SetDrift. kustomization.yaml includes everything that can be
applied: CRDs first, then cluster-scoped resources, then each namespace.
redacted/ and external-secrets/ are not included; see their READMEs.

## What SetDrift found

**Applied by hand: 5 resources.** No GitOps tool, Helm or operator manages
these, so this export is the only record of them. Adopt them into Git (export
with `--unmanaged-only` to write just these):

| Namespace | Resources |
|---|---|
| batch | CronJob nightly; Deployment api; Job backfill, reindex; Pod toolbox |

**Hooks left out.** Helm and Argo CD hooks that run (Jobs, Pods and Workflows)
aren't written, since applying them would run them again. The chart or app that
owns them creates them on each install or sync.

- 2 Helm or Argo CD hooks (Pods, Jobs and Workflows) in namespace "batch" were not exported

**Cleanup suggestions** (SetDrift doesn't change the cluster):

- 5 terminated Pods in namespace "batch" (3 Succeeded, 2 Failed) are kept in the cluster: 1 kept by CronJob history limits (see CRONJOB_HISTORY_LIMIT); 1 kept by finished Jobs with no ttlSecondsAfterFinished (see JOBS_WITHOUT_TTL); 2 with no owner, which only deleting them removes; 1 from ReplicaSets, StatefulSets or DaemonSets (evicted or shut down), which the Pod garbage collector only removes once the cluster has 12,500 terminated Pods; delete them by hand
- 2 Jobs in namespace "batch" have no ttlSecondsAfterFinished and are kept after finishing until deleted by hand: backfill, migrate-v12
- CronJob batch/nightly: keeps 10 successful and 1 failed Jobs, and their Pods (defaults are 3 and 1)

## Applying to a new cluster

RESTORE.md is the full checklist: secrets to fill in, volumes to copy,
controllers to install first, and what lives outside Kubernetes. In short:

Point Argo CD or Flux at this directory, or:

    kubectl apply --server-side -k .

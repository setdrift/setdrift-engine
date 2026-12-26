# Backup

Each cloud's backup service keeps its plans, vaults and backups in the cloud, so none of it moves with the cluster's objects, and a new cluster isn't backed up until its own cloud's service is set up. This page says what SetDrift does with each when it exports, compares and translates a cluster.

## On each cloud

What each backup service becomes on the other clouds, as `translate` names it.

| On the source | On EKS | On AKS | On GKE |
|---|---|---|---|
| Backup for GKE | AWS Backup for EKS, which backs up the cluster's Kubernetes state and its EBS, EFS and S3 persistent volumes | Azure Backup for AKS, with its backup extension in `dataprotection-microsoft` | |
| Azure Backup for AKS | AWS Backup for EKS | | Backup for GKE |
| AWS Backup for EKS | | Azure Backup for AKS | Backup for GKE |
| Velero | AWS Backup for EKS, or Velero run yourself | Azure Backup for AKS, whose backup extension runs Velero. Velero run yourself works too, but Azure advises against running it beside the backup extension, which installs Velero's definitions too | Backup for GKE, or Velero run yourself |

## What export does

| In the cluster | What export does |
|---|---|
| Backup for GKE's `ProtectedApplication` | Keeps it |
| Velero's own objects, like `Schedule` and `BackupStorageLocation` | Keeps them |
| The finalizers Velero adds itself | Strips them, since Velero adds them again on a cluster it runs on, see [How it works](../how-it-works.md) |
| Azure Backup's extension in `dataprotection-microsoft`, and the Velero definitions it installs | Leaves out what only AKS's cluster extension manager wrote, as AKS's own |

## What the profile and diff show

The cluster profile lists the backup service it finds as a component, `backup-for-gke` from a `ProtectedApplication` or the `gkebackup.gke.io` definitions its agent installs, and `velero` from `velero/velero`'s image. It doesn't list Azure Backup for AKS yet. AWS Backup reaches the cluster through access entries and runs nothing in it, so no snapshot shows it.

Across clouds, [`diff`](../commands/diff.md#features-across-clouds) pairs each service with its counterparts, so Velero on one side and Backup for GKE on the other is a pair and not a difference. Since a snapshot doesn't always show AWS Backup or Azure Backup, a cluster with Backup for GKE compared with an EKS or AKS cluster that shows neither is listed and not counted. Here the shop on GKE protects its `web` Deployment with a `ProtectedApplication`.

```
Counterpart not confirmed (1), shown, not counted:
  backup-for-gke (Backup for GKE), in gke-prod, none in eks-prod (eks)
      equivalent on eks: AWS Backup for EKS, which backs up the cluster's Kubernetes state and its EBS, EFS and S3 persistent volumes
      doesn't carry over: ProtectedApplication is GKE's own and nothing on EKS serves it
      doesn't carry over: Backup plans and their backups are Google Cloud resources and don't move. AWS Backup's plans and vaults are set up anew, and it reaches the cluster through access entries, so the cluster's authentication mode is `API` or `API_AND_CONFIG_MAP`
      not counted: a snapshot doesn't always show its counterpart, so it can't tell eks-prod doesn't run one
```

## What translate tells you

Translated, the same export's README gets a note in "Before you apply".

| Translated for | The README's note |
|---|---|
| AKS | The export uses Backup for GKE (ProtectedApplication). On AKS the equivalent is Azure Backup for AKS, with its backup extension in `dataprotection-microsoft`. ProtectedApplication is GKE's own and AKS doesn't serve it. Azure Backup picks what to back up by namespaces, labels and API groups in the backup's configuration. Backup plans and their backups are Google Cloud resources and don't move. Azure Backup's policies and vaults are set up anew. |
| EKS | The export uses Backup for GKE (ProtectedApplication). On EKS the equivalent is AWS Backup for EKS, which backs up the cluster's Kubernetes state and its EBS, EFS and S3 persistent volumes. ProtectedApplication is GKE's own and nothing on EKS serves it. Backup plans and their backups are Google Cloud resources and don't move. AWS Backup's plans and vaults are set up anew, and it reaches the cluster through access entries, so the cluster's authentication mode is `API` or `API_AND_CONFIG_MAP`. |

The `ProtectedApplication` is GKE's own API, so it's a decision in `translate-decisions.yaml`, `keep-source` or `leave-out`. Velero's objects are translated like any other object.

## What doesn't carry over

| From | To | What doesn't carry over |
|---|---|---|
| Any cloud's service | Another cloud | The plans, vaults, policies and the backups themselves are the cloud's resources and don't move. The target's are set up anew |
| Backup for GKE | AKS | `ProtectedApplication`. Azure Backup picks what to back up by namespaces, labels and API groups in the backup's configuration |
| Backup for GKE | EKS | `ProtectedApplication`, which nothing on EKS serves |
| Any | AWS Backup for EKS | AWS Backup reaches the cluster through access entries, so the cluster's authentication mode is `API` or `API_AND_CONFIG_MAP` |

These come from each cloud's docs, read on 2026-12-25 and cited in SetDrift's feature table, `pkg/capability/features.yaml`.

## Not covered yet

Restoring a backup from one cloud on another. SetDrift says what replaces the service, not how to move the data. For volume data, see the export's [storage](../output.md#storage) steps in RESTORE.md.

## Permissions

None beyond what export reads in the cluster, see [Kubernetes permissions](../permissions/kubernetes.md). `export --cloud` doesn't read a backup service's plans or vaults, so the cluster's own objects are what SetDrift sees.

## See also

- [Cloud features](index.md), the three parts of a feature
- [Failover readiness](../use-case-guides/failover-readiness.md)
- [GitOps](gitops.md)

# Node autoscaling

Karpenter's AWS install launches EC2 instances, so on another cloud its controller and its `EC2NodeClass` can't launch a node, and the cloud's own node provisioning has to take its place. This page says what SetDrift does with Karpenter when it exports and translates a cluster on EKS for AKS or GKE.

## On each cloud

| Cloud | What launches nodes for pending Pods | How it's turned on |
|---|---|---|
| EKS | Karpenter, installed yourself, or EKS Auto Mode, which runs it for you | Karpenter's Helm chart, or Auto Mode on the cluster |
| AKS | Node auto-provisioning, AKS's managed Karpenter | `az aks create` or `az aks update` with `--node-provisioning-mode Auto` |
| GKE | Node auto-provisioning | `gcloud container clusters update '<cluster>' --enable-autoprovisioning`, with CPU and memory limits |

## What export does

| In the cluster | What export does |
|---|---|
| Karpenter's controller, its `EC2NodeClass`es and `NodePool`s | Keeps them |
| What only EKS's own field managers wrote, like Auto Mode's | Leaves it out, as EKS's |

Karpenter's own API, `karpenter.sh`, is the same on EKS and AKS, so a `NodePool` names either cloud. Its node class says which, an `EC2NodeClass` on EKS and an `AKSNodeClass` on AKS.

## What translate does

When the export has Karpenter's AWS provider, an `EC2NodeClass`, its CRD or the `public.ecr.aws/karpenter/controller` image, and the target is AKS or GKE, the `node-provisioner` decision says what replaces it. The whole install is left out either way. [Node provisioning](../commands/translate.md#node-provisioning) has the options.

| Option | What it does |
|---|---|
| `equivalent`, the default | Says how to turn on the target's node auto-provisioning in the README. On AKS, the `az aks create` command in RESTORE.md gets `--node-provisioning-mode Auto` |
| `leave-out` | Leaves Karpenter out, for a target that scales its nodes another way |

With `equivalent`, the README's "Before you apply" says this for the shop's `general` NodePool.

| Translated for | The README's note |
|---|---|
| AKS | Karpenter's AWS install is left out (equivalent), so nothing on AKS launches nodes for pending Pods. Its NodePool was general. AKS's equivalent is node auto-provisioning, AKS's managed Karpenter. RESTORE.md's `az aks create` command turns it on with `--node-provisioning-mode Auto`, or on an existing cluster run `az aks update --resource-group '<resource group>' --name '<cluster>' --node-provisioning-mode Auto`. Write each NodePool again for it, with an AKSNodeClass in place of its EC2NodeClass |
| GKE | Karpenter's AWS install is left out (equivalent), so nothing on GKE launches nodes for pending Pods. Its NodePool was general. GKE's equivalent is node auto-provisioning. Turn it on with `gcloud container clusters update '<cluster>' --enable-autoprovisioning --max-cpu '<vCPUs>' --max-memory '<GiB>'`. Set its limits to at least the NodePools' own, and use compute classes for what their requirements ask for |

## What doesn't carry over

| What | What to do |
|---|---|
| The NodePools | Write them again, on AKS with an `AKSNodeClass`, on GKE as compute classes |
| GKE's limits | Fill in `--max-cpu` and `--max-memory`, at least the NodePools' own limits |
| Pods pinned to a pool by label | Translate rewrites the label key and keeps the pool's name, so create the pools with the same names, see [EKS to AKS](../use-case-guides/eks-to-aks.md#what-else-can-come-up) |

## Not covered yet

AKS node auto-provisioning or a GKE compute class as the source, and the Cluster Autoscaler. Translate gives no note for these. An `AKSNodeClass` or an AKS `NodePool` translated for GKE is a decision like any object of another platform's API group, `keep-source` or `leave-out`.

## See also

- [Cloud features](index.md), the three parts of a feature
- [setdrift translate](../commands/translate.md#node-provisioning)
- [EKS to AKS](../use-case-guides/eks-to-aks.md)

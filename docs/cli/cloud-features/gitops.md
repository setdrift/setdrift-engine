# GitOps

Each cloud runs GitOps its own way, GKE with Config Sync, AKS with its Flux and Argo CD extensions, EKS with its capability for Argo CD, so a `RootSync` or an `Application` doesn't name the same controller on each cloud. This page says what SetDrift does with them when it exports, compares and translates a cluster.

## On each cloud

What each GitOps tool becomes on the other clouds, as `translate` names it.

| On the source | On EKS | On AKS | On GKE |
|---|---|---|---|
| GKE's Config Sync | The EKS capability for Argo CD, which runs Argo CD in AWS and watches its Applications in the cluster. Argo CD or Flux run yourself does the same | AKS's GitOps with Flux v2, the `microsoft.flux` cluster extension. AKS's Argo CD extension, `microsoft.argocd`, does the same with Argo CD | |
| Flux | EKS has no managed Flux. Run Flux yourself, and its objects carry over as they are | AKS's `microsoft.flux` extension, which runs Flux's controllers in `flux-system`, or Flux run yourself | GKE's Config Sync, or Flux run yourself, whose objects carry over as they are |
| Argo CD | The EKS capability for Argo CD, or Argo CD run yourself | AKS's Argo CD extension, `microsoft.argocd`, from Argo CD's community Helm chart, or Argo CD run yourself | GKE has no managed Argo CD. Run Argo CD yourself, and its objects carry over as they are. Config Sync is GKE's managed GitOps |
| The EKS capability for Argo CD | | AKS's Argo CD extension, which runs Argo CD in the cluster | Argo CD run yourself, and its Applications carry over. Config Sync is GKE's managed GitOps |

## What export does

| In the cluster | What export does |
|---|---|
| Config Sync's `RootSync` and `RepoSync` | Keeps them |
| Argo CD's and Flux's own objects, like `Application`, `GitRepository` and `Kustomization` | Keeps them |
| The markers Argo CD and Flux stamp on what they apply | Strips them from the manifests and keeps them in the snapshot as evidence of who manages each object, see [How it works](../how-it-works.md) |
| The finalizers Argo CD and Flux add themselves | Strips them, since each tool adds them again on a cluster it runs on. Argo CD's `resources-finalizer.argocd.argoproj.io`, which people set, stays |
| What AKS's cluster extension manager installed for the `microsoft.flux` extension, and wrote alone | Leaves it out, as AKS's own |

## Who manages a resource

An object Argo CD or Flux applied shows as `Argo CD <app>` or `Flux <namespace>/<name>`, see [Who manages a resource](../who-manages-a-resource.md). Config Sync labels what it applies `app.kubernetes.io/managed-by: configmanagement.gke.io` and writes it with the field manager `configsync.gke.io`, so an object only Config Sync wrote shows as `operator configmanagement.gke.io`, with the evidence `inferred: writer`. Once kubectl or anyone else writes it, it shows as applied by hand.

## What the profile and diff show

The cluster profile lists the GitOps tool it finds as a component, `config-sync` from a `RootSync` or a `RepoSync`, or the `configsync.gke.io` definitions Config Sync installs, `flux` from `fluxcd/source-controller`'s image, and `argo-cd` from `argoproj/argocd`'s. The EKS capability for Argo CD runs Argo CD in AWS, so the cluster has none of its workloads, and the profile doesn't list it.

Across clouds, [`diff`](../commands/diff.md#features-across-clouds) pairs each tool with its counterparts, so Config Sync on one side and Flux on the other is a pair and not a difference. Since a snapshot doesn't always show the EKS capability, a GKE cluster with Config Sync compared with an EKS cluster that shows no GitOps tool is listed and not counted. Here the shop on GKE syncs from a `RootSync`.

```
Counterpart not confirmed (1), shown, not counted:
  config-sync (GKE's Config Sync), in gke-prod, none in eks-prod (eks)
      equivalent on eks: the EKS capability for Argo CD, which runs Argo CD in AWS and watches its Applications in the cluster
      doesn't carry over: RootSync and RepoSync are GKE's own and nothing on EKS serves them. Each one's repository, revision and directory become an Argo CD Application's source
      not counted: a snapshot doesn't always show its counterpart, so it can't tell eks-prod doesn't run one
```

## What translate tells you

The shop on GKE runs Config Sync, with a `RootSync` in `config-management-system` that syncs `clusters/prod` of `github.com/acme/shop-config`. Translated, each README's "Before you apply" gets a note.

| Translated for | The README's note |
|---|---|
| AKS | The export uses GKE's Config Sync (RootSync). On AKS the equivalent is AKS's GitOps with Flux v2, the `microsoft.flux` cluster extension. AKS's Argo CD extension, `microsoft.argocd`, does the same with Argo CD. RootSync and RepoSync are GKE's own and AKS doesn't serve them. The extension's sources and kustomizations are set in a `fluxConfigurations` Azure resource, which makes Flux's GitRepositories and Kustomizations in the cluster. |
| EKS | The export uses GKE's Config Sync (RootSync). On EKS the equivalent is the EKS capability for Argo CD, which runs Argo CD in AWS and watches its Applications in the cluster. Argo CD or Flux run yourself in the cluster does the same. RootSync and RepoSync are GKE's own and nothing on EKS serves them. Each one's repository, revision and directory become an Argo CD Application's source. |

The `RootSync` is GKE's own API, so it's a decision in `translate-decisions.yaml`, `keep-source` or `leave-out`. Argo CD's and Flux's objects are translated like any other object.

## What doesn't carry over

| From | To | What doesn't carry over |
|---|---|---|
| Config Sync | AKS | `RootSync` and `RepoSync`. The `microsoft.flux` extension's sources and kustomizations are set in a `fluxConfigurations` Azure resource, which makes Flux's `GitRepositories` and `Kustomizations` in the cluster |
| Config Sync | EKS | `RootSync` and `RepoSync`. Each one's repository, revision and directory become an Argo CD `Application`'s source |
| Argo CD | The EKS capability for Argo CD | The capability supports a subset of Argo CD's settings, read from `argocd-cm` and `argocd-cmd-params-cm`, and registers clusters by their EKS cluster ARN, not their API server's URL |
| The EKS capability for Argo CD | AKS or GKE | Clusters registered by their EKS cluster ARN. Argo CD in the cluster registers them by their API server's URL, as upstream Argo CD does |

These come from each cloud's docs, read on 2026-12-25 and cited in SetDrift's feature table, `pkg/capability/features.yaml`.

## Not covered yet

AKS's Flux and Argo CD extensions run the same controllers as Flux and Argo CD run yourself, so the profile lists them as `flux` and `argo-cd` and doesn't tell the extension from your own install. Rancher Fleet isn't recognized.

## Permissions

None beyond what export reads in the cluster, see [Kubernetes permissions](../permissions/kubernetes.md). `export --cloud` doesn't read the AKS extensions' `fluxConfigurations` or the EKS capability's settings, so the cluster's own objects are what SetDrift sees.

## See also

- [Cloud features](index.md), the three parts of a feature
- [Who manages a resource](../who-manages-a-resource.md)
- [setdrift translate](../commands/translate.md#decisions)
- [Backup](backup.md)

# Sample output

This page shows what `export`, `verify`, `translate` and `diff` print, copied from real runs on a small example, so you can see what you get before you run SetDrift on a cluster of your own.

The runs used `setdrift` v0.6.0 on two kind clusters with Kubernetes 1.37.0, on December 23, 2026. Your counts, times and file names will differ.

## The example

Two kind clusters, `prod` and `staging`, each running [shop.yaml](https://github.com/setdrift/setdrift-engine/blob/main/examples/tour/shop.yaml), a small shop app with a ConfigMap, a Secret, a volume claim and a one-off Job. Then two changes made by hand, the kind every cluster collects. `prod` is scaled to three replicas, and `staging` runs a newer nginx.

```sh
kind create cluster --name prod
kind create cluster --name staging
kubectl --context kind-prod apply -f https://raw.githubusercontent.com/setdrift/setdrift-engine/main/examples/tour/shop.yaml
kubectl --context kind-staging apply -f https://raw.githubusercontent.com/setdrift/setdrift-engine/main/examples/tour/shop.yaml
kubectl --context kind-prod -n shop scale deployment web --replicas=3
kubectl --context kind-staging -n shop set image deployment/web web=public.ecr.aws/nginx/nginx:1.28
```

Each `setdrift` command here only reads the clusters and writes only to the local output folder, except `verify`, whose dry-run the API server checks and then discards.

## Export

```sh
setdrift export --context kind-prod -o ./prod-export
```

```
Exported 53 resources from kind-prod to ./prod-export
Platform: kind, high confidence. The export is generic (any cluster); platform/local/kind/ is the set for the same platform.
  Unmanaged  7
  Platform   46  (created by Kubernetes and kind and kubeadm; in the snapshot, not written)

Applied by hand, so this export is their only record (no GitOps tool, Helm or operator manages them): 6
  (cluster-scoped)       1  Namespace shop
  shop                   5  ConfigMap web-config; Deployment web; PersistentVolumeClaim orders-data; Secret db; Servi…

1 resource with redacted values was written to redacted/ for reference only.
They are in no kustomization.yaml: applying them would overwrite the real values. See redacted/README.md.
1 ExternalSecret for the redacted Secrets is in external-secrets/, not applied until the values are in the secret manager (see its README).

To recreate this cluster elsewhere, follow prod-export/clusters/kind-prod/RESTORE.md: 1 resource to supply secret values for, 1 volume to bring over.
Overview: prod-export/clusters/kind-prod/README.md (3 redactions, 22 findings; every finding is in the snapshot).
Snapshot: prod-export/snapshots/2026-12-23T074045Z-kind-prod-218-9c41.pb, prod-export/snapshots/2026-12-23T074045Z-kind-prod-218-9c41.json
```

| Line | What it tells you |
|---|---|
| Platform | Where the cluster runs, and which set of files is for a cluster on the same platform |
| Unmanaged 7 | Everything no tool manages. The seventh, beside the six listed, is the finished `seed` Job, which isn't written, since applying it would run it again |
| Platform 46 | What kind creates in every cluster, left out of the files since a new cluster makes its own |
| Applied by hand | What no GitOps tool, Helm or operator manages, namespace by namespace, so the export is its only record. The summary cuts long lines at the terminal's width, and README.md has the full list |
| Redacted values | The `db` Secret, written with each value replaced, and kept out of what gets applied |
| Redactions and findings | Values replaced, all in the `db` Secret here, and notes about the cluster, most of them informational, like the 16 objects controllers generated that the export skips |
| RESTORE.md | The checklist for recreating the cluster, and how many steps need you |
| Snapshot | Everything the export read, kept out of Git, for `diff` to compare against later |

[Understanding your export](understanding-your-export.md) walks through the files this writes.

## Verify

`verify` dry-runs the export against the cluster and reports how much would change. It counts the five resources it applies, the six applied by hand less the redacted Secret.

```sh
setdrift verify --context kind-prod ./prod-export
```

```
Verifying prod-export/clusters/kind-prod/platform/local/kind against context kind-prod (the platform/local/kind set: this cluster is kind, high confidence)

PASSED: 5 of 5 resources would not change (100.0%; 95% required)
Skipped 1: redacted (Secret values were replaced; not applied on purpose)

Report: prod-export/verify/2026-12-23T074045Z-kind-prod-report.md (and .json)
Passed.
```

After two more changes by hand on `prod`, an older image and a different currency in the ConfigMap, the same command fails, says which fields differ and who changed them, and gives the likely cause. It exits with 1, so a pipeline can stop on it.

```sh
kubectl --context kind-prod -n shop set image deployment/web web=public.ecr.aws/nginx/nginx:1.26
kubectl --context kind-prod -n shop patch configmap web-config -p '{"data":{"CURRENCY":"EUR"}}'
setdrift verify --context kind-prod ./prod-export --no-report
```

```
Verifying prod-export/clusters/kind-prod/platform/local/kind against context kind-prod (the platform/local/kind set: this cluster is kind, high confidence)

FAILED: 3 of 5 resources would not change (60.0%; 95% required); 2 differences unexplained
Skipped 1: redacted (Secret values were replaced; not applied on purpose)

Would change (2):
  Fields differ (2):
    ConfigMap shop/web-config  (written after the export by kubectl-patch at 2026-12-23 07:40Z)
        data.CURRENCY: cluster "EUR", export "USD"  (set by kubectl-patch)
    apps/Deployment shop/web  (written after the export by kubectl-set at 2026-12-23 07:40Z)
        spec.template.spec.containers[web].image: cluster "public.ecr.aws/nginx/nginx:1.26", export "public.ecr.aws/nginx/nginx:1.27"  (set by kubectl-set)

Likely cause: The cluster changed after the export (2026-12-23T07:40:45Z): 2 of the 2 resources were written since, by kubectl-patch (1), kubectl-set (1). The export is not wrong: export again to include the changes, or review them as drift.
error: verification failed: 60.0% would not change, 95% required; 2 unexplained differences
```

## Translate

`translate` rewrites the export for another cloud, here EKS, as an overlay beside it.

```sh
setdrift translate ./prod-export --to eks
```

```
1 feature has no equivalent on EKS and needs your decision:
  default-class
      the claim shop/orders-data names no StorageClass, and EKS clusters come with no default class. add-default adds the StorageClass general-ssd (ebs.csi.eks.amazonaws.com, type=gp3) marked the default, so they bind. On a cluster that already has a default class, Kubernetes then gives this one, the newest default, to every new claim that names no class, other teams' too. as-is leaves them to the cluster's own default class, and with none they stay Pending. Set target.noDefaultClass: true in the target profile, or mark the target's default class in target.storage, to answer for every translation

Wrote prod-export/clusters/kind-prod/translations/tx2e/translate-decisions.yaml: set choose for each (add-default, as-is), then run translate again.
error: translation stopped: decisions needed
```

A default StorageClass serves every claim in the cluster that names none, so translate doesn't add one unless you say the cluster has none. The decisions are in `translate-decisions.yaml` in the overlay, each with its options, and a default where one is safe. `basis` records what each was decided on, so translate asks again if the source changes.

```yaml
- feature: default-class
  what: 'the claim shop/orders-data names no StorageClass, and EKS clusters come with
    no default class. add-default adds the StorageClass general-ssd (ebs.csi.eks.amazonaws.com,
    type=gp3) marked the default, so they bind. On a cluster that already has a default
    class, Kubernetes then gives this one, the newest default, to every new claim that
    names no class, other teams'' too. as-is leaves them to the cluster''s own default
    class, and with none they stay Pending. Set target.noDefaultClass: true in the target
    profile, or mark the target''s default class in target.storage, to answer for every
    translation'
  options:
  - add-default
  - as-is
  choose: add-default
  basis: dac9576c753b
- feature: network/ranges
  what: The source's ranges are pods 10.244.0.0/16 and Services 10.96.0.0/16. keep creates
    EKS with the same ranges where it can have them, so addresses written out in config
    stay right; assign lets EKS choose its own. Set target.network in the target profile
    to answer for every translation
  options:
  - keep
  - assign
  default: keep
  choose: ""
  basis: 9f7bb4e608d5
```

With `choose: add-default` for a new EKS cluster, which has no default class, translate runs again.

```
Translated prod-export/clusters/kind-prod from a cluster on no known cloud for EKS: 0 objects changed, 2 decisions.
Overlay: prod-export/clusters/kind-prod/translations/tx2e (README.md says what changed)
  - the claim shop/orders-data names no StorageClass, and EKS clusters come with no default class: the translation adds the StorageClass general-ssd (ebs.csi.eks.amazonaws.com, type=gp3), marked the default, so they bind, as decided
  - the source's pod range 10.244.0.0/16 can't be kept: EKS pods take addresses from the node network, so pod addresses will change
Apply it on EKS with: kubectl apply --server-side -k prod-export/clusters/kind-prod/translations/tx2e
```

kind isn't a cloud, so the source has no load balancers or identities to rewrite, and the export's own objects stay as they are ("0 objects changed"). The overlay adds the StorageClass on top.

A source on a cloud has more to translate, like load balancers, node placement and workload identities. [`setdrift translate`](commands/translate.md) covers them, and [EKS to AKS](use-case-guides/eks-to-aks.md) walks through one move.

## Diff

`diff` reads two clusters directly, with no export or setup, and shows only the differences that matter.

```sh
setdrift diff kind-prod kind-staging
```

```
Reading kind-prod...
Reading kind-staging...
Comparing kind-prod with kind-staging
  kind-prod:    kind, Kubernetes 1.37.0
  kind-staging: kind, Kubernetes 1.37.0

7 in both: 6 identical, 1 differ
Only in kind-prod: 0   Only in kind-staging: 0
Not compared: each platform's own objects (46 in kind-prod, 46 in kind-staging)
Nodes: same shape (count, instance types, zones, capacity)

Differ (1):
  shop/web Deployment.apps  (applied by hand)
      spec.replicas: 3 -> (none)
      spec.template.spec.containers[web].image: "public.ecr.aws/nginx/nginx:1.27" -> "public.ecr.aws/nginx/nginx:1.28"
```

`(none)` means `staging` doesn't set the field and runs the default, one replica. The `db` Secret counts as identical because Secret values are replaced before comparing, so `diff` sees a changed key but never a changed value.

`diff` also compares a cluster with its own earlier snapshot, to show what changed since. This run is against the export's snapshot, after the two changes from the verify section.

```sh
setdrift diff ./prod-export/snapshots/2026-12-23T074045Z-kind-prod-218-9c41.pb kind-prod
```

```
Reading kind-prod...
Comparing kind-prod snapshot 2026-12-23 07:40:45Z with kind-prod now
  kind-prod snapshot 2026-12-23 07:40:45Z: kind, Kubernetes 1.37.0
  kind-prod now:                           kind, Kubernetes 1.37.0

7 in both: 5 identical, 2 differ
Only in kind-prod snapshot 2026-12-23 07:40:45Z: 0   Only in kind-prod now: 0
Not compared: each platform's own objects (46 in kind-prod snapshot 2026-12-23 07:40:45Z, 46 in kind-prod now)
Nodes: same shape (count, instance types, zones, capacity)

Differ (2):
  shop/web-config ConfigMap  (applied by hand)
      data.CURRENCY: "USD" -> "EUR"
  shop/web Deployment.apps  (applied by hand)
      spec.template.spec.containers[web].image: "public.ecr.aws/nginx/nginx:1.27" -> "public.ecr.aws/nginx/nginx:1.26"
```

[Choose a comparison](which-comparison.md) says when to use each.

## Clean up

```sh
kind delete cluster --name prod
kind delete cluster --name staging
```

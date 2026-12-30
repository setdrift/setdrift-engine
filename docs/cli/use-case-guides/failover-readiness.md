# Failover readiness

A failover cluster that has drifted from the primary fails on the day you need it, from a hotfix applied by hand in one region, a chart upgraded only in the other, or a ConfigMap that exists in one cluster only. `setdrift diff east west --exit-code` is the gate for it. It fails when the two clusters differ beyond each cluster's own values, so you find out every day, and before every failover test, rather than during an outage.

## The cluster

acme's shop runs in production on EKS in us-east-2 (`east`) and keeps a standing copy in us-west-2 (`west`) to fail over to. What `diff` does with each thing that differs between them.

| In the shop | Why it matters in a failover | What `diff` does |
|---|---|---|
| Images in each region's own ECR registry, `111111111111.dkr.ecr.us-east-2.amazonaws.com/acme/shop:1.4.2` and the us-west-2 copy | Each region pulls its own copy | Doesn't count it, only the region differs. A different tag counts |
| Subnet and security group IDs, ACM certificate ARNs, one of each in each region | They have to differ, each works only in its own region | Doesn't count two values of the same kind, and marks them `(region-bound)` |
| A registry host or a domain with no region in its name, like `harbor-ohio.acme.com` | It differs on purpose, but `diff` can't tell | Counts it until you set it apart with `--map-value` |
| A hotfix applied by hand in east | West runs without it after a failover | Counts it, with who manages the resource on each side |
| A Helm chart one version ahead in west | The apps behave differently after a failover | Counts it, with both chart versions |
| A claim whose bound volume has another class or size | West's data won't fit or perform the same | Counts it, as `(volume)` fields |
| A ConfigMap only in one cluster | What reads it breaks in the other | Counts it, under Only in east or Only in west |
| Replicas a HorizontalPodAutoscaler sets | They change with load | Doesn't compare them |
| Node shape and the cluster profile (instance types, network plugin, add-ons) | West may be built smaller on purpose | Shows them, never counts them |

## Before you start

You need `setdrift` (see [Install](../install.md)) and a kubeconfig context for each cluster, with `get` and `list` on what export reads (see [Kubernetes permissions](../permissions/kubernetes.md)). This guide calls them `east` and `west`. [Finding your contexts](../commands/diff.md#finding-your-contexts) has how to list them and how to use two kubeconfig files.

```sh
aws eks update-kubeconfig --name prod --region us-east-2 --alias east
aws eks update-kubeconfig --name prod --region us-west-2 --alias west
```

## 1. Compare the two clusters

```sh
setdrift diff east west
```

On two kind clusters standing in for east and west, set up with the hotfix, the chart and the ConfigMap from the table, it prints this.

```
Comparing east with west
  east: kind, Kubernetes 1.37.0
  west: kind, Kubernetes 1.37.0

4 in both: 1 identical, 3 differ
Only in east: 0   Only in west: 1
Not compared: each platform's own objects (46 in east, 46 in west)

Nodes (shown, not counted as a difference: nodes change with autoscaling):
  zones  us-east-2a x1 -> us-west-2a x1

Differ (3):
  shop/orders-settings ConfigMap  (Helm shop/orders)
      Helm chart orders 1.4.0 in east, orders 1.5.0 in west
      data.batchSize: "50" -> "100"
  shop/registry ConfigMap  (applied by hand)
      data.mirror: "harbor-ohio.acme.com/acme" -> "harbor-oregon.acme.com/acme"
  shop/web Deployment.apps  (applied by hand)
      spec.template.spec.containers[web].env: [{"name":"LOG_LEVEL","value":"debug"}] -> (none)

Only in west (1):
  shop, applied by hand: ConfigMap feature-flags
```

The `web` Deployment's images are in each region's ECR registry, and only the hotfix's `LOG_LEVEL` shows. How to read each block.

| Block | What's in it | Counted |
|---|---|---|
| Differ | Each resource that differs beyond the clusters' own values, with its manager and the fields as `east -> west` | Yes |
| Only in east, Only in west | What exists in one cluster only, by namespace and manager | Yes |
| Differ only in each cluster's own values | What differs only by name, region, account, a mapped value, or a value marked `(region-bound)` | No |
| Nodes | Each side's node count, instance types and zones | No |
| Cluster profile | The clusters as infrastructure, network plugin, add-ons, classes | No |

[Output](../commands/diff.md#output) lists every block `diff` can print.

## 2. Set apart what differs on purpose

| What differs on purpose | How to set it apart | Example |
|---|---|---|
| A host or domain each region has its own of | `--map-value east-value=west-value` | `--map-value harbor-ohio.acme.com=harbor-oregon.acme.com` |
| A namespace with a regional name | `--map-namespace east-ns=west-ns` | `--map-namespace shop-east=shop-west` |
| Apps that don't fail over | Compare only those that do, with `-n` | `-n shop -n billing` |

A host that holds the cluster's own name or region is set apart already. With the map above, the `registry` ConfigMap moves to Differ only in each cluster's own values.

`diff` can't set apart one field. A warm standby that runs fewer replicas than east, or keeps a CronJob suspended, differs every day, so gate it with `-n` on the namespaces that fail over as they are. The gate suits an active-active pair or a hot standby best.

## 3. Make it a gate

With `--exit-code`, the exit status says whether the clusters match.

| Status | Means |
|---|---|
| `0` | They match, apart from each cluster's own values |
| `1` | They differ beyond those |
| `2` | An error, like a context that can't be read |

Run it every day and before a failover test. This GitHub Actions job runs at 06:00 UTC and on demand.

```yaml
name: Failover readiness
on:
  schedule:
    - cron: "0 6 * * *"
  workflow_dispatch:
jobs:
  diff:
    runs-on: ubuntu-latest
    steps:
      - name: Install setdrift
        run: curl -fsSL https://setdrift.io/install.sh | sh
      # Put a kubeconfig with the east and west contexts in place here
      - name: Compare east with west
        run: setdrift diff context:east context:west -n shop -n billing --map-value harbor-ohio.acme.com=harbor-oregon.acme.com --exit-code
```

For alerts in the repository's Security tab, add `--format sarif` and upload the file, see [Code scanning](../pipeline-integration/code-scanning.md).

## 4. When east is down

`diff` compares a snapshot with a live cluster too, so compare west with east's last snapshot. An export saves one in its `snapshots/` directory.

```sh
setdrift diff ./east-export/snapshots/2026-12-24T090000Z-east-000-5d2e.pb west
```

The [agent](../../agent/index.md) can keep east's snapshots in an S3 bucket. Copy the latest `.pb.zst` with its `.sig`, and `diff` checks each object's hash and the signature before comparing. Keep the bucket outside us-east-2, so east's snapshots outlive an outage there.

```sh
setdrift diff ./2026-12-24T090000Z-east.pb.zst west
```

## What `diff` doesn't check

| Gap | Why `diff` can't see it | Where to look |
|---|---|---|
| Secret values | Secrets compare by their keys, and their values are replaced before comparing | [Handle secrets](../secrets.md) |
| The data in volumes | SetDrift moves what you set up, not data | RESTORE.md's Volumes step, with the snapshot and copy commands for EBS volumes, Azure managed disks and Compute Engine persistent disks |
| Settings held in the cloud's API, like IAM roles and add-ons | They aren't in the cluster | The cluster profile shows the add-ons it can see, and `export --cloud` records the rest in RESTORE.md |
| DNS and traffic failover | It happens outside the cluster | Your DNS or global load balancer |

## Prove it

After a failover test, run the gate again and expect `0`.

```sh
setdrift diff context:east context:west --exit-code
```

For a cluster rebuilt from an export rather than a standing one, check the rebuild with [`setdrift verify`](../commands/verify.md), see [RESTORE.md, recreating the cluster](../understanding-your-export.md#restoremd-recreating-the-cluster).

A failover to another cloud goes through a translation, see [EKS to AKS](eks-to-aks.md) and [Comparing across a translation](../commands/diff.md#comparing-across-a-translation).

## See also

- [Choose a comparison](../which-comparison.md)
- [setdrift diff](../commands/diff.md)
- [Values bound to a region or account](../output.md#values-bound-to-a-region-or-account)
- [EKS to AKS](eks-to-aks.md)

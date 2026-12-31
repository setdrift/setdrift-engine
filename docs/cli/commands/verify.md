# setdrift verify

Checks an export against a cluster by server-side applying every resource it holds with `dryRun=All` and comparing the result with the live object. The API server checks each apply and then discards it, so the cluster stays as it was.

It answers two questions. Is the export right, does it hold what the cluster runs? And after a restore, did it work, does the new cluster match the export? To compare two clusters, or a cluster with an earlier snapshot, use [`diff`](diff.md) instead.

## Synopsis

```sh
setdrift verify <path-to-export> [flags]
```

## Inputs

`<path-to-export>` is an export, or one cluster's directory in it.

| Argument | Checks | Example |
|---|---|---|
| An export holding one cluster | That cluster's directory | `setdrift verify setdrift-export` |
| A cluster's directory | That directory | `setdrift verify setdrift-export/clusters/prod` |
| An export holding several clusters | An error naming them, pass one cluster's directory | `setdrift verify ./exports/clusters/east` |

What the directory's `kustomization.yaml` builds is checked, as `kubectl kustomize` builds it, in a sealed build that refuses remote bases and files from outside the export. Secrets under `redacted/` are skipped, since they hold placeholders and are never applied, and `external-secrets/` is not applied, so not checked.

The cluster is the one `--context` names, or the current kubeconfig context without it, and `verify` says which it used. When the current context is a cluster of another platform than the export's translations, it asks if you meant another `--context`. To see your contexts, run `kubectl config get-contexts`, see [Finding your contexts](diff.md#finding-your-contexts).

### What passes

It passes when at least 95% of the resources (`--threshold`) would not change and every remaining difference has a known explanation. The differences are grouped by cause, with the cluster's and the export's values, who changed the resource after the export was taken, and the likely cause overall.

One known explanation is a translated object a controller rewrote after it was applied, like Flux or Argo CD syncing it from its repository, when only the translation's own `setdrift.io/translation` annotation differs.

A server-side apply only changes the fields it sends, so `verify` can't see a field the export left out, since the cluster keeps it. It flags a resource that lost all of its spec or data. It also flags a field the export leaves out because it held Kubernetes' default, when the cluster has another value there, like a Service of type `ExternalName` that the export, without a type, makes a `ClusterIP` Service. Replicas, which a scaler sets, aren't flagged. Other missing fields only show when the export is applied to a new cluster.

### What this cluster runs

On a cluster other than the export's own, like a restore or migration target, `verify` also checks that the cluster runs what the export's objects name, since an object naming something missing applies cleanly and never works.

- **A StorageClass of a cloud's CSI driver the cluster doesn't run** waits forever for volumes. For EKS it names the variant, the EBS CSI add-on (`ebs.csi.aws.com`) or EKS Auto Mode (`ebs.csi.eks.amazonaws.com`), since a translation for EKS writes Auto Mode's.
- **An Ingress naming an IngressClass** that neither the cluster nor the export has never gets an address.

Each shows under "Won't work on this platform", before the export is applied as well as after, so run `verify` first. A list `verify` can't read is skipped rather than reported. A translation can be given directly, `setdrift verify --context gke-prod ./setdrift-export/clusters/prod/translations/te2g`, and is checked with its decisions, whatever the cluster is.

A ServiceAccount that keeps its cloud identity (`keep-source` in `translate-decisions.yaml`) shows under "Needs a step outside the cluster" and counts as would not change. Its Pods already carry the token and settings the translation wrote, and it works once the cloud trusts the new cluster, the RESTORE.md step "Trust the new cluster for the identities kept". `verify` can't see that step, since it happens in the cloud, so it lists the ServiceAccount every run as a reminder. The JSON report has it in `outsideCluster`.

### Network policies

A NetworkPolicy applies on any cluster, but only does anything where a network policy engine enforces it. When the export has NetworkPolicies and its source enforced them, `verify` reads this cluster's system DaemonSets in `kube-system` and `calico-system`, and OVN-Kubernetes's in `ovn-kubernetes` and `openshift-ovn-kubernetes`, and EKS's `amazon-vpc-cni` ConfigMap, to find its engine.

| This cluster | Result |
|---|---|
| Enforces them, like with Calico, Cilium, GKE Dataplane V2, the EKS VPC CNI's agent, Azure Network Policy Manager or kind's kindnet (v0.24.0 or later) | Passes this check, and says which engine |
| Doesn't enforce them | Fails, since the policies would apply without blocking any traffic, saying how to turn enforcement on for this platform |
| Can't be read, like by a pipeline's credentials limited to their own namespaces | Fails the same way, naming the permission it lacked |

To pass without enforcement on purpose, in an emergency or when you know the cluster enforces them but the pipeline can't see it, pass `--accept-unenforced-network-policies`, or for a translation choose `accept-unenforced` in its `translate-decisions.yaml`. The result still says, loudly, that the policies aren't confirmed enforced. An export from before SetDrift recorded the source's engine only gets a warning.

### Other policy kinds

Engines have policy kinds of their own, and each only does anything where one of its engines runs. For each of these kinds in the export that the source enforced, `verify` checks this cluster runs one of its engines, read the same way.

| Kind | Enforced by |
|---|---|
| `CiliumNetworkPolicy` | Cilium |
| `CiliumClusterwideNetworkPolicy` | Cilium, GKE Dataplane V2 |
| Calico's `NetworkPolicy` and `GlobalNetworkPolicy`, in `projectcalico.org` and `crd.projectcalico.org` | Calico, Canal |
| `AdminNetworkPolicy`, in `policy.networking.k8s.io` | Calico 3.29.0 or later and before 3.32.0, Antrea 1.13.0 or later with the `AdminNetworkPolicy` feature gate turned on, OVN-Kubernetes with `enable-admin-network-policy` turned on |
| `BaselineAdminNetworkPolicy`, in `policy.networking.k8s.io` | Calico 3.30.0 or later and before 3.32.0, Antrea 1.13.0 or later with the `AdminNetworkPolicy` feature gate turned on, OVN-Kubernetes with `enable-admin-network-policy` turned on |
| `ClusterNetworkPolicy`, in `policy.networking.k8s.io` | Calico 3.32.0 or later, Cilium 1.20.0 or later with `enable-k8s-cluster-network-policy` turned on, GKE Dataplane V2 on GKE 1.36.0-gke.4447000 or later (in preview), Antrea 2.7.0 or later with the `ClusterNetworkPolicy` feature gate turned on |
| EKS's `ClusterNetworkPolicy` and `ApplicationNetworkPolicy`, in `networking.k8s.aws` | The EKS VPC CNI's agent |
| `FQDNNetworkPolicy`, in `networking.gke.io` | GKE Dataplane V2 |

A kind whose engines don't run here fails the run the same way, naming the kind and the engines that would enforce it. Only engines confirmed to implement a kind are listed, so a missing one fails rather than passes. Cilium 1.20 ships `ClusterNetworkPolicy` support turned off. `verify` reads `enable-k8s-cluster-network-policy` in the ConfigMap `kube-system/cilium-config`, where Cilium's Helm value `k8sClusterNetworkPolicy.enabled` puts it. `true` passes, and `false` fails like a missing engine. On 1.20 a missing key is off, since that's the default. On a later Cilium a missing key, or a ConfigMap `verify` can't read, gives the same loud warning as a version it can't read. A kind the source ran no engine for wasn't enforced there either, and isn't checked.

Antrea's support for these kinds sits behind feature gates of its controller, off by default in every release through 2.8. `verify` reads them from `antrea-controller.conf` in the ConfigMap `kube-system/antrea-config`, under `featureGates`, where Antrea's Helm value `featureGates` puts them. `true` passes, and `false` fails like a missing engine. Through 2.8 a gate the file doesn't set is off. A gate it doesn't set on a later Antrea, a gate left to `AllAlpha: true`, or a ConfigMap `verify` can't read gives the same loud warning as a version it can't read. Antrea deprecated the `AdminNetworkPolicy` gate in 2.7, in favor of `ClusterNetworkPolicy`.

OVN-Kubernetes enforces `AdminNetworkPolicy` and `BaselineAdminNetworkPolicy` only with `enable-admin-network-policy` turned on, in any version, and doesn't enforce `ClusterNetworkPolicy` yet. On OpenShift, `verify` reads it from `ovnkube.conf` in the ConfigMap `openshift-ovn-kubernetes/ovnkube-config`, which OpenShift turns on from 4.16. Upstream, it reads the `ovnkube-node` DaemonSet's `--enable-admin-network-policy` flag, or the `OVN_ADMIN_NETWORK_POLICY_ENABLE` env the chart's `enableAdminNetworkPolicy` value sets. A flag beats the file. A setting that isn't there is off, since that's the default. A ConfigMap `verify` can't read, or an env taken from another object, gives the same loud warning as a version it can't read.

Where a row gives versions, `verify` reads the engine's version too. Calico, Canal, Cilium and Antrea give theirs in their DaemonSet's image tag, like `quay.io/calico/node:v3.31.4`. GKE Dataplane V2 goes by the GKE version, since Google ties what it enforces to the GKE release. GKE's own Calico builds, like `v3.26.3-gke.10`, count as the release they're built from.

| This cluster's engine | Result |
|---|---|
| A version in the row's range | Passes, naming the engine and its version, like "enforced here by Calico v3.31.4" |
| A version outside it | Fails like a missing engine, like "this cluster runs Calico v3.32.1, which stopped enforcing AdminNetworkPolicy in v3.32.0" |
| A version `verify` can't read | A loud warning naming the engine, the image and the versions needed. `--strict-network-policy-versions` makes it a failure |

An image pinned by digest only, a tag like `latest` or a mirror's own tag can't be read. Calico Enterprise (`tigera/cnx-node`) and Isovalent's Cilium (`-cee` tags) number their releases apart from upstream, so they read as unknown too.

On the source side, the export records each engine's version. A kind whose source engine ran a version outside its range wasn't enforced there, so it isn't checked. An export from before SetDrift recorded versions still checks this cluster. Any other kind ending in `NetworkPolicy` gets a warning, since SetDrift doesn't know which engine enforces it. Each kind gets its own row in the report.

To pass without one on purpose, `--accept-unenforced-network-policies` accepts every kind. For a translation, choose `accept-unenforced` or `leave-out` in the kind's own entry in `translate-decisions.yaml`.

### Network ranges

For a translation that recorded the source's pod and Service ranges, `verify` says whether this cluster's are inside them: the Service range from the `kubernetes` Service's address in `default`, the pod range from each node's `podCIDRs`. Where they changed, change the addresses the translation's README lists. This never fails a run.

### Load balancers

GKE 1.37 changed the load balancer a LoadBalancer Service with no `loadBalancerClass` gets. Before 1.37 it's a target pool-based passthrough Network Load Balancer, and from 1.37 it's a backend service-based one. When an export from GKE below 1.37, by its recorded version, is checked against another GKE cluster at 1.37 or later, `verify` lists these Services, like `Service shop/web`. Their load balancer type changes. Like any Service created on another cluster, each gets a new external IP unless `spec.loadBalancerIP` names a static address you reserved in this cluster's region. To keep a target pool, set `spec.loadBalancerClass` to `networking.gke.io/l4-regional-external-legacy` when the Service is created, since the class can't be changed later. A translation doesn't write it for you.

Internal Services, with `networking.gke.io/load-balancer-type: Internal` or an internal class, aren't listed. Nor are Services that already set a class, set `cloud.google.com/l4-rbs: enabled`, or list IPv6 in `spec.ipFamilies`, since target pools don't serve IPv6. GKE picks the load balancer when a Service is created. A Service that already exists keeps its load balancer through an upgrade, so on the export's own cluster nothing is said. One deleted and re-created after the upgrade gets the new type and a new IP. GKE marks the new type with `networking.gke.io/rbs-defaulted: "true"`. This never fails a run. See [GKE's LoadBalancer Service parameters](https://docs.cloud.google.com/kubernetes-engine/docs/concepts/service-load-balancer-parameters).

## Examples

The export against the cluster it came from.

```sh
setdrift verify setdrift-export --context prod
```

```
Verifying setdrift-export/clusters/prod/platform/aws/eks against context prod (the platform/aws/eks set: this cluster is eks, high confidence)

PASSED: 11 of 11 resources would not change (100.0%; 95% required)
Skipped 1: redacted (Secret values were replaced; not applied on purpose)

Report: setdrift-export/verify/2026-11-23T191402Z-prod-report.md (and .json)
Passed.
```

After restoring the export into another cluster.

```sh
setdrift verify setdrift-export --context restored-prod
```

Every resource must match, with the reports kept outside the export.

```sh
setdrift verify setdrift-export --context prod -o ./verify-reports --threshold 100
```

A restore onto a cluster that doesn't enforce NetworkPolicies yet, in an emergency, passing on purpose.

```sh
setdrift verify setdrift-export --context dr-prod --accept-unenforced-network-policies
```

In CI, failing when a policy kind needs an engine version that can't be read.

```sh
setdrift verify setdrift-export --context prod --strict-network-policy-versions
```

One namespace, in CI, printing the result only.

```sh
setdrift verify setdrift-export --context prod -n shop --no-report
```

The generic set, on a cluster of another platform.

```sh
setdrift verify setdrift-export --context kind-test --set generic
```

## Flags

### `--context`

*text · default none*

The kubeconfig context of the cluster to check. Without it the current context is used. It can be the export's own cluster or another one, like the cluster an export was restored into, and the report says which.

```sh
setdrift verify setdrift-export --context restored-prod
```

### `--kubeconfig`

*text · default none*

The kubeconfig file the context comes from. Without it the `KUBECONFIG` variable is used, then `~/.kube/config`, and a path may start with `~`.

```sh
setdrift verify setdrift-export --kubeconfig ~/.kube/prod --context prod
```

### `--namespace`, `-n`

*list · default none*

Checks only the export's resources in these namespaces and their Namespace objects, and leaves out cluster-scoped resources. Repeat it or separate names with commas. A namespace that doesn't exist in the cluster is not an error, its resources show as not in the cluster, as before a restore.

```sh
setdrift verify setdrift-export --context prod -n shop -n billing
```

### `--set`

*text · default `auto`*

Which part of the export to check. An export is generic, it applies to any Kubernetes cluster, and when its platform was identified it also has a platform set, like `platform/aws/eks`, that adds what only that platform serves.

| Value | Checks |
|---|---|
| `auto` | The platform set when this cluster is on the export's platform, otherwise the generic set |
| `generic` | The cluster's directory, for any cluster |
| `platform` | The platform set, and an error when the export has none |

The first line of the output says which set was chosen and why.

```sh
setdrift verify setdrift-export --context prod --set generic
```

### `--threshold`

*number · default `95`*

The percent of checked resources that must not change for the run to pass, from 0 to 100. Use `100` after a restore, where everything should match.

```sh
setdrift verify setdrift-export --context prod --threshold 100
```

### `--output`, `-o`

*text · default none · not with `--no-report`*

The directory the report goes to. Without it the report goes to `<path-to-export>/verify/`, which the export's `.gitignore` keeps out of Git. Each run writes Markdown and JSON, named for when it ran and the cluster, like `2026-11-20T191402Z-prod-report.md`.

```sh
setdrift verify setdrift-export --context prod -o ./verify-reports
```

### `--no-report`

*on/off · default off*

Writes no report, and only prints the result, for CI logs.

```sh
setdrift verify setdrift-export --context prod --no-report
```

### `--help`, `-h`

*on/off · default off*

Prints the command's help.

### `--accept-unenforced-network-policies`

*on/off · default off*

`--accept-unenforced-network-policy` is the same flag. The NetworkPolicies themselves are applied either way: the flag only decides whether an unconfirmed enforcement passes. Lets the run pass when the source enforced the export's NetworkPolicies and this cluster doesn't, or verify can't tell. Without it, that fails the run, since the policies would apply here without blocking any traffic. Meant for an emergency: the result still says, loudly, that the policies aren't enforced. For a translation, choosing `accept-unenforced` in its `translate-decisions.yaml` does the same and keeps the choice on record. It accepts [other policy kinds](#other-policy-kinds) too.

### `--format`

*text · default `text`*

`text` prints the result shown below, for people. `sarif` writes the findings to stdout as SARIF 2.1.0, for GitHub code scanning, and prints the text result to stderr. The exit status and the report are the same either way. See [Code scanning](../pipeline-integration/code-scanning.md). Anything else is an error.

```sh
setdrift verify setdrift-export --context prod --format sarif > setdrift.sarif
```

### `--strict-network-policy-versions`

*on/off · default off*

Fails the run when a policy kind is enforced only by some versions of an engine, or only with a setting turned on, and `verify` can't read this cluster's version or setting. Without it, that's a loud warning. The version comes from the engine's image tag, so an image pinned by digest only, a tag like `latest`, a mirror's own tag, Calico Enterprise or Isovalent's Cilium all read as unknown. Meant for CI, where a warning nobody reads should stop the pipeline. `--accept-unenforced-network-policies`, or `accept-unenforced` for the kind in `translate-decisions.yaml`, still lets it pass. See [Other policy kinds](#other-policy-kinds).

## Output

The terminal shows which set was checked against which context, how many resources would not change out of how many, what was skipped and why, the differences grouped by cause, and where the report is. The last line is `Passed.`, or the reason it failed.

| Status | Means |
|---|---|
| `0` | Passed |
| `1` | Failed, or an error, the last line says which |

A resource `verify` may not get, or may not patch for the dry-run, counts as not checked. It is left out of the percentage and the run fails for it, naming the permission. A refusal is never reported as a difference.

## Comparing with other tools

An export leaves out the values the API server fills in, like a Deployment's `strategy`, a container's `terminationMessagePath` and a Service's `clusterIP`, so it applies to any cluster. A tool that compares the export's files with a live cluster as they are shows each of those as a difference. Used as a kube-compare reference as it is, a kind cluster's export of 202 files showed 117 of 220 objects as different, every one a server default, even against the cluster it came from. `verify` doesn't have the problem, since its dry-run lets the API server fill in the defaults before it compares.

To use kube-compare anyway, generate its reference from the live source cluster and compare the target with that. kube-compare reads the kubeconfig's current context.

```sh
kubectl config use-context east
kubectl cluster-compare -g gen-config.yaml --output-dir ./shop-reference
kubectl config use-context west
kubectl cluster-compare -r ./shop-reference/metadata.yaml
```

Leave Secrets out of `gen-config.yaml`, since kube-compare prints a matched Secret's data in clear. In the same kind run, a reference generated this way showed 24 of 52 objects as different, each one expected, like a Service's `clusterIP` and a claim's `volumeName`.

## Permissions

`get` and `patch` on what the export holds, the dry-run is discarded, but the API server checks `patch` as it would for a real apply. For the network policy check, `list` on DaemonSets in `kube-system`, `calico-system`, `ovn-kubernetes` and `openshift-ovn-kubernetes`, and `get` on the ConfigMap `kube-system/amazon-vpc-cni`. For the network ranges, `get` on the Service `default/kubernetes` and `list` on nodes. Every verb is in [Kubernetes permissions](../permissions/kubernetes.md), and [deploy/permissions](https://github.com/setdrift/setdrift-engine/tree/main/deploy/permissions/kubernetes) has a `setdrift-verify` role to apply.

## See also

- [`export`](export.md), which writes what `verify` checks
- [`diff`](diff.md), comparing two clusters or a cluster with its snapshot
- [Choose a comparison](../which-comparison.md)

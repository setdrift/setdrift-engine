# setdrift diff

Compares two clusters, or one cluster with an earlier snapshot of itself, and says what differs and what it can tell about why. For each difference it shows who manages the resource on each side, whether a Helm chart version differs, and which differences are only each cluster's own values (its name, region, account). It only reads, and neither side is changed.

Each comparison answers one of two questions by holding one thing fixed (see [Choose a comparison](../which-comparison.md)).

- **Across locations -** How do `east` and `west` differ right now? Before a release, for [failover readiness](../use-case-guides/failover-readiness.md), or between blue and green.
- **Across time -** What changed in `prod` since Monday's snapshot, and who changed it?

To check whether an export applies cleanly to a cluster, use [`verify`](verify.md) instead.

## Synopsis

```sh
setdrift diff A B [flags]
```

## Inputs

`A` and `B` are each a kubeconfig context, a snapshot file or a directory of manifests, in any combination. `diff` decides which from the argument itself.

| Argument | Read as | Example |
|---|---|---|
| `context:NAME` | Always the kubeconfig context `NAME`, read live, `context:arn:aws:eks:...` too | `setdrift diff context:east context:west` |
| A path, one with `/` or `\`, or ending in `.pb`, `.json`, `.yaml` or `.yml` | Always that file or directory, and an error if it does not exist | `setdrift diff ./snapshots/2026-11-16T090000Z-prod-000-7c1a.pb context:prod` |
| A bare name that is a file or directory here | That file or directory | `setdrift diff prod-export staging-export` |
| A bare name that is a kubeconfig context | The context, read live | `setdrift diff east west` |
| A bare name that is **both** | An error that says to write `./prod` for the directory or `context:prod` for the cluster | `setdrift diff ./prod context:prod` |
| A bare name that is neither | An error listing the kubeconfig's contexts | |

Exports are often named after their cluster (`setdrift export --context prod -o prod`), so in that directory `prod` would be ambiguous. Rather than pick one silently, `diff` asks. Both arguments are checked before either is read, and every problem is reported at once.

- **A context** is read the way `export` reads it, with the same [permissions](../permissions/kubernetes.md). Two contexts is the same as exporting both now and comparing the snapshots.
- **A snapshot file** is one `export` saved in its `snapshots/` directory, `.pb` or `.json`. Its capture time is shown, so you can tell how old it is.
- **A snapshot the [agent](../../agent/index.md) took**, a `.pb.zst`, has each object's hash checked, and its signature too when its `.sig` is beside it, and `diff` stops if either doesn't match.
- **A directory** is read as manifests, like `export --from-dir`, either an export's cluster directory or a folder of YAML. Its records (`snapshots/`, `verify/`, `cluster_profile/`) are left out.
- **The same argument twice** compares one cluster or snapshot with itself, which needs `--map-namespace` to pair two of its namespaces.

### Finding your contexts

A context is a name in your kubeconfig for one cluster and the credentials you reach it with. To see them.

```sh
kubectl config get-contexts           # every context, the current one marked with *
kubectl config current-context        # the one kubectl and setdrift use by default
```

`diff` reads contexts from one kubeconfig, `--kubeconfig` if given, else the `KUBECONFIG` variable, else `~/.kube/config`. Name the file, then the contexts in it.

```sh
setdrift diff east west --kubeconfig ~/.kube/multi-region
```

Contexts in two files can be merged in `KUBECONFIG`, separated by `:` (`;` on Windows).

```sh
KUBECONFIG=~/.kube/config:~/.kube/other setdrift diff staging prod
```

A cluster with no context yet gets one from its cloud's CLI, for example `aws eks update-kubeconfig --name prod --alias prod`, `gcloud container clusters get-credentials prod` or `az aks get-credentials --name prod --resource-group platform`.

### What counts as a difference

Both sides are normalized the way `export` normalizes them, so server defaults, status and Secret values don't show up as differences, and Secrets compare by their keys. Each platform's own objects (EKS's, kind's) are not compared. Each cluster's own values never count either, its name, region and account (the AWS account, the Google Cloud project or the Azure subscription). When the two clusters are in different regions or accounts, two values bound to each one, like two subnet IDs or two Key Vault URLs, show as region-bound and differ by design, see [Values bound to a region or account](../output.md#values-bound-to-a-region-or-account). [What counts as a difference](../which-comparison.md#what-counts-as-a-difference) has the details, like why the same ECR image in two regions matches. Across clouds, what each cloud names its own way doesn't count either, like a storage class of the same tier or a ServiceAccount bound to each cloud's identity, see [Compare across clouds](#compare-across-clouds).

The annotations a [translation](translate.md#where-translations-go) keeps for itself, `setdrift.io/translation` on every object it applies, and `setdrift.io/source-class` on a class translated before v0.5.0, never count as one. A translation itself isn't a side `diff` takes, it's changes to an export, so `diff` says so and names the export to compare instead.

## Compare across clouds

When the two clusters run on different clouds (EKS, AKS or GKE), each cloud names some of the same things its own way. `diff` pairs them and sets them apart as each cluster's own values, so only a difference in what the clusters do counts. The count line names what it set apart, and the list of resources that differ only in each cluster's own values marks each one.

```
Comparing eks-prod with gke-dr
  eks-prod: eks
  gke-dr:   gke

2 in both: 0 identical, 0 differ, 2 differ only in each cluster's own values (name, region, account, storage class, load balancer settings)
```

Pairing is off when either side's platform isn't known with confidence, or when both sides are on one cloud. With `--translation-dir`, only features pair, and the translation's own groups sort the classes, annotations and identities it changed (see [Comparing across a translation](#comparing-across-a-translation)).

### Features across clouds

Each cloud names its service mesh, monitoring, ingress, load balancing, DNS and registry features its own way. `diff` pairs each feature the cluster profile lists with its counterpart on the other cloud, from the same feature table [`translate`](translate.md) uses. A feature and its counterpart are a pair and not a difference, so GKE's managed Prometheus on one side and Azure's on the other show nowhere. Istio pairs with Istio, with Cloud Service Mesh on GKE and with AKS's Istio add-on. DNS zones and registries made from the cluster pair too. ACK's Route 53 `HostedZone` pairs with Azure Service Operator's `DnsZone` and Config Connector's `DNSManagedZone`, and ACK's ECR `Repository` with Azure Container Registry's `Registry` and Artifact Registry's `ArtifactRegistryRepository`.

A feature whose counterpart the other side doesn't run is listed under **No counterpart on the other cloud**, with the other cloud's equivalent, or what to run there when it has none, and what doesn't carry over. It counts as a difference, like an object that names another platform's features.

A snapshot shows some counterparts only by objects a cluster may not have, like GKE Ingress without a BackendConfig, or not at all, like Amazon Managed Service for Prometheus, whose collector runs in AWS. When any counterpart is one of those, or a side read only some of the cluster, `diff` can't tell the other side doesn't run one. The feature is listed under **Counterpart not confirmed** and isn't counted. A snapshot taken by v0.6.1 or earlier doesn't record these features, so they're paired only when both snapshots are newer. Otherwise every component that release never listed, like ACK's Route 53 controller from a `HostedZone`, AKS's `coredns-custom` or EKS Auto Mode, is left out of the profile's components and network plugin, and the rest stay in. Cloud components that release listed under the upstream project's name, like GKE Dataplane V2 as `cilium` or the AKS Istio add-on as `istio`, are named as later releases name them, so they don't show as a difference. Cilium or Istio you run yourself keeps its name, so a change to it still shows.

### Storage classes

A claim's storage class, or a StatefulSet claim template's, pairs with the other side's when both are the same storage tier. `diff` reads the tier from the cluster's own StorageClass of that name, its provisioner and parameters, and otherwise from the class the side's cloud comes with by that name. A claim that names no class compares by its bound volume's class, each cluster's default, and pairs the same way.

| Tier | EKS (`type`) | AKS (`skuName`) | GKE (`type`) |
|---|---|---|---|
| `hdd` | `st1`, `sc1`, `standard` | `Standard_LRS` | `pd-standard`, `hyperdisk-throughput`, or none set |
| `general-ssd` | `gp3`, `gp2`, or none set | `StandardSSD_LRS`, `StandardSSD_ZRS`, `Premium_LRS`, `Premium_ZRS`, `PremiumV2_LRS`, or none set | `pd-balanced`, `hyperdisk-balanced`, `hyperdisk-balanced-high-availability`, `dynamic` |
| `premium-ssd` | `io1`, `io2` | | `pd-ssd` |
| `extreme` | | `UltraSSD_LRS` | `pd-extreme`, `hyperdisk-extreme` |
| `shared-file` | EFS (`efs.csi.aws.com`) | Azure Files (`file.csi.azure.com`) | Filestore (`filestore.csi.storage.gke.io`) |

Azure's Premium SSD (`Premium_LRS`) sets its performance by disk size, so it reads as general SSD, like `gp3`.

The classes each cloud comes with, which a claim can name without the cluster's own StorageClass in the snapshot.

| Cloud | Class | Tier |
|---|---|---|
| EKS | `gp2`, `gp3` | `general-ssd` |
| AKS | `managed-csi`, `managed-csi-premium`, `default` | `general-ssd` |
| AKS | `managed-csi-premium-v2` (from Kubernetes 1.35) | `general-ssd` |
| AKS | `azurefile-csi`, `azurefile-csi-premium` | `shared-file` |
| GKE | `standard-rwo` | `general-ssd` |
| GKE | `premium-rwo` | `premium-ssd` |

GKE's docs don't say what disk its `standard` class uses, so a claim of it gets a tier only from the cluster's own class in the snapshot.

Two tiers that differ count, and `diff` names both.

```
  shop/web PersistentVolumeClaim  (applied by hand)
      storage tier differs: gp3 is general-ssd in eks-prod, premium-rwo is premium-ssd in gke-dr
```

### Ingress and load balancer classes

An Ingress's class, by `ingressClassName` or the older `kubernetes.io/ingress.class` annotation, and a Service's `loadBalancerClass` pair when the feature table marks the controllers serving them as counterparts.

| Cloud | Controller | Ingress classes | Load balancer classes |
|---|---|---|---|
| EKS | AWS Load Balancer Controller | `alb` | `service.k8s.aws/nlb` |
| EKS | EKS Auto Mode load balancing | | `eks.amazonaws.com/nlb` |
| EKS | AWS cloud provider | | |
| AKS | Application Gateway for Containers | `azure-alb-external` | |
| AKS | Application Gateway Ingress Controller (AGIC) | `azure/application-gateway` | |
| AKS | Application routing add-on | `webapprouting.kubernetes.azure.com` | |
| GKE | GKE Ingress | `gce`, `gce-internal` | |
| GKE | GKE L4 load balancing | | `networking.gke.io/l4-regional-external`, `networking.gke.io/l4-regional-internal`, and their `-legacy` classes |

Each ingress class here pairs with each one on another cloud, and the load balancer classes pair between EKS and GKE. AKS has no load balancer class. An AKS Service with no class gets the Azure Standard Load Balancer, which pairs with the EKS and GKE load balancer classes, internal with `service.beta.kubernetes.io/azure-load-balancer-internal: "true"` and public without it. On EKS a Service still without a class gets the AWS cloud provider's load balancer, internet-facing by default, on any cluster. It pairs with GKE's L4 load balancing and AKS's Standard Load Balancer. The AWS Load Balancer Controller's webhook and Auto Mode set a class on a Service when it's created, so a Service without one is one neither took. The exception is a Service with `service.beta.kubernetes.io/aws-load-balancer-type` set to `external` or `nlb-ip` on a cluster running the controller, which the controller serves.

A class set on one side only pairs with the class the other side gets without one, when that's a counterpart or the same tier. A claim gets its bound volume's class, else the StorageClass the cluster marks default, else its cloud's default (`standard-rwo` on GKE, none on EKS, and on AKS `managed-csi`, which has the same disks as `default`, the class AKS marks default). An Ingress gets the IngressClass the cluster marks default, else `gce` on GKE, and a Service gets GKE's L4 load balancing on GKE, the Azure Standard Load Balancer on AKS and the AWS cloud provider's load balancer on EKS. EKS and AKS serve no Ingress without a class, so an ingress class set against them still counts. So does a default of another tier, a default the feature table doesn't pair, or a cluster whose classes mark none or several default. The exposure check below still applies.

### Load balancer annotations

An annotation on a Service or an Ingress that only one side sets, and that belongs to that side's cloud, is that cloud's load balancer setting and doesn't count.

| Cloud | Annotations |
|---|---|
| EKS | `service.beta.kubernetes.io/aws-load-balancer-*`, `alb.ingress.kubernetes.io/*` |
| AKS | `service.beta.kubernetes.io/azure-*`, `appgw.ingress.kubernetes.io/*` |
| GKE | `networking.gke.io/*`, `cloud.google.com/*` (like `cloud.google.com/neg`), `ingress.gcp.kubernetes.io/*`, `kubernetes.io/ingress.global-static-ip-name`, `kubernetes.io/ingress.regional-static-ip-name` |

An annotation of the other cloud still counts. An AWS annotation on a GKE Service has no effect there. An annotation no cloud owns, like ExternalDNS's, counts as on any comparison.

### Exposure

Setting apart a class or an annotation never hides an internal load balancer becoming public. When `diff` sets apart either on a Service or an Ingress, it reads each side's exposure, internal or external, from the exposure annotation, else the class's default, else the cloud's. An Ingress's is read by its controller's own rules. When those depend on something an Ingress doesn't show, like application routing's NginxIngressController or AGIC's controller-wide private IP, it can't be read. When they differ, or either side's can't be read, the load balancer counts. GKE's Ingress controller runs only while the cluster's HttpLoadBalancing add-on is on, so a GKE Ingress is read as public only when the snapshot's cloud inventory (`--cloud`) shows the add-on on. With it off the Ingress is served by nothing, and without the inventory its exposure can't be read and counts. A snapshot holds NginxIngressControllers and IngressClassParams only when the agent can read their API groups. If it can't, the snapshot's `UNREAD_GROUPS` finding names the groups, and an Ingress of application routing, or of an IngressClass that names IngressClassParams, can't be read and always counts.

```
  shop/web Service  (applied by hand)
      each cloud's load balancer settings: service.beta.kubernetes.io/aws-load-balancer-scheme in eks-prod; cloud.google.com/neg in gke-dr
      load balancer exposure differs: internal in eks-prod (service.beta.kubernetes.io/aws-load-balancer-scheme: internal), external in gke-dr (GKE's default)
      (load balancer) exposure: "internal" -> "external"
```

### Workload identity across clouds

Each cloud binds a ServiceAccount to a cloud identity with its own annotation.

| Cloud | Way | What binds it |
|---|---|---|
| EKS | IRSA | `eks.amazonaws.com/role-arn` on the ServiceAccount, tuned by `eks.amazonaws.com/sts-regional-endpoints`, `eks.amazonaws.com/token-expiration` and `eks.amazonaws.com/audience` |
| AKS | Azure Workload Identity | `azure.workload.identity/client-id` and `azure.workload.identity/tenant-id` on the ServiceAccount, and the label `azure.workload.identity/use` on the Pod |
| GKE | GKE Workload Identity | `iam.gke.io/gcp-service-account` on the ServiceAccount |

A ServiceAccount bound on both sides isn't a difference. Its annotations are set apart as each cluster's own values, the count line adds `workload identity`, and it's listed as `shop/orders ServiceAccount (identity bound on both sides)`. With `--format json` the change keeps the reason, like `identity bound on both sides: IRSA in eks-prod, Azure Workload Identity in aks-dr`, and SARIF leaves it out with the rest of each cluster's own values. Azure's Pod label, on a Pod or a Deployment's, Job's or CronJob's Pod template, is set apart the same way when the ServiceAccount the Pod runs as is bound on both sides. IRSA's tuning annotations are set apart only when the EKS side binds the ServiceAccount by IRSA's annotation.

A ServiceAccount bound on one side only counts, and `diff` says which side binds it and how.

```
  shop/orders ServiceAccount  (applied by hand)
      identity bound in eks-prod only (IRSA), aks-dr binds none
      metadata.annotations: {"eks.amazonaws.com/role-arn":"arn:aws:iam::111122223333:role/orders"} -> (none)
```

An EKS Pod Identity association, and a role GKE grants a ServiceAccount directly, live in the cloud rather than in the manifest. `diff` sees them only in a snapshot `export --cloud` took. There a ServiceAccount bound that way pairs with one bound on the other side, and one bound that way on one side only shows as the field `(identity) binding`, like `(identity) binding: "EKS Pod Identity" -> (none)`. When the side without a binding is an EKS or GKE snapshot taken without `--cloud`, the reason adds that its snapshot didn't read the cloud, so a binding there can't be seen.

## Comparing across a translation

After a migration with [`translate`](translate.md), `diff` with `--translation-dir` answers whether the new cluster is the old one, translated. It sorts every difference into one of six groups.

| Group | What's in it | Counted |
|---|---|---|
| Translated on purpose | What the translation changed, like a StorageClass's provisioner or a load balancer's annotation, and what it left out or added | No |
| Decided | What its `translate-decisions.yaml` covers, like an identity kept on the source cloud | No |
| Not moved by design | Secrets and objects holding redacted values, which SetDrift doesn't move, and jobs that ran once | No |
| Ran once | A Pod with no controller that doesn't restart, applied by the translation and gone from the target once it finished, since finished Pods aren't read | No |
| Already true of the source | Objects on the source that name another platform's features, there before the translation | No |
| A real difference | Anything else, with why, changed on the source after the export it was translated from, or differing on the target from the translation | Yes |

It tells them apart by lining up four versions of each object, the source as exported, the export translated, the source now and the target now, so it never guesses what the translation changed. With no real differences it says the target is the source, translated, and `--exit-code` fails only on real differences.

A decision only explains a difference while the target is as the translation made it, so a decided object changed on the target since is a real difference. When the target's objects were applied from another run of the translation, by the id in their annotation, `diff` says so and names the translation to apply.

The target is the side whose objects carry the translation's annotation, `setdrift.io/translation`. Given the other way around, `diff` swaps the sides and says so. A translation is one way, so `diff` never judges it backwards, a translation back is a translation of its own, with its own decisions.

## Examples

Two clusters, by their kubeconfig contexts.

```sh
setdrift diff east west
```

```
Comparing east with west

2 in both: 1 identical, 1 differ
Only in east: 0   Only in west: 1

Differ (1):
  shop/web Deployment.apps  (applied by hand)
      spec.replicas: 3 -> 5
      spec.template.spec.containers[web].image: "ghcr.io/example/web:1.4.2" -> "ghcr.io/example/web:1.4.3"

Only in west (1):
  shop, applied by hand: ConfigMap feature-flags
```

What changed in a cluster since an earlier export, and who changed it.

```sh
setdrift diff setdrift-export/snapshots/2026-11-16T090000Z-prod-000-7c1a.pb prod
```

One namespace, named differently on each side.

```sh
setdrift diff staging prod -n shop-staging --map-namespace shop-staging=shop
```

Two namespaces of one cluster, a canary against the main release.

```sh
setdrift diff prod prod --map-namespace shop=shop-canary
```

An export directory against the cluster it came from, when the directory has the cluster's name.

```sh
setdrift diff ./prod context:prod
```

In CI, fail the job when two clusters differ beyond their own values.

```sh
setdrift diff context:east context:west --exit-code
```

Every field, for a script or a report.

```sh
setdrift diff east west --format json
```

After migrating prod from EKS to GKE, the GKE cluster against the EKS one, through the translation.

```sh
setdrift diff eks-prod gke-prod --translation-dir ./prod-export/clusters/prod/translations/te2g
```

The same once the EKS cluster is gone, from the snapshot the export took.

```sh
setdrift diff ./prod-export/snapshots/2026-11-25T010605Z-prod-417-b03e.pb gke-prod --translation-dir ./prod-export/clusters/prod/translations/te2g
```

## Flags

### `--namespace`, `-n`

*list · default none*

Compares only these namespaces, named as `A` names them, and leaves out cluster-scoped resources (ClusterRoles, CRDs, StorageClasses) except the Namespace objects themselves. Repeat it or separate names with commas, as in `-n shop -n billing` or `-n shop,billing`.

With `--map-namespace`, `B` reads each mapped namespace by its own name, so `-n shop-staging --map-namespace shop-staging=shop` reads `shop-staging` in `A` and `shop` in `B`. For a live side only those namespaces are read, and for a snapshot or a directory the rest is set aside.

```sh
setdrift diff east west -n shop -n billing
```

### `--map-namespace`

*list · default none*

Pairs namespace `A_NS` in `A` with `B_NS` in `B`, written `A_NS=B_NS`, so their resources are compared with each other instead of each showing as in one side only. Repeat it for more pairs. A mapped namespace's name is also set apart as one of the cluster's own values, so a ConfigMap holding `shop-staging.svc` on one side and `shop.svc` on the other matches.

Each namespace in a pair must be on its side. A typo is an error that lists the namespaces the side has, rather than a comparison with an empty pair.

Comparing a cluster or snapshot with itself needs at least one pair, and with no `-n` only the mapped namespaces are read on each side.

```sh
setdrift diff staging prod --map-namespace shop-staging=shop --map-namespace billing-staging=billing
setdrift diff prod prod --map-namespace shop=shop-canary
```

### `--map-value`

*list · default none*

Sets apart a value that each cluster has its own of, written `A_VALUE=B_VALUE`, so fields differing only in it count as the clusters' own values, like their names and regions. Use it for what holds none of the cluster's name, region or account, like a registry host or a domain. Repeat it for more pairs.

Each value must be at least 3 characters, so a short one doesn't match inside other words. A value matches only with a character other than a letter or digit, or the string's edge, on each side, so `shop` doesn't match inside `shopping`.

```sh
setdrift diff east west --map-value harbor-east.acme.com=harbor-west.acme.com
setdrift diff staging prod --map-value staging.acme.com=acme.com --map-value mirror-staging=mirror
```

### `--format`

*text · default `text`*

`text` prints the summary shown above, for people. `json` prints every field of the comparison, for scripts and reports, with each side (its cluster, platform, region, account and capture time), each resource that differs with every differing field, those only in one side, and those that differ only in each cluster's own values. `sarif` writes the differences `--exit-code` counts as SARIF 2.1.0, for GitHub code scanning, each pointing at its manifest file when a side is a directory, and a feature without a counterpart naming the feature. See [Code scanning](../pipeline-integration/code-scanning.md). Anything else is an error.

```sh
setdrift diff east west --format json > diff.json
setdrift diff ./deploy context:prod --format sarif > setdrift.sarif
```

### `--exit-code`

*on/off · default off*

Sets the exit status by the result, for CI.

| Status | Means |
|---|---|
| `0` | The sides match, apart from each cluster's own values |
| `1` | They differ beyond those, or a feature has no counterpart on the other cloud |
| `2` | An error, like an argument that can't be read or a refused read |

Without it, `diff` exits `0` whatever it finds, and `1` on an error. Differences only in each cluster's own values (its name, region, account, a mapped namespace or a mapped value) never count.

```sh
setdrift diff context:east context:west --exit-code || echo "east and west have drifted"
```

### `--max-fields`

*number · default `5`*

How many differing fields the text output shows for each resource. The rest are counted (`... 3 more`), and `--format json` always has every field.

```sh
setdrift diff east west --max-fields 20
```

### `--kubeconfig`

*text · default none*

The kubeconfig file the contexts come from. Without it the `KUBECONFIG` variable is used, then `~/.kube/config`, and a path may start with `~`. Both contexts come from the same kubeconfig, see [Finding your contexts](#finding-your-contexts) for contexts in two files.

```sh
setdrift diff east west --kubeconfig ~/.kube/multi-region
```

### `--help`, `-h`

*on/off · default off*

Prints the command's help.

### `--translation-dir`

*text · default none*

Compares through a translation, its directory in the export (`translations/te2g`), so what it changed on purpose and what its decisions cover show apart and don't count, see [Comparing across a translation](#comparing-across-a-translation). It takes the translation itself, given an export it names the export's translations. The export needs the snapshot it took when it was written, which `--no-snapshot` leaves out.

```sh
setdrift diff eks-prod gke-prod --translation-dir ./prod-export/clusters/prod/translations/te2g
```

## Output

The text output names both sides, counts what is in both (identical or not) and what is only in one, then lists these.

- **Images -** How images were compared. When both sides are snapshots of live clusters that recorded the digests their Pods run, from `status.containerStatuses[].imageID` (an export with [`--full-list`](export.md#--full-list) reads Pods in full), each workload's containers compare by running digest too, so one tag pushed twice with different contents counts, as `running image digest of container <name>`. Otherwise only the reference each spec names, tag or digest, is compared, and the line says which side recorded no digests. In JSON it's `images.by`, `digest` or `reference`, with `images.why`.
- **Differ -** Each resource that differs beyond the clusters' own values, with who manages it on each side and up to `--max-fields` fields as `path: A -> B`. Secret values show as `(redacted)`.
- **Only in A, Only in B -** By namespace and manager. A resource `helm template | kubectl apply` deployed is applied by hand, see [Pipeline resources showing as unmanaged](../pipeline-integration/unmanaged-pipeline-resources.md).
- **Differ only in each cluster's own values -** Resources whose every difference is a cluster's name, region, account or mapped namespace, or a region-bound value, marked `(region-bound)`. Across clouds, each is also marked by what was paired, `(identity bound on both sides)`, `(storage class paired)`, `(ingress class paired)`, `(load balancer class paired)` or `(each cloud's load balancer settings)`, see [Compare across clouds](#compare-across-clouds).
- **No counterpart on the other cloud -** Each feature one side runs whose counterpart on the other cloud the other side doesn't, with the equivalent there and what doesn't carry over, counted. See [Features across clouds](#features-across-clouds).
- **Nodes -** The shape of each side's nodes (count, instance types, zones), shown but never counted as a difference.
- **Cluster profile -** How the two clusters differ as infrastructure, their cloud, region, network plugin and settings, pod and service ranges, kube-proxy mode, IP families, cluster domain, components, ingress and gateway classes by name, the default ingress class, CSI drivers, workload identity and node pools, shown but never counted as a difference. Across clouds these differ by design, and the components leave out the features `diff` pairs. Node pools show the pools on each side and, for a pool on both, its taints, labels and pod ranges. A pool's labels are the ones people set, without Kubernetes' and the platform's, so they're compared across clouds too, but only for pools with the same name. Across clouds pod ranges aren't compared, and a pool named differently but with the same taints as one pool on the other side is paired with it, shown as `node pool paired by taints`. Spot and GPU taints count as the same across clouds, so GKE's `cloud.google.com/gke-spot=true` matches AKS's `kubernetes.azure.com/scalesetpriority=spot`, and `nvidia.com/gpu=present` on GKE matches `nvidia.com/gpu` on EKS and `sku=gpu` on AKS. A pool whose nodes all carry a spot label counts as spot with or without the taint, since EKS labels spot nodes (`eks.amazonaws.com/capacityType=SPOT`, or `karpenter.sh/capacity-type=spot` with Karpenter and Auto Mode) and doesn't taint them. GKE's preemptible label `cloud.google.com/gke-preemptible=true` counts as spot too. So an EKS spot pool pairs with a spot pool on AKS or GKE, shown as `node pool paired by spot label`. A pool on both sides that's spot on only one shows as `node pool <name> spot`, on one cloud too, so an EKS node group moved from spot to on-demand shows. On one cloud a Karpenter NodePool isn't compared as spot, since it can launch spot and on-demand nodes with no change to its settings. A snapshot from an older version doesn't record classes, drivers, workload identity, node pools or pool labels, so they're compared only when both sides have them. One from before spot labels were read counts a pool as spot only by its taint, and a pool without a spot taint isn't compared as spot.
- **Counterpart not confirmed -** Each feature whose counterpart the other side's snapshot may not show, said the same way, shown but not counted.

When one side read less, some namespaces or a type it could not list, the other is limited to the same, so a resource shows as in one side only when it really is, never because it wasn't read. What was left out is named.

A side that read with `-n` doesn't read cluster-scoped types, so those are left out of both sides and the output names them, like `not compared: ClusterRole, ServiceCIDR, both read with -n`.

When the later snapshot was refused a type the earlier one listed, its resources aren't shown as deleted. They're listed under **Lost access since the earlier snapshot**, with where it was refused and how many the earlier snapshot had, and they don't count as differences. A snapshot from an older version doesn't record what it listed, so a refusal there shows only among what was left out.

## Permissions

For each live side, what [`export`](export.md) needs, `get` and `list` on what it reads. A snapshot or a directory needs none. Every verb is in [Kubernetes permissions](../permissions/kubernetes.md).

## See also

- [Choose a comparison](../which-comparison.md), when to compare across time or across locations
- [`export`](export.md), which saves the snapshots `diff` reads
- [`verify`](verify.md), whether an export applies cleanly to a cluster
- [Snapshots](../snapshots.md)
- [Failover readiness](../use-case-guides/failover-readiness.md), a daily gate between a primary and its failover cluster
- [Cloud features](../cloud-features/index.md), what a service mesh, managed Prometheus or node autoscaling becomes on another cloud

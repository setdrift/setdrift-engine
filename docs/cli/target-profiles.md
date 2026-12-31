# Target profiles

A target profile is a file in your repository that says what the target cluster is, so [`setdrift translate`](commands/translate.md) writes for that cluster instead of a typical one. It names the classes, registry, variant, region and account the target really has, what each of your source's values becomes, and any exceptions for single objects. Translate reads it with `--target-profile` and never guesses past it. Where the profile says nothing and a value can't be picked safely, translate stops and asks.

Without a profile, translate writes for a typical cluster of the target platform, and each class keeps its name with the target's driver.

## The three parts

| Part | Says | Shared across sources |
|---|---|---|
| `target` | What the target cluster is, its platform, variant, region, account, a class per storage tier, ingress classes and registry | Yes. The same `target` works for a move from AKS and a move from GKE |
| `map` | What a source value becomes, a StorageClass, a registry, a ServiceAccount's identity or a node pool | No, it's written for one source |
| `objects` | Fields to set or keep on one object | No |

### `target`

| Key | Value |
|---|---|
| `platform` | `eks`, `aks` or `gke`. It's the target when `--to` is left out |
| `variant` | The kind of cluster. EKS `auto-mode` (the default) or `standard`, AKS `azure-cni-overlay` (the default), `azure-cni` or `kubenet`, GKE `standard` (the default) or `autopilot`. For EKS it also sets the load balancer class a translation writes, Auto Mode's `eks.amazonaws.com/nlb` or the AWS Load Balancer Controller's `service.k8s.aws/nlb`. Each kind of cluster serves only its own, and a Service with the other's class stays Pending. Without `variant` or `loadBalancerClass`, a translation for EKS asks |
| `loadBalancerClass` | The load balancer class a translation writes on LoadBalancer Services. It's one the platform serves, or `none` for Services with no class, which the cluster's controller takes by their annotations, like the AWS Load Balancer Controller with `aws-load-balancer-type: external`, or the cloud's own controller. It wins within one cloud too. It can't be another kind of cluster's class than `variant` names, like Auto Mode's on a `standard` EKS cluster. `setdrift target-profile` writes the class all of an export's Services share when the platform serves it, or `none`, and leaves it out for a class of your own controller, like MetalLB's |
| `region`, `account` | Where the target runs. The account is an AWS account, a Google Cloud project or an Azure subscription. A move to another region or account lists each value bound to the source's, like a certificate's ARN |
| `zones` | The zones the target's nodes run in, like `["1", "2", "3"]` on AKS. A disk that attaches only to VMs in a zone, like AKS Premium SSD v2, is written only when the profile names them. Without them, gp3 becomes Premium SSD, whose performance goes by its size, and a class it gives less than at its claims' sizes asks `storage-floor` |
| `storage.<tier>` | The class the target uses for a tier, `hdd`, `general-ssd`, `premium-ssd`, `extreme` or `shared-file`, with `class`, and optionally `default: true` for claims that name no class and `required: true` |
| `noDefaultClass` | `true` when the target cluster has no default StorageClass, as EKS clusters come. A translation for EKS then adds a `general-ssd` class marked default for claims that name no class. Without it, and without a class marked `default: true` in `storage`, translate asks, since a default the overlay adds would serve every other claim in the cluster that names no class. It can't be `true` beside a class marked `default: true` |
| `ingress` | `className`, or `internalClass` and `externalClass` by exposure, and optionally `required: true` |
| `network` | The target's pod and Service ranges. `ranges: keep` creates the target with the source's, where the target can have them, and `ranges: assign` lets it choose its own. `pods` and `services` set a range of their own, checked against the target's limits. Without `network`, translate decides it in `translate-decisions.yaml`, `keep` by default (`assign` under `target-defaults`) |
| `registry` | The target's registry host, and path if any, like `123456789012.dkr.ecr.us-east-1.amazonaws.com`. It must be the target cloud's registry |

A class named in `target` is one the target already has. A source class of that tier is left out of the translation, and its claims move to the profile's class.

### `map`

| Key | Left | Right |
|---|---|---|
| `storageClasses` | A source StorageClass name, including one the export doesn't hold | A class the target has, or `keep` |
| `registries` | A source registry host, or host and path. The longest match wins, and the path is dropped from the copy | A registry of the target's cloud, `target` for `target.registry`, or `keep` to leave the images where they are |
| `identities` | A ServiceAccount, `namespace/name` | The target cloud's identity, `keep` or `none`. On EKS, `role/<name>` needs `target.account` |
| `nodePools` | A node pool a Pod template pins to by its pool label, like AKS's `kubernetes.azure.com/agentpool` | A pool the target has. Across clouds the pin moves to the target's pool label, and within one cloud it keeps its label and only the pool's name changes. A toleration keyed by the target's pool label follows the rename, across clouds too. A pool left out keeps its name. A Karpenter NodePool pin, `karpenter.sh/nodepool`, isn't renamed, since the NodePool keeps its name, and the README says so |

### `objects`

Each entry is keyed `Kind/namespace/name`, or `Kind/name` for a cluster-scoped object, with `set` (fields by dotted path and their values) and `keep` (fields copied from the source unchanged). A name the export doesn't have stops the translation.

## Which answer wins

The most specific answer wins, and nothing is guessed.

1. A choice in the overlay's `translate-decisions.yaml`
2. `objects`
3. `map`
4. `target`
5. The mode, for what the profile leaves unsaid
6. SetDrift's capability map

A `target` value marked `required: true` stops the translation when a `map` or `objects` entry disagrees with it, naming both, instead of letting the more specific one win.

No answer makes a Service, Ingress or Gateway more public than the source without asking. After every patch, translate reads each one as the target builds it, by every controller there that may serve it. When the source proves one internal, no profile setting makes it public. The target's internal setting is written, or it's left out where that can't be read as internal. Nothing is asked, and a note names the setting refused. Only `accept-public` for that one object in `translate-decisions.yaml` keeps it public. When the source doesn't prove it either way and an `objects` set or an ingress class may make it public, it's the `exposure-override` decision. An `ingress.internalClass` is used only where the target's own controllers read it as internal, like `azure-alb-internal` on AKS, which moves internal Ingresses there instead of leaving them out. An exposure value the target can't read, like a misspelled scheme, stops the translation. [Inputs that stop for a decision](commands/translate.md#inputs-that-stop-for-a-decision) has both.

## Modes

`--mode` says what translate does with what the profile leaves unsaid.

| Mode | Storage tier | Zone redundancy | Load balancer exposure | NetworkPolicies |
|---|---|---|---|---|
| `match`, the default | The same tier, promoted when the source's IOPS are above it | A decision when the target keeps disks in one zone | The same exposure | `require` by default |
| `target-defaults` | The target's default class, with none of the source's IOPS or throughput | One zone, the target's default, listed in what doesn't carry over | The target's default, except an internal load balancer is never made public, with nothing asked. Each public one made internal is named in the README | `accept-unenforced` by default |
| `source-floor` | The same tier or higher, never below the source's IOPS or throughput, or the baseline its disks got where it sets none, otherwise a decision | Redundant on the target where it can be at the source's floor, like GKE's regional persistent disk, otherwise a decision | The same exposure, otherwise a decision | `require`, with no default |

On GKE the class `target-defaults` writes is `standard-rwo`, the class a new cluster marks default. On AKS it's `managed-csi`, which has the same Standard SSD disks as `default`, the class AKS marks default. EKS marks none, so `target-defaults` writes gp3, its general-purpose class.

Every mode, `target-defaults` too, still asks about a StorageClass whose driver built cloud resources outside the cluster, like an Azure Files storage account (`storage-built`). The target needs its own storage set up, and no default can do that.

In every mode, an EKS export taken without `--cloud` asks about each ServiceAccount a workload runs as that names no IAM role, since an EKS Pod Identity association gives a role the export can't see. It doesn't ask when the export shows the source ran neither the Pod Identity Agent, which every association needs, nor EKS Auto Mode, which runs the agent on its own nodes. A GKE export taken without `--cloud` asks about these in every mode too.

This used to be asked under `source-floor` only. It's asked in every mode now because a missed association loses the role whatever the mode, so `match` and `target-defaults` would otherwise give the Pods no AWS identity without saying so.

A class, map entry or decision in the target profile comes before the mode. SetDrift can't see into a class the profile names, so when zone-redundant disks move to one, or keep a class by the same name with a `keep` map entry, `match` and `source-floor` ask `zone-redundancy/<class>`, and `target-defaults` lists in RESTORE.md that the class may keep each disk in one zone. The mode is recorded in `translation.yaml`, and a decision made in one mode is asked again in another.

## An example

acme/shop runs on AKS, and the same app runs on GKE. Both move to one EKS cluster. The `target` part is the same in both profiles, and only `map` differs. This is the profile for the move from AKS.

```yaml
apiVersion: setdrift.io/v1alpha1
kind: TargetProfile
metadata:
  name: eks-prod-from-aks
target:
  platform: eks
  variant: standard
  region: us-east-1
  account: "123456789012"
  storage:
    general-ssd: {class: gp3, default: true}
    shared-file: {class: efs-sc}
  registry: 123456789012.dkr.ecr.us-east-1.amazonaws.com
map:
  storageClasses:
    default: gp3
  registries:
    acmeprod.azurecr.io: target
  identities:
    shop/orders: role/shop-orders
  nodePools:
    userpool: shop-ng
```

The profile for the move from GKE has the same `target`, and this `map`.

```yaml
map:
  storageClasses:
    standard-rwo: gp3
    regional-rwx: efs-sc
  registries:
    us-docker.pkg.dev/acme-prod: target
  identities:
    shop/orders: role/shop-orders
```

Either way, the claims land on `gp3` and `efs-sc`, the images on `123456789012.dkr.ecr.us-east-1.amazonaws.com/shop/...`, and `shop/orders` on the role `shop-orders`. A Pod pinned to AKS's `userpool` is pinned to the node group `shop-ng`, and one pinned to a GKE pool keeps its pool's name. On GKE the role was granted to the ServiceAccount directly, so the export shows no trace of it, and the profile declares it. A source class with zone-redundant disks, like `skuName: StandardSSD_ZRS`, gets one more question, since gp3 is in one zone.

```sh
setdrift translate acme-shop-aks --target-profile eks-prod-from-aks.yaml
```

## When translate stops

Where a source is broken or hides something, translate stops and asks instead of picking a value. That covers a claim naming a class the export doesn't have, a shared claim the target would give a disk, zone redundancy the target keeps only by hand, and a GKE ServiceAccount whose identity the export can't see. [Inputs that stop for a decision](commands/translate.md#inputs-that-stop-for-a-decision) lists each, with its options. Many are answered once in the profile instead, like a missing class in `map.storageClasses`.

## Writing one

Write it by hand from the tables above, or start from [`setdrift target-profile`](commands/target-profile.md), which writes the profile of an export's cluster, for translating back to it. Translate checks a profile before it translates anything. An unknown key, a value the target platform can't have or a value that looks like a secret refuses it, with every problem listed. The profile is copied into the translation as `target-profile.yaml`, and `translation.yaml` records its name and hash.

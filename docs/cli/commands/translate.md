# setdrift translate

Writes an export for another platform, like an EKS export for GKE. The export's generic set stays as it is, and the translation is an overlay beside it, in `translations/<code>` (`translations/te2g` for EKS to GKE), with what that platform reads differently rewritten.

To export and translate in one step, give [`export`](export.md#--to) the same `--to`.

## Synopsis

```sh
setdrift translate <path-to-export> --to <platform> [flags]
```

## Where translations go

Each translation is in the export's `translations/<code>/`, named by its direction, `t`, the source platform's letter, `2`, the target's.

| Code | Translation |
|---|---|
| `te2g` | EKS to GKE |
| `te2a` | EKS to AKS |
| `tg2e` | GKE to EKS |
| `tg2a` | GKE to AKS |
| `ta2e` | AKS to EKS |
| `ta2g` | AKS to GKE |

A source on no known platform is `x`, like `tx2g`. The directory holds the overlay, its `translation.yaml` (from, to and when), README.md, RESTORE.md and `translate-decisions.yaml`. Every object the overlay applies carries the annotation `setdrift.io/translation` with the code and the translation's id, like `te2g-af990077`, so the target cluster's objects say which translation they arrived through. The id is a short hash of what the overlay applies, the same when translating again gives the same overlay and new when it doesn't, so `diff` and `verify` can tell a target applied from an earlier run of the translation. `diff` leaves it out of a comparison.

A translation isn't an export, and the two aren't interchangeable. Given a translation or the export's own platform set, `translate` says so and names the export to give instead. Exporting again keeps the translations and their decisions, and says to run `translate` again so each is in step with the new export.

## What it rewrites

Objects keep their kind, names and intent. Only what the target reads differently changes, and the overlay's README.md lists every change and why.

| What | On the target |
|---|---|
| StorageClasses of another platform's provisioner | The target's class of the same kind of storage, under the same name, so claims need no change. EKS gp3 becomes GKE's dynamic disk (Hyperdisk Balanced where the machine supports it, pd-balanced where not) or AKS Premium SSD v2, and the IOPS and throughput set on it carry over where the target's class takes them. The target keeps its own default class. EKS clusters come with none, so for EKS a class the source marked default stays the default. When claims name no class and none is, the translation adds a `general-ssd` class marked default only when the target profile says the cluster has no default class (`target.noDefaultClass: true`), noted in the README. Otherwise it asks, as `default-class`, since a default class is cluster-wide. On a cluster that already has one, Kubernetes gives each new claim that names no class the most recently created default, other teams' claims too. See [Mapping isn't always 1:1](#mapping-isnt-always-11-or-both-ways) |
| Load balancer Services | The exposure SetDrift reads on the source. Each platform defaults differently, so internal is written explicitly in the target's own setting. Public is written explicitly for EKS, and on AKS and GKE it's left to their default, which is public. A load balancer comes out public only when the source says public or takes its cloud's default with no class and no load balancer annotation SetDrift doesn't know, so any other class, type or annotation is a decision. A Service that names a class is read by that class's controller alone, so a GKE class keeps its own exposure whatever the annotations say. From EKS the cloud's default is a decision too when the source runs the AWS Load Balancer Controller or EKS Auto Mode, or when the export can't say because it didn't read the whole cluster with kube-system, since either gives such a Service its own class, which is internal by default. A value in another case than the cloud reads, like `True` for AKS's internal annotation, is a decision too. Check the address the target gives each one before you cut over. Another platform's load balancer class and annotations go, and its settings that don't carry over, like a certificate, a health check or a static address, are listed to set again by hand. Source ranges, from `spec.loadBalancerSourceRanges`, Kubernetes' own annotation or a range key like AKS's `azure-allowed-ip-ranges`, are written in `spec.loadBalancerSourceRanges`, the field every target reads, EKS Auto Mode included. From AKS, which lets in the field's ranges and the annotation's together, both are written. From EKS and GKE the field wins and the annotation counts only when the field is empty. A range that isn't a CIDR is left out, since AKS reads it as denying everything but the valid ranges and the other clouds refuse the list, and the Service is the `service-access` decision. A setting that narrows who can connect and has no equivalent on the target, like an AWS security group or an Azure service tag, is never listed as a setting. It's the `service-access` decision, below, and so is a load balancer annotation of the source's that SetDrift doesn't know, since it may narrow who connects. A Service whose load balancer served TLS on every port, like an EKS NLB with `aws-load-balancer-ssl-cert`, is the `https-only` decision on AKS and GKE, whose load balancers can't terminate TLS. For AKS, a Service with source ranges is the `source-ranges` decision. An idle timeout is named on its own, with its value and, for AKS and EKS, the target's annotation for it, and between AKS and EKS the README says how the default changes for a load balancer that sets none (4 minutes on AKS, 350 seconds on the NLB a translation for EKS writes) |
| Node pool, spot and GPU count labels in Pod templates, in `nodeSelector` and `nodeAffinity` | The target's labels, keeping the pool names unless the target profile's `map.nodePools` renames them, within one cloud too, with the toleration the target's spot taint needs. Within one cloud the pool label stays and tolerations keyed by it follow the rename. A Karpenter NodePool pin, `karpenter.sh/nodepool`, keeps its name, and the README says so. A GPU count, like Karpenter's `karpenter.k8s.aws/instance-gpu-count` on EKS, becomes `karpenter.azure.com/sku-gpu-count` on AKS and `cloud.google.com/gke-accelerator-count` on GKE, and back. EKS and GKE leave the label off nodes without GPUs. AKS's node auto-provisioning sets it to `0` there, and AKS's other node pools leave it off, so "no GPUs" from EKS or GKE becomes two terms on AKS, `In 0` or `DoesNotExist`, and AKS's `In 0` becomes `DoesNotExist`. Other node labels of another platform go, and so do the well-known labels whose values are the source's own (`topology.kubernetes.io/zone` and `region`, `kubernetes.io/hostname`), and the README says the placement was relaxed and what to ask for instead. A required node affinity term left empty would match any node, so the requirement goes as a whole |
| Instance type labels in Pod templates, `node.kubernetes.io/instance-type`, its beta, and AKS's `karpenter.azure.com/sku-name` | The well-known label with the target's nearest type by vCPUs, memory and architecture, from a table of each cloud's common general-purpose, compute-optimized, memory-optimized and burstable types. EKS `m5.large` becomes GKE `n2-standard-2` and AKS `Standard_D2s_v5`, and an arm64 type stays arm64. A close match has the same architecture and vCPUs, and memory within a quarter. A type the table doesn't list, or one with no close match, goes with a note saying what to ask for instead. So does any type in a translation for GKE Autopilot, which picks its own machines |
| Karpenter NodePool requirements, and vCPU, memory and family labels in Pod templates, between EKS and AKS | The target Karpenter's labels. Instance types map by shape as in Pod templates. `karpenter.k8s.aws/instance-cpu` and `instance-memory`, Auto Mode's `eks.amazonaws.com/instance-cpu` and `instance-memory`, and AKS's `karpenter.azure.com/sku-cpu` and `sku-memory` hold the same vCPU count and MiB, so only the key changes. An instance family becomes the target's families with the same kinds of types, so EKS `m7g` becomes AKS `D` and AKS `F` becomes EKS `c7i`. EKS gets Auto Mode's labels, or Karpenter's with a target profile for EKS standard. A requirement with no equivalent goes with a note, and a `minValues` the values left can't meet is lowered. The NodePool's `nodeClassRef` names the target's node class. That's Auto Mode's `NodeClass` named `default` and AKS's `AKSNodeClass` named `default`, which each cloud makes with its built-in NodePools. On EKS standard it's an `EC2NodeClass` of the same name, which EKS doesn't come with. The README says to create it, with its role and its subnet, security group and AMI selector terms. Within EKS, between Auto Mode and standard, the class stays |
| Another cloud's controller finalizers, like the load balancer controllers', Karpenter's node classes' or Filestore's | Removed, since no controller on the target would ever remove them, each listed in the README with its object and why. A finalizer the target's controllers also write, like `karpenter.sh/termination` between EKS and AKS, stays, and so does every one within one cloud |
| Another platform's annotations and labels, on any object and Pod template | Removed when nothing on the target reads them, each listed in the README. A label that any selector in the export selects on stays, with a note, so no workload, Service, NetworkPolicy (Kubernetes, Cilium or Calico), PodDisruptionBudget or affinity term stops matching. Tooling outside the export that selects on a removed label stops matching. A removed key doesn't come back on a round trip, so translate back from the original export instead. Workload identity keys are left to the identity translation, and noted when it keeps no identity |
| Ingresses of another platform's controller | The target's controller, with internal kept internal and public kept public, written explicitly (GKE's `gce-internal` class, the ALB's `internal` scheme). An Ingress belongs to the controller its IngressClass names, whatever the class is called, when the export holds that IngressClass. Without it, only a class the controller's own install creates, like the AWS Load Balancer Controller chart's `alb`, is recognized, and an Ingress of any other class is left as it is. GKE's controller reads only the `kubernetes.io/ingress.class` annotation, and serves an Ingress naming no class at all as public, so that one moves too. GKE's controller runs only while the cluster's HttpLoadBalancing add-on is on. With the add-on off, its Ingresses, of class `gce` or naming none, are served by nothing and stay as they are. An export without `--cloud` can't show the add-on, so a public one moving to another cloud is a decision that takes internal until you choose external. Within GKE it stays as it is. Its exposure is read by that controller's own rules. On EKS an IngressClassParams scheme wins over the scheme annotation, across the whole IngressGroup. AGIC reads `use-private-ip` values like `True` and `1` as true, and application routing goes by its NginxIngressController's load balancer. An Ingress is public only when those rules say so for certain. When it depends on a setting the export doesn't hold, like AGIC's controller-wide private IP, its class is a decision. On EKS the decision is per IngressGroup, since its Ingresses share one load balancer, and it's asked when an IngressClass or its IngressClassParams is left out of the export, or the group's schemes conflict. So with `export -n`, which leaves out cluster-scoped objects, every Ingress of the AWS Load Balancer Controller on a named class is asked about. EKS Auto Mode doesn't read the `group.name` annotation, so its groups come only from IngressClassParams, and each is its own decision, apart from a Load Balancer Controller group of the same name. An Ingress naming no class that no controller in the export serves is a decision for GKE, which would serve it as public. The AWS Load Balancer Controller's `--default-load-balancer-scheme` flag isn't in an export, so an Ingress with no scheme is taken as internal, its default. An empty scheme or an invalid group name, in the `group.name` annotation or an IngressClassParams `group.name`, like an empty one or one with capitals or underscores, is one the controller refuses, so it builds no load balancer and that's asked too. EKS Auto Mode's docs don't say how it treats such a name in its IngressClassParams, so that's asked as well. Source ranges, like the ALB's `inbound-cidrs` or its IngressClassParams `inboundCIDRs`, are written in the ALB's `inbound-cidrs` on EKS. Anything else that narrows who can connect, like a WAF, a sign-in, a security group or GKE's Cloud Armor and Identity-Aware Proxy through a BackendConfig, is the `ingress-access` decision, below, and so are source ranges on a target with no key for them or that aren't CIDRs. Each field of an Ingress's IngressClassParams is read. A WAF or prefix list there is the `ingress-access` decision too, and a field that only configures the load balancer, like its tags or subnets, is listed to set again by hand. A field SetDrift doesn't know may narrow who connects, so it's the `ingress-access` decision as well. A WAF set to `none` puts no web ACL on the ALB, so it isn't asked about. IngressClassParams or a BackendConfig the export doesn't hold, like the params of an export with `-n`, or a `backend-config` reference that doesn't parse, may narrow who connects, so it's the `ingress-access` decision too. So is an `alb.ingress.kubernetes.io/` annotation SetDrift doesn't know, on the Ingress or on a backend Service. A rule that forwards to one Service reads the ALB's sign-in keys off that Service as well, the Service's value winning, so each rule's sign-in counts. A rule naming `use-annotation` forwards as its `actions.<name>` annotation says, and one forwarding to a single Service reads that Service the same way. A backend Service the export doesn't hold, or an action that's missing or doesn't parse, may narrow who connects, so it's the `ingress-access` decision too. The Ingresses of an IngressGroup share one load balancer, so what any member sets for the whole of it counts for every member, like its WAF, its source ranges and its redirect, while a member's sign-in and conditions count only for its own rules. Members whose source ranges differ build no load balancer, so that's asked too. An Ingress that refused plain HTTP or redirected it to HTTPS, like GKE's `kubernetes.io/ingress.allow-http: "false"` or an ALB or AGIC `ssl-redirect`, is written so on the target. The ALB's listeners are worked out the way its controller does, from the annotations and the IngressClassParams together. So a certificate with no `listen-ports`, from `certificate-arn`, `create-acm-cert` or the params' `certificateArn`, makes it HTTPS only, and the params' `sslRedirectPort` redirects. A GKE Ingress's FrontendConfig with `redirectToHttps` redirects, and its `sslPolicy` is noted to set again by hand. A FrontendConfig the export doesn't hold, or one with a field SetDrift doesn't know, may redirect, so it's the `https-only` decision, HTTPS only by default, and so are IngressClassParams the export doesn't hold. Another platform's FrontendConfig is read and then left out. HTTPS only is written with the ALB's `listen-ports` and `ssl-redirect` on EKS and `allow-http: "false"` on GKE. AKS has no key for it, so there it's the `https-only` decision. On EKS an Ingress whose backends aren't all NodePort or LoadBalancer Services gets `target-type: ip`, and the backend protocol and health check path the source set, like AGIC's `backend-protocol` and `health-probe-path` or GKE's `app-protocols`, are written in the ALB's keys. For EKS Auto Mode, which comes with no IngressClass, the translation adds IngressClass `alb` and IngressClassParams `alb` with ip targets. Within EKS, an Ingress of the AWS Load Balancer Controller keeps its class. Auto Mode's controller reads the Load Balancer Controller's keys except those AWS lists as not supported, the `group.name`, `waf-acl-id`, `web-acl-id`, `create-acm-cert`, `dry-run-plan` and `acm-pca-arn` annotations and the params' `sslRedirectPort`, `wafv2AclArn` and `wafv2AclName`, and it reads the params' `certificateArn`, `PrefixListsIDs`, `subnets.tags` and `listeners[].listenerAttributes` only by the names `certificateARNs`, `prefixListsIDs`, `subnets.matchTags` and `listeners[].attributes`. An Ingress that sets any of those is, in a translation for Auto Mode, the `ingress-access` decision, `leave-out` by default. Losing `group.name` gives the Ingress a load balancer of its own, which keeps all it sets itself, so that's a note in the README, and when the group's scheme differs from the one it would get alone, the group's is written on it. It's the decision when another member of its group sets something for the whole load balancer, like a WAF, source ranges or a redirect, or when the group's scheme can't be read for certain. A group can span namespaces, so it's the decision too unless the export holds every Ingress, a capture of the whole cluster that read Ingresses in every namespace. Without a target profile naming a variant, the README says Auto Mode was assumed. Another platform's IngressClassParams is read and then left out. The other settings of the old load balancer, like certificates and health checks, are listed to set again by hand. For AKS translate writes Application Gateway for Containers' public class, `azure-alb-external`, so an internal Ingress for AKS is a decision. AKS can serve one privately, through Application Gateway for Containers' `azure-alb-internal` class (in preview), an internal controller of the application routing add-on, or the Application Gateway Ingress Controller's private IP, each set up on the cluster first |
| IngressClasses of another platform's controller | Left out, the target's controller installs its own |
| VolumeSnapshotClasses | The target's block storage driver. Their parameters are the old driver's own and go, and translating back restores them |
| SecretProviderClasses | The target's provider, keeping the secret names (renamed where the target's secret manager doesn't allow a character, like `/`, and without the six characters Secrets Manager adds to an ARN) and the file each is mounted as, so the app and the class's `secretObjects` find them. A secret split into a file per top-level JSON key, AWS's `jmesPath` or Google Cloud's `extractJSONKey`, stays split where the target's provider can do it. A secret listed more than once is written as the target's provider takes it, one AWS object per file with its keys on one of them. Each file keeps its permission (`filePermission`, or Google Cloud's `mode`). Its own settings, like the vault name or project, are left to fill in. A pinned version, an SSM parameter, a Google Cloud regional secret or Parameter Manager parameter, or a Key Vault key or certificate is said in a note. SetDrift never copies the values |
| What a cloud identity may do, from the export's `platform/<cloud>/identities/` | For an identity that moves to the target cloud, a template in the overlay's `identities/` with the target's equivalent of the source's permissions, as the target's own IAM policy or custom role, and a placeholder for each resource. Only what SetDrift maps comes over (reading, listing, writing and deleting objects, reading secrets, encrypting and decrypting with keys), never more than the source grants, and the README lists the rest, each with why, like a condition or a wildcard. SetDrift assigns no IAM |
| Pods using a cloud identity kept on the source | The projected token and settings that cloud's webhook gives on its own platform, so its SDK works unchanged from the target. The token's audience and lifetime follow the ServiceAccount's and Pod's annotations as the webhook reads them, and containers the Pod's `skip-containers` names get nothing. A role from an EKS Pod Identity association, which `--cloud` reads, is the one kept, since it wins over an IRSA annotation, and RESTORE.md's trust for an IRSA role names the token's audience, the ServiceAccount's `eks.amazonaws.com/audience` where it sets one. An Azure identity's `AZURE_AUTHORITY_HOST` is written as Azure's public cloud, with a note to change it for a sovereign cloud |
| Objects that manage real cloud resources, from the export's `cloud-resources/` | A decision for each, below. Kept with the source cluster, left out, or for a bucket, written as the target's own bucket (an ACK `Bucket`, a Config Connector `StorageBucket`, or an Azure Service Operator storage account and container), new and empty, with the name, versioning and public access block carried over. What doesn't carry over, like tags or lifecycle rules, is listed to set by hand, and its location (and on Azure, its resource group) is left to fill in |
| Karpenter's AWS install, its controller and the objects of its Helm release, its CRDs, EC2NodeClasses and NodePools | On AKS and GKE, the `node-provisioner` decision, below. Left out either way, since nothing there runs the AWS controller or launches EC2 instances |
| A service mesh's or monitoring feature's objects, like a `ControlPlaneRevision`, Istio's `VirtualService`, a `PodMonitoring` or a `ServiceMonitor` | Translated as any other object. The README names the target's equivalent, or what to run where it has none (EKS has no managed service mesh, and AWS App Mesh is retired), and what doesn't carry over to it, like rules that live in the target cloud's API. See [Service mesh](../cloud-features/service-mesh.md) and [Managed Prometheus](../cloud-features/monitoring.md). A gap about some versions of a component, like ExternalDNS below 0.22, is left out when the source runs another, and said when the profile couldn't read its version |
| An ingress or load balancer controller's own objects, like the AWS Load Balancer Controller's `TargetGroupBinding`, GKE's `BackendConfig` or `GCPBackendPolicy`, Application Gateway for Containers' `IngressExtension` or the application routing add-on's `NginxIngressController` | A decision, like any object of another platform's API group. The README names the target's controller and where each object's settings go there, like the AWS Load Balancer Controller's Ingress annotations, and what has no counterpart |

The overlay also holds its own RESTORE.md, the cross-cloud version of the export's. It says what comes over and what doesn't (a volume's data, since the target can't attach the source's disks, comes over separately, and a cloud resource kept with the source stays there, with the setting that keeps it if that cluster's object is ever deleted). It also has the Kubernetes version check, turning on network policy enforcement when the source enforced its NetworkPolicies, the commands that make a kept identity's cloud trust the new cluster, and when to apply.

For AKS, its first step is the `az aks create` command for the new cluster, written from the source's shape: the same Kubernetes minor version, as many nodes of the size the source's were (each node's vCPUs and memory, with the command that lists Azure's VM sizes of it), the same Service range and DNS address so whatever names one keeps working, network policy enforced with Cilium when the source enforced it, and an OIDC issuer when identities are kept on their cloud. You fill in the names, choose the VM size, and run it. EKS and GKE targets create their cluster as their docs say, for now.

Images in another cloud's registry (ECR, Azure Container Registry, Artifact Registry or Container Registry) get a step of their own, since the target can't pull them without that cloud's credentials. It has the commands that copy each one to the target's registry, `az acr import` for AKS and `crane copy` for EKS and GKE, signed in to the source registry with its cloud's CLI, and the `images:` entries to add to the overlay's `kustomization.yaml` so the Pods pull the copies. You run the commands with your own credentials; SetDrift never copies an image itself. Images in public registries, like `public.ecr.aws` or Docker Hub, are pulled as they are.

## Mapping isn't always 1:1, or both ways

**A translation is the closest equivalent the target has, not always an exact one, and the more a setting is tuned to its cloud, the less of it carries over.** Clouds don't offer the same things, a disk type one has another doesn't, a setting one reads another ignores. translate never drops a setting silently. What doesn't carry over is listed in the overlay's README.md, under "Before you apply", and what's lost outright is in bold in RESTORE.md's "What comes over, and what doesn't". Read both before applying. What comes over as it is but needs something on the target is noted there too: images from a registry SetDrift doesn't know (map it in the target profile's `map.registries`), an Ingress whose class no cloud provides, like `nginx`, whose controller must run on the target, and a RoleBinding or ClusterRoleBinding whose User or Group subject is an identity only the source cloud resolves (an IAM role or user ARN from EKS, an Entra ID object ID or user principal name from AKS, a Google account, Google service account or Google Group from GKE). Such a binding applies cleanly on another cloud and grants access to no one, so the README names each subject and its identity type. The binding is copied as it is, since which target identity matches each subject is your call, and SetDrift never defines IAM. A translation within one cloud keeps them working, and ServiceAccount subjects and `system:` names are in-cluster, so they get no note. The README's "Defaults you inherit" section lists what a new cluster of the target does on its own, its default StorageClass, the exposure of a load balancer or Ingress that doesn't say, whether it enforces NetworkPolicies, and the ranges it chooses, for anything the translation doesn't set and for what you add later.

Translating back is a translation like any other. A translation doesn't remember where it came from, and nothing an earlier translation wrote changes it: [`setdrift target-profile`](target-profile.md) writes the profile of an export, with each class's driver and parameters and each load balancer's certificate and health check, and translating back with it restores them exactly, whatever was lost on the way. What the profile doesn't record takes the target's shape. Without one, and one way, each step gets only what its target offers. A class translated by a version before v0.5.0 carries the annotation `setdrift.io/source-class`. translate removes it unread, and `setdrift target-profile` ignores it too. The table below is storage between EKS and AKS, and some to GKE.

| Source class | On the target | Comes over |
|---|---|---|
| EKS gp3, with its IOPS and throughput | AKS Premium SSD v2 | The same numbers, both clouds set them the same way (3,000 IOPS and 125 free, up to 80,000 and 2,000). Premium SSD v2 is offered in some regions only, and in most regions with zones it attaches only to zonal nodes |
| EKS io1 or io2 | AKS Premium SSD v2 with its IOPS, or Ultra Disk above 80,000 | Exactly, up to each disk's limit |
| AKS Ultra Disk | EKS io2 with its IOPS | Up to io2's 256,000 IOPS, capped and said above that |
| AKS Premium SSD (v1) or Standard SSD | EKS gp3 | As the same or better, AWS's cheapest SSD is faster than Standard SSD, and Premium SSD (v1) sets its speed by size, which gp3 doesn't |
| AKS Standard HDD | EKS st1 when every claim of the class is at least 125 GiB, st1's smallest, otherwise gp3 | As the closest that works, st1 is built for throughput, and a smaller claim would fail on it |
| AKS zone-redundant disks (ZRS) | EKS gp3 | **Not their zone redundancy.** An EBS volume is in one zone, so a zone outage takes it down. translate stops for you to choose `multi-az`, which lists replicating the data across zones yourself in RESTORE.md, in bold, or `single-zone` |
| EKS gp3's IOPS and throughput, to GKE | GKE's dynamic disk, with its IOPS and throughput | Exactly on Hyperdisk Balanced (3,000 IOPS and 140 MiB/s free, up to 160,000 and 2,400). A node that can't attach Hyperdisk gets pd-balanced, which doesn't take them |
| AKS Ultra Disk, to GKE | GKE Hyperdisk Extreme with its IOPS | Up to its 350,000 IOPS, capped and said above that. Hyperdisk Extreme's throughput can't be set |

Settings outside a class's kind, like EBS's `encrypted` or a KMS key, don't carry over to another cloud and are listed to set by hand, with a key of the target cloud's. The CSI settings every driver reads, like `csi.storage.k8s.io/fstype`, carry over as they are.

## Decisions

What has no 1:1 equivalent is a decision, kept in `translate-decisions.yaml` in the overlay's directory. Each entry says what the feature is and its options.

| Choice | Means |
|---|---|
| `keep-source` | Keep using the source cloud's service, like an AWS IAM role through federation, or for an object that manages a cloud resource (an ACK Bucket), leave it to the source cluster |
| `equivalent` | The target's nearest equivalent, where SetDrift knows one |
| `leave-out` | Leave it out of the translation |
| `require` | For the export's network policies, the default. `setdrift verify` fails on a target that doesn't enforce them |
| `accept-unenforced` | For the export's network policies, in an emergency. `setdrift verify` passes on a target that doesn't enforce them, and says so loudly every run. The policies are applied either way |
| `shared-file` | For a shared claim, the target profile's shared-file class |
| `as-is` | For a shared claim, its class as the source has it |
| `multi-az` | For zone-redundant disks, keep the data in several zones yourself, listed in RESTORE.md |
| `single-zone` | For zone-redundant disks, accept the target's disks in one zone |
| `none` | For a ServiceAccount whose cloud identity the export can't see, it uses none |
| `below-source` | For a class that sets IOPS per GiB, in any mode that carries performance, write the target's class at its own IOPS. Under `--mode source-floor`, for a class no target tier matches, write it below the source's IOPS or throughput |
| `keep` | For the network ranges, create the target with the source's pod and Service ranges where it can have them. The default, except under `--mode target-defaults` |
| `assign` | For the network ranges, let the target choose its own |
| `internal` | For a load balancer or Ingress, keep it off the internet |
| `external` | For a load balancer or Ingress, make it public |
| `ranges-only` | For a Service with source ranges moving to AKS, let only the ranges in, keeping out the rest of the VNet. The default |
| `with-network` | For a Service with source ranges moving to AKS, let the VNet and peered VNets in too, AKS's own default |
| `allow-plain` | For a Service or Ingress that refused plain connections on the source, serve them on a target that can't refuse them |

A choice must be one its entry offers, and translate refuses a file it can't read, saying what's wrong. A decision for something the export no longer has, like an object deleted since, is dropped, and translate says so.

Each decision records what it was made on, a fingerprint of the source object in `basis` (for NetworkPolicies, the engine and the policies). When the source changes under a choice you made, like a kept identity's role or a policy added since an `accept-unenforced`, translating again doesn't carry the choice over. It stops and asks again, with your earlier choice in `previous`. A default you never changed is taken again, and translate says the source changed under it. Exporting again doesn't do this by itself, so after exporting, translate again, and `verify` and `diff` say when a translation is older than its export.

Where there's a safe default, like `keep-source` for a cloud identity or an External Secrets store, or `require` for NetworkPolicies the source enforced, translate takes it and lists it. Where there isn't, like an object that creates cloud resources, translate stops and writes the file for you to fill in. Run translate again after choosing, and your choices carry over to every later run.

### Other policy kinds

Policy kinds only some engines enforce, like `CiliumNetworkPolicy` or Calico's `GlobalNetworkPolicy`, get an entry each when the source enforced them, named `network-policy-enforcement/` followed by the kind and its group. Its options are `require`, the default, `accept-unenforced` and `leave-out`, which takes the kind's objects out of the translation. [`setdrift verify`](verify.md#other-policy-kinds) lists the kinds and their engines. On AKS, a required Cilium kind has the `az aks create` command turn Cilium on.

```yaml
- feature: network-policy-enforcement/CiliumNetworkPolicy.cilium.io
  options: [require, accept-unenforced, leave-out]
  default: require
  choose: leave-out
```

The overlay's RESTORE.md has a step listing each kind kept and the engine to run for it. A kind the source ran no engine for, or one SetDrift doesn't know, gets a note instead of a decision.

### Node provisioning

When the export has Karpenter's AWS provider (an EC2NodeClass, its CRD or the `public.ecr.aws/karpenter/controller` image) and the target is AKS or GKE, the `node-provisioner` entry decides what replaces it. The whole install is left out either way, the controller with the objects of its Helm release, Karpenter's CRDs, the EC2NodeClasses and the NodePools. Its options are `equivalent`, the default, and `leave-out`.

- `equivalent` says how to turn on the target's own node auto-provisioning in the README. On AKS, that's AKS's managed Karpenter, and the `az aks create` command in RESTORE.md gets `--node-provisioning-mode Auto`. On GKE, it's the `gcloud container clusters update --enable-autoprovisioning` command, with limits to fill in. The README names each NodePool left out, to write again for the target, and on AKS gives its requirements as AKS's Karpenter reads them.
- `leave-out` only leaves it out, for a target that scales its nodes another way.

A NodePool with no sign of the AWS provider, like one for AKS's own Karpenter, gets no entry. Within EKS, the install stays as it is. [Node autoscaling](../cloud-features/node-autoscaling.md) has what each cloud runs in its place.

### Network ranges

When the export's snapshot has the source's pod and Service ranges, the `network/ranges` entry decides the target's, `keep` or `assign`, unless the target profile's `target.network` says. A kept range the target can't have, like a pod range on EKS, whose pods take VPC addresses, is left for the target to assign, with a note. A range the export didn't find, like the Service range of an export with `-n` from a cluster older than Kubernetes 1.33, is said to be not found. The README's "Network ranges" section has the ranges and the create flags for them, each address the export names inside the source's ranges (in NetworkPolicies, Services and ConfigMaps), and a checklist for what outside the cluster names them. On AKS, the `az aks create` command in RESTORE.md takes the ranges from this choice. `translation.yaml` records them, so [`setdrift verify`](verify.md#network-ranges) can say what changed.

### Who can connect

These entries have a safe default, so translate takes it and lists it. Choose another in the file to change it.

| Input | Entry | Options |
|---|---|---|
| A load balancer Service with a setting that narrows who can connect and no equivalent on the target, or an annotation of the source's SetDrift doesn't know | `service-access/<namespace>/<name>` | `internal`, the default, `external` or `leave-out`. A Service internal on the source isn't offered `external` |
| An Ingress with a setting that narrows who can connect and no equivalent on the target, or an IngressClassParams field SetDrift doesn't know | `ingress-access/<namespace>/<name>` | `internal`, the default, `external` or `leave-out`. An Ingress internal on the source isn't offered `external` |
| An Ingress of the AWS Load Balancer Controller, translated within EKS for Auto Mode, that sets what Auto Mode's controller doesn't read | `ingress-access/<namespace>/<name>` | `leave-out`, the default, or `accept-unenforced`, which keeps it as it is |
| A Service whose load balancer served TLS on every port, moving to AKS or GKE, or an Ingress that refused plain HTTP, moving to AKS | `https-only/Service/<namespace>/<name>`, `https-only/Ingress/<namespace>/<name>` | `leave-out`, the default, or `allow-plain` |
| An Ingress whose FrontendConfig may redirect plain HTTP but isn't in the export, or sets a field SetDrift doesn't know | `https-only/Ingress/<namespace>/<name>` | `equivalent`, the default, which writes it HTTPS only, or `allow-plain`. On AKS it's `leave-out` or `allow-plain`, as above |
| A Service with source ranges moving to AKS, which lets in its VNet beside them unless told not to | `source-ranges/<namespace>/<name>` | `ranges-only`, the default, which writes `service.beta.kubernetes.io/azure-deny-all-except-load-balancer-source-ranges: "true"`, or `with-network` |
| A Pod or Pod template with AKS's `kubernetes.azure.com/enable-default-deny` label, which denies its traffic with no NetworkPolicy object, but only on Windows nodes in SwiftV2 node pools, those labeled `kubernetes.azure.com/podnetwork-multi-tenancy-enabled` | `default-deny/<kind>/<namespace>/<name>` | `equivalent` or `accept-unenforced`. `equivalent` adds a NetworkPolicy `<name>-<kind>-default-deny` denying the ingress and egress of the Pods with the label and the Pod's other labels. The default is never what breaks a Pod that worked on the source. It's `accept-unenforced` for Pods shown to run off Windows, by `nodeSelector`, required node affinity or the RuntimeClass they name, and for a source with no Windows SwiftV2 nodes, where the label did nothing, which the README notes. It's `equivalent` for Pods pinned to Windows SwiftV2 nodes, by the SwiftV2 label or on a source whose Windows nodes are all SwiftV2. A Pod with SwiftV2's `kubernetes.azure.com/pod-network` or `pod-network-instance` label may take a network interface of its own, which AKS doesn't read the label for, so it has no default. Neither does a Pod pinned to the SwiftV2 label on a source with no such nodes. A source with such nodes and a Pod not pinned to them, or a snapshot that didn't read the nodes, like one an earlier version took or an export with `--no-snapshot`, has no default, and the decision lays out both outcomes |

Only the source's own keys count. Another cloud's keys on a Service or Ingress didn't narrow anything on the source.

### Inputs that stop for a decision

Where a source is broken or hides something, translate stops and asks instead of picking a value that could be wrong:

| Input | Entry | Options |
|---|---|---|
| A claim names a StorageClass the export doesn't have, and no cloud has a built-in class by that name. Claims that name no class from AKS ask it too when the snapshot records the source's default class in a form SetDrift can't read | `claim-class/<class>` | `keep-source` (create the class on the target yourself) or `leave-out`, or name its class in the target profile's `map.storageClasses` (`keep` if the target has one by that name) |
| A shared (`ReadWriteMany`) claim on a disk class | `shared-claim/<namespace>/<name>` | `shared-file` when the target profile names that class, `as-is` or `leave-out` |
| Claims that name no class, on EKS, whose clusters come with no default class, when the export marks none default and the target profile doesn't say | `default-class` | `add-default` (the translation adds a `general-ssd` class marked default) or `as-is` (the cluster's own default class serves them, and with none they stay Pending), or say it in the target profile, `target.noDefaultClass: true` for a cluster with none, or `default: true` on the class in `target.storage` that is its default |
| A StorageClass with the name of a class the target's clusters come with, like `premium-rwo` or `standard` for GKE, whatever its driver, that isn't that class. It is that class when it has the class's own driver and parameters, or another cloud's stock class of the same kind of storage, and every other field, like `reclaimPolicy`, `volumeBindingMode`, `mountOptions` or the default-class annotation, is unset, at Kubernetes' default or the target class's own. The addon manager's labels, `addonmanager.kubernetes.io/mode` and `kubernetes.io/cluster-service`, which AKS puts on its classes, don't count | `builtin-class/<class>` | `leave-out` (its claims get the target's own class). The entry names what differs. There's no default, since the overlay can't write over the target's class, and leaving it out drops what it sets of its own. To keep its storage, rename the class and its claims in the source and export again |
| LoadBalancer Services, in a translation to EKS from another cloud, when the target profile names neither `variant` nor `loadBalancerClass`. Translations to AKS and GKE, and within EKS, don't ask | `load-balancer-class` | One of EKS's kinds of cluster, `auto-mode` (`eks.amazonaws.com/nlb`) or `standard` (`service.k8s.aws/nlb`), or `none`, for a cluster whose controller takes Services by their annotations. The entry names the Services. Each kind of EKS cluster serves only its own class, and a Service with the other's stays Pending with no error |
| A shared claim that names no class | `shared-claim/<namespace>/<name>` | `shared-file`, the default when the target profile names that class, or `leave-out`. None is asked when the profile makes it the default class |
| Zone-redundant disks the target keeps in one zone | `zone-redundancy/<class>` | `multi-az` or `single-zone` |
| A StorageClass whose `allowedTopologies` pins its disks to the source's zones, on a move to another cloud. Zone keys and zone names differ by cloud, so its claims would stay `Pending`. `--mode target-defaults` takes the pin off without asking | `storage-zones/<class>` | `leave-out`, which takes the pin off. Add it back by hand with the target's zone names if the disks must stay in some zones |
| A ServiceAccount a workload runs as, with no cloud identity in its annotations, from an export without `--cloud`. On GKE that's every one with no Google service account. On EKS it's every one with no IAM role, unless the export shows neither the Pod Identity Agent nor EKS Auto Mode ran, since an EKS Pod Identity association gives a role the export can't see. Asked in every mode, not only `source-floor` as before. Also one with an association `--cloud` saw but couldn't describe, so its role isn't known | `identity-trace/<namespace>/<name>` | `none`, or its identity in the target profile's `map.identities`, or export again with `--cloud` |
| A ServiceAccount with an EKS Pod Identity association and a different IRSA role, which an External Secrets store or generator authenticates as. External Secrets reads the role from the annotation alone, so what authenticated as the ServiceAccount ran as the IRSA role. A store whose `secret-store` decision is `equivalent` asks nothing | `identity-store/<namespace>/<name>` | `keep-source`, which keeps that role for the store too, or `leave-out`, which takes the annotation off |
| A ServiceAccount Google Cloud grants roles to directly, which `--cloud` read. The grant names its principal in the project's GKE workload identity pool, which a cluster outside GKE can't use | `identity-trace/<namespace>/<name>` | `none`, or its identity in the target profile's `map.identities` |
| A SecretProviderClass that splits a secret into files in a way the target's provider can't, like AWS's `jmesPath` on AKS, or a `jmesPath` that isn't a top-level key | `secret-files/<namespace>/<name>` | `as-is`, which mounts each whole secret and every file the target's provider can split, without the rest, or `leave-out` |
| Under `--mode source-floor`, a class whose IOPS or throughput no target tier takes, or whose baseline no target tier gives or takes, or one whose IOPS or throughput isn't a number SetDrift can read, like `600.0` or an empty value. GKE's throughput is read as Kubernetes reads a quantity, so `600Mi`, `0.5859375Gi` and `629145600` are the same, and a bare number is bytes. GKE's `dynamic` class counts only for pd-balanced's baseline, since a node that can't attach Hyperdisk gives no more | `storage-floor/<class>` | `below-source` or `leave-out` |
| A class that sets its IOPS per GiB of claim size, like EBS's `iopsPerGB`, which no other cloud's class reads | `storage-per-gib/<class>` | `below-source` or `leave-out` |
| A class whose driver builds or names cloud resources outside the cluster, like Azure Files' `createAccount`, `storageAccount` or `networkEndpointType`. The entry names each one and what to set up on the target instead | `storage-built/<class>` | `equivalent` (the target's shared-file class, its storage set up by you) or `leave-out` |

A class a cloud is known to have by name doesn't stop the translation. Claims often name `gp2` or `gp3` on EKS, `managed-csi`, `managed-csi-premium` or `managed-csi-premium-v2` on AKS, and `standard-rwo` or `premium-rwo` on GKE without the class in the input. When the target's clusters come with it, the claims stay as they are, and a class by that name in the input is left out when it's that class, with a note, or asked about as `builtin-class/<class>`, in the table above. AKS clusters come with `managed-csi-premium-v2` only from Kubernetes 1.35, and the README says so. Otherwise the translation adds a class by that name for the target's same kind of storage, or moves the claims to the target profile's class for it, and says so in the README. It never writes over a class the target profile names by that name, for another kind of storage or for shared files, and asks `claim-class/<class>` instead.

Under `--mode source-floor`, claims that name no class get an added class where the target's default class gives less than the source's default did, like GKE's `standard-rwo` on AKS.

On AKS from Kubernetes 1.29, `managed-csi`, `managed-csi-premium` and `default` keep their disks in several zones (`StandardSSD_ZRS` or `Premium_ZRS`) when the cluster's nodes run in availability zones, and in one zone (`_LRS`) otherwise. From an AKS source the translation reads which from the StorageClasses the export's snapshot records, with parameter names in any case, so AKS's own `skuname` reads as `skuName`. A recorded class by one of those names with other parameters, like `networkAccessPolicy`, `diskEncryptionSetID` or a SKU SetDrift doesn't know, isn't read as that class, so its claims are asked about. Without them it reads the export's nodes and Kubernetes version, and when it doesn't say, the class is taken to be zone-redundant and the README says that's an assumption. When the disks were zone-redundant, the translation goes by `--mode`, like a class in the input. `--mode target-defaults` takes the target's disks and lists the lost zone redundancy in RESTORE.md. `--mode source-floor` keeps the disks in several zones when the target has a zone-redundant class that gives the source's IOPS and throughput, like GKE's regional persistent disks. Otherwise it asks `zone-redundancy/<class>` with no default. When the claims move to a class the target profile names, in `target.storage` or `map.storageClasses`, SetDrift can't see into it, so it asks `zone-redundancy/<class>`, and `--mode target-defaults` lists in RESTORE.md that the class may keep each disk in one zone instead. Claims that name no class had the source's default class and get the same handling. That's the class the snapshot records marked default, or AKS's `default` when it records none. When it records the default class in a form SetDrift can't read, or several classes marked default, the claims ask `claim-class/<class>`, `keep-source` (they get the target's default class) or `leave-out`, and `--mode target-defaults` lists it in RESTORE.md instead. Under `--mode source-floor` on GKE the claims name the target profile's class for that kind of storage when it names one, or its default class serves them when it marks one, with its zone redundancy decided the same way. In any mode they follow a claim naming the class, or a `map.storageClasses` entry for it, to the profile's class. Otherwise the translation adds a regional class named after the source's default class, like `default`, and the claims name it. It never writes over a class the target has by that name, its own or one the target profile names, or a class the input holds, and asks `zone-redundancy/<class>` instead.

On an AKS target a class by one of those names is that class with either SKU, so its claims bind to the target's own class. The target profile doesn't say the target's zones or Kubernetes version, so the target's class may keep each disk in one zone. When the source's disks were zone-redundant, the translation asks `zone-redundancy/<class>` with no default, and `--mode target-defaults` lists the lost zone redundancy in RESTORE.md instead.

The docs of `azurefile-csi`, `azurefile-csi-premium` and GKE's `standard` don't give their parameters, so a claim of one asks `claim-class/<class>` instead, unless the target comes with it. A class by one of those names on that target is asked about as `builtin-class/<class>`.

A StatefulSet's claim template is named `<namespace>/<statefulset>/<template>`, and `leave-out` takes the StatefulSet out with it. An ephemeral volume's claim template is handled the same way and named `<namespace>/<kind>/<workload>/<volume>` with the kind in lowercase, like `shop/deployment/web/scratch`, but it's never left out, since that would take its whole workload out.

`setdrift verify` on a cluster of the target platform checks the translation, and counts what was decided in the file as explained.

## Examples

Translate an EKS export for GKE.

```sh
setdrift translate ./setdrift-export --to gke
```

Then apply it on the GKE cluster, and check it.

```sh
kubectl --context gke-prod apply --server-side -k ./setdrift-export/clusters/prod/translations/te2g
setdrift verify --context gke-prod ./setdrift-export
```

Then prove the GKE cluster is the EKS one, translated, with [`diff` through the translation](diff.md#comparing-across-a-translation).

```sh
setdrift diff eks-prod gke-prod --translation-dir ./setdrift-export/clusters/prod/translations/te2g
```

Translate for EKS in an emergency, before the target enforces NetworkPolicies, keeping that choice on record.

```sh
setdrift translate ./setdrift-export --to eks --accept-unenforced-network-policies
```

Translate for AKS, choosing `leave-out` for every open decision that offers it, and `none` for a ServiceAccount whose identity can't be traced. A decision that offers neither, like a StorageClass's zone redundancy (`multi-az` or `single-zone`), still stops translate for your choice.

```sh
setdrift translate ./setdrift-export --to aks --unmatched leave-out
```

Translate for the EKS cluster a target profile describes. The profile names the platform, so `--to` can be left out.

```sh
setdrift translate ./setdrift-export --target-profile ./eks-prod.yaml
```

Name the mode explicitly, as a script might. `match` is the default, so this is the same translation.

```sh
setdrift translate ./setdrift-export --target-profile ./eks-prod.yaml --mode match
```

## Flags

### `--help`, `-h`

*on/off · default off*

Prints the command's help.

### `--to`

*text · default none*

The platform to translate for, `eks`, `aks` or `gke`, or its cloud's name, `aws`, `azure` or `gcp`. Required unless `--target-profile` is given, whose platform is then the target. An export can hold a translation for each. Translating for the platform it came from needs a [target profile](#--target-profile) saying what differs, like its variant or region.

### `--unmatched`

*text · default none*

One choice, `keep-source` or `leave-out`, for every undecided feature that offers it, instead of stopping for them. `leave-out` also chooses `none` for a ServiceAccount whose identity can't be traced (`identity-trace`), since either way it goes without a cloud identity. A feature that offers neither, like `zone-redundancy`, still stops translate, and its message offers `--unmatched` only when the value answers every open decision. Choices already made in `translate-decisions.yaml` stay as they are.

### `--accept-unenforced-network-policies`

*on/off · default off*

`--accept-unenforced-network-policy` is the same flag. The NetworkPolicies themselves are applied either way: the flag only decides whether an unconfirmed enforcement passes. Chooses `accept-unenforced` for the export's NetworkPolicies in `translate-decisions.yaml`, not for [other policy kinds](#other-policy-kinds), which each have their own entry, so `setdrift verify` passes on a target that doesn't enforce them. Meant for an emergency: translate and verify both say, loudly, that the policies aren't enforced. Without NetworkPolicies the source enforced, there's no enforcement to accept, and translate says so.

### `--mode`

*text · default `match`*

What the translation does with what the target profile leaves unsaid. `match` carries each setting over as the closest the target has, the same storage tier and the same load balancer exposure, as every translation before v0.5.0 did. The mode is recorded in `translation.yaml`, and a decision made in one mode is asked again in another. `target-defaults` takes the target's own defaults, and `source-floor` never goes below what the source had, asking where the target can't match it. [Target profiles](../target-profiles.md#modes) has what each mode does to each setting.

### `--target-profile`

*text · default none*

A [target profile](../target-profiles.md), the file in your repository that says what the target cluster is, its classes, registry, variant, region and account, what each source value becomes, and exceptions for single objects. Its platform is the target when `--to` is left out, and a profile for another platform than `--to` is refused. It's checked before anything is translated, copied into the translation as `target-profile.yaml`, and `translation.yaml` records its name and hash. [`setdrift target-profile`](target-profile.md) writes a profile of an export's cluster, for translating back to it.

## See also

- [setdrift export](export.md), which writes the export
- [setdrift target-profile](target-profile.md), which writes the target profile of an export's cluster
- [Target profiles](../target-profiles.md), what a profile holds and which answer wins
- [setdrift verify](verify.md), which checks a translation on a cluster of its platform

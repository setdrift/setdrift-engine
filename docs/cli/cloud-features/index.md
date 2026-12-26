# Cloud features

A cloud's managed feature, like its service mesh or its managed Prometheus, runs partly in the cluster and partly in the cloud, so a copy of the cluster's objects alone neither runs it on another cloud nor says what's missing there. SetDrift splits each feature into three parts and handles each its own way, so an export, a comparison and a translation each say what the feature becomes.

## The three parts

| Part | Example | What export does | Where it goes |
|---|---|---|---|
| What the cloud runs in the cluster | GKE's `gmp-system` and `gmp-public`, AKS's Istio control plane in `aks-istio-system`, what only EKS's own field managers wrote | Leaves it out, the new cluster gets its own from its cloud | Out of the export, and out of `diff`'s comparison |
| What you configure in the cluster | A `PodMonitoring`, a `ControlPlaneRevision`, a `ServiceMonitor`, a Karpenter `NodePool` | Keeps it | The generic set, or the platform set `platform/<cloud>/<distribution>/` when the platform installed its CRD |
| What lives only in the cloud's API | The add-on switched on, Azure's Prometheus rule groups, an Amazon Managed Service for Prometheus scraper | Can't read it from the cluster | Named in translate's README as what doesn't carry over |

`export --cloud` records some of the third part in RESTORE.md, like each cloud's add-ons, but not these features' own settings, see [`--cloud`](../commands/export.md#--cloud).

## How SetDrift recognizes a feature

| Signal | Example | Read by |
|---|---|---|
| The feature's kinds in the export | `PodMonitoring.monitoring.googleapis.com`, `VirtualService.networking.istio.io` | `translate`, and the cluster profile for the kinds of features whose workloads may run outside the cluster |
| The images of the cluster's workloads | Istio's `istio/pilot`, Linkerd's `linkerd/controller`, Azure's `prometheus-collector` | The cluster profile's components |
| A LoadBalancer Service's class, annotations and finalizers | `networking.gke.io/l4-regional-external`, `service.beta.kubernetes.io/azure-load-balancer-internal` | The cluster profile, for GKE's L4 load balancing and AKS's Standard Load Balancer when the platform isn't known. On a known platform, the platform decides |
| Namespaces labeled with a revision | `istio.io/rev=asm-1-24` for AKS's Istio add-on | `translate`, and the cluster profile |

## What each command does

| Command | What it does with a feature |
|---|---|
| [`export`](../commands/export.md) | Leaves out, keeps and records the three parts as above, and lists the features it found in the cluster profile's components |
| [`diff`](../commands/diff.md#features-across-clouds) | Across clouds, pairs each feature with its counterpart on the other cloud. A feature whose counterpart the other side doesn't run counts as a difference, and one whose counterpart a snapshot may not show is listed and not counted. An object that names another platform's features counts as one that won't work there |
| [`translate`](../commands/translate.md) | Adds a note per feature to the README's "Before you apply", naming the target's equivalent, or what to run where it has none, and what doesn't carry over. An object of another platform's API group, like a `PodMonitoring` going to AKS, is a decision, keep it with the source cluster or leave it out. A gap about some versions of a component, like ExternalDNS below 0.22, is left out when the source runs another, and said when the profile couldn't read its version |

## The features covered

| Category | Features | Page |
|---|---|---|
| Service mesh | GKE's Cloud Service Mesh, AKS's Istio-based service mesh add-on, AWS App Mesh (retired), Istio | [Service mesh](service-mesh.md) |
| Monitoring | Google Cloud Managed Service for Prometheus, Azure Monitor managed service for Prometheus, Amazon Managed Service for Prometheus, the Prometheus Operator's monitors and rules | [Managed Prometheus](monitoring.md) |
| Node autoscaling | Karpenter's AWS install, EKS Auto Mode, AKS node auto-provisioning, GKE node auto-provisioning | [Node autoscaling](node-autoscaling.md) |
| Load balancing | The AWS Load Balancer Controller, EKS Auto Mode's load balancing, the AWS cloud provider's load balancers for Services, GKE's L4 load balancing for Services, AKS's Azure Standard Load Balancer for Services | [Features across clouds](../commands/diff.md#features-across-clouds), [What it rewrites](../commands/translate.md#what-it-rewrites) |
| Ingress | GKE Ingress, GKE Gateway's policies, Application Gateway for Containers, the Application Gateway Ingress Controller, AKS's application routing add-on | [Features across clouds](../commands/diff.md#features-across-clouds), [What it rewrites](../commands/translate.md#what-it-rewrites) |
| DNS | ExternalDNS, AKS's application routing add-on's managed ExternalDNS, ACK's Route 53 controller, Azure Service Operator's Azure DNS zones, Config Connector's Cloud DNS zones, AKS's CoreDNS custom configuration, EKS's CoreDNS Corefile, EKS Auto Mode's custom CoreDNS Corefile, GKE's kube-dns stub domains | [Features across clouds](../commands/diff.md#features-across-clouds) |
| Registry | ACK's ECR controller, Azure Service Operator's Azure Container Registry, Config Connector's Artifact Registry repositories | [Features across clouds](../commands/diff.md#features-across-clouds) |

A snapshot shows AKS's CoreDNS custom configuration when `coredns-custom` has a `.server` or `.override` entry, EKS's CoreDNS Corefile when it has a line EKS's default doesn't or is missing one of its plugins, and GKE's kube-dns stub domains when the `kube-dns` ConfigMap sets `stubDomains` or `upstreamNameservers`. It shows EKS Auto Mode's custom CoreDNS Corefile when a NodeClass names a Corefile ConfigMap in `spec.advancedNetworking.coredns.configMapRef.name`. The images themselves move with the copy steps of [What it rewrites](../commands/translate.md#what-it-rewrites).

## See also

- [Target profiles](../target-profiles.md), what the target cluster is, for a translation
- [setdrift translate](../commands/translate.md)
- [Cluster profile](../output.md#cluster-profile), the cluster as infrastructure

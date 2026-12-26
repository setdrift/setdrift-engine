# DNS

ExternalDNS writes each cloud's DNS with its own provider flag and credentials, and zones made from the cluster are each cloud's resources, so DNS is set again on each cloud. This page says what SetDrift does with a cluster's DNS when it exports, compares and translates it.

## On each cloud

What each feature becomes on the other clouds, as `translate` names it.

### ExternalDNS

| On the source | On EKS | On AKS | On GKE |
|---|---|---|---|
| ExternalDNS | ExternalDNS, from EKS's community add-on `external-dns` or run yourself, with `--provider=aws` writing to Route 53 | AKS's application routing add-on's managed ExternalDNS, or ExternalDNS run yourself with `--provider=azure` for Azure DNS or `--provider=azure-private-dns` for Azure Private DNS | ExternalDNS run yourself with `--provider=google`, since GKE has no managed ExternalDNS |
| AKS's application routing add-on's managed ExternalDNS, its `ExternalDNS` and `ClusterExternalDNS` objects | ExternalDNS, from EKS's community add-on or run yourself, with `--provider=aws` | | ExternalDNS run yourself with `--provider=google` |

The add-on writes records for the Ingresses of its NGINX classes, set with `az aks approuting zone add`, and for Gateways of class `approuting-istio` or `istio`, set with its `ExternalDNS` and `ClusterExternalDNS` objects.

### Zones and records made from the cluster

| On the source | On EKS | On AKS | On GKE |
|---|---|---|---|
| ACK's Route 53 controller, its `HostedZone`, `RecordSet` and `HealthCheck` | | Azure Service Operator's Azure DNS zones and Azure Private DNS zones, with their record sets | Config Connector's Cloud DNS zones and record sets |
| Azure Service Operator's Azure DNS zones, its `DnsZone` and `PrivateDnsZone` with their record sets, virtual network links, `DnsResolver` and `DnsForwardingRuleset` | ACK's Route 53 controller, with hosted zones and record sets | | Config Connector's Cloud DNS zones and record sets |
| Config Connector's Cloud DNS zones, its `DNSManagedZone`, `DNSRecordSet` and `DNSPolicy` | ACK's Route 53 controller, with hosted zones and record sets | Azure Service Operator's Azure DNS zones and Azure Private DNS zones, with their record sets | |

### Cluster DNS

| On the source | On EKS | On AKS | On GKE |
|---|---|---|---|
| AKS's CoreDNS custom configuration, the `.server` and `.override` entries of `kube-system/coredns-custom` | EKS's CoreDNS Corefile, the CoreDNS add-on's `corefile` configuration value, or on EKS Auto Mode a Corefile ConfigMap a NodeClass names | | GKE's kube-dns stub domains, `stubDomains` and `upstreamNameservers` in the `kube-dns` ConfigMap |
| EKS's CoreDNS Corefile, from the add-on's `corefile` value or `kube-system/coredns` edited and kept with `PRESERVE` | | AKS's CoreDNS custom configuration, `.server` and `.override` entries of `coredns-custom` | GKE's kube-dns stub domains |
| EKS Auto Mode's custom CoreDNS Corefile, a kube-system ConfigMap a NodeClass names in `spec.advancedNetworking.coredns.configMapRef.name` | | AKS's CoreDNS custom configuration, `.server` and `.override` entries of `coredns-custom` | GKE's kube-dns stub domains |
| GKE's kube-dns stub domains | EKS's CoreDNS Corefile, or on EKS Auto Mode a Corefile ConfigMap a NodeClass names, with a server block that forwards each stub domain | AKS's CoreDNS custom configuration, a `.server` entry that forwards each stub domain | |

Cloud DNS for GKE applies the `kube-dns` ConfigMap's stub domains and upstream name servers too, in cluster scope on Standard clusters. Its VPC scope ignores the ConfigMap, and so does Autopilot.

A snapshot shows each one when it holds something of yours. AKS's custom configuration shows on an AKS cluster when `coredns-custom` has a `.server` or `.override` entry with more than comments. EKS's Corefile shows when the `coredns` ConfigMap EKS labels has a line EKS's default doesn't, or is missing one of its default plugins. EKS Auto Mode's shows when a NodeClass names a Corefile ConfigMap. GKE's stub domains show on a GKE cluster when the `kube-dns` ConfigMap sets `stubDomains` or `upstreamNameservers`.

## What export does

| In the cluster | What export does |
|---|---|
| ExternalDNS's own Deployment, ServiceAccount and RBAC | Keeps them, like any workload |
| The application routing add-on's `ExternalDNS` and `ClusterExternalDNS` objects | Keeps them |
| ACK's, Azure Service Operator's and Config Connector's zones and records | Writes them to `cloud-resources/`, outside every kustomization, since each one manages a real zone or record in the cloud. See [Cloud resources](../output.md#cloud-resources) |
| AKS's `coredns-custom` as AKS creates it | Leaves it out, as AKS's own. Once you write to it, it's yours and is exported |
| EKS's `coredns` ConfigMap | Leaves it out while only EKS wrote it, what the add-on's `corefile` value sets included. Once you edit it with `kubectl`, it's yours and is exported |
| A Corefile ConfigMap an EKS Auto Mode NodeClass names | Keeps it, as yours |
| GKE's `kube-dns` ConfigMap as GKE creates it | Leaves it out, as GKE's own. Once you add stub domains to it, it's yours and is exported, with a `PLATFORM_OBJECT_CHANGED` finding |

RESTORE.md warns about an exported kube-system ConfigMap with the name of one a platform keeps, like `coredns` on AKS or on EKS's standard clusters. On EKS standard, applying it replaces the CoreDNS add-on's Corefile. On AKS, AKS puts its own back and the change is lost. Either way cluster DNS can break, so the warning names the file to take out of its `kustomization.yaml` first, and where its changes go instead. It also notes the ones a platform reads. AKS reads `coredns-custom`, so merge it with the new cluster's own and restart CoreDNS. GKE Standard reads `kube-dns`'s stub domains with kube-dns or Cloud DNS in cluster scope, and they reload by themselves. Cloud DNS in VPC scope and Autopilot ignore them, so add a Cloud DNS forwarding zone for each instead.

## What the profile and diff show

The cluster profile lists `external-dns` as a component, from its image, and the domains its `--domain-filter` flags name as the cluster's managed DNS domains. AKS's add-on runs its managed ExternalDNS from the same image.

Across clouds, [`diff`](../commands/diff.md#features-across-clouds) pairs ExternalDNS with its counterpart on the other side. One with no counterpart there counts. Here a snapshot of the shop on EKS, with ExternalDNS writing `shop.acme.com` to Route 53, is compared with one of the shop on GKE, which runs none.

```
No counterpart on the other cloud (1), features one side runs that the other doesn't:
  external-dns (ExternalDNS), in eks-prod, none in gke-prod (gke)
      instead on gke: GKE has no managed ExternalDNS. Run it yourself with `--provider=google`, and `--google-zone-visibility=private` for private Cloud DNS zones
      doesn't carry over: ExternalDNS's provider and credentials are its cloud's. On GKE give its ServiceAccount a Cloud DNS role, like `roles/dns.admin`, through Workload Identity Federation for GKE
      doesn't carry over: Its TXT records name the cluster that owns each record by `--txt-owner-id`. Give the new cluster's ExternalDNS its own to keep both writing their own records, or the old one's to take them over
```

Against AKS, the same ExternalDNS is listed under **Counterpart not confirmed** and isn't counted, since a snapshot doesn't always show the add-on's managed ExternalDNS.

The profile lists the zone kinds and the add-on's ExternalDNS objects, so `diff` pairs ACK's Route 53 zones with Azure Service Operator's Azure DNS zones and Config Connector's Cloud DNS zones, and the add-on's ExternalDNS with ExternalDNS run yourself. The zone objects themselves still show in one side only.

It lists the cluster DNS configuration too, so `diff` pairs each cloud's with its counterparts in the table above, like AKS's `coredns-custom` with EKS Auto Mode's Corefile. One with no counterpart on the other side is listed under **Counterpart not confirmed** and isn't counted, since a snapshot doesn't always show the counterpart.

## What translate tells you

The shop on EKS runs ExternalDNS with `--provider=aws` and `--txt-owner-id=eks-prod`, and makes its `shop.acme.com` zone with an ACK `HostedZone` and a `RecordSet`. Translated for AKS, the README's "Before you apply" gets two notes.

| Translated for | The README's notes |
|---|---|
| AKS | The export uses ExternalDNS (the source cluster's profile lists external-dns). On AKS the equivalent is ExternalDNS run yourself, with `--provider=azure` for Azure DNS or `--provider=azure-private-dns` for Azure Private DNS. AKS's application routing add-on runs ExternalDNS for you, for the Ingresses of its NGINX classes with `az aks approuting zone add`, and for Gateways of class `approuting-istio` or `istio` with its ExternalDNS and ClusterExternalDNS objects. ExternalDNS's provider and credentials are its cloud's. On AKS one ExternalDNS writes either public Azure DNS zones (`--provider=azure`) or private ones (`--provider=azure-private-dns`), with a managed identity through Microsoft Entra Workload ID. Its TXT records name the cluster that owns each record by `--txt-owner-id`. Give the new cluster's ExternalDNS its own to keep both writing their own records, or the old one's to take them over. |
| AKS | The export uses ACK's Route 53 controller (HostedZone, RecordSet). On AKS the equivalent is Azure Service Operator's Azure DNS and Azure Private DNS zones and records. A HostedZone is public, or private when it names VPCs. On Azure a public zone is a DnsZone and a private one a PrivateDnsZone, which reaches each virtual network through a PrivateDnsZonesVirtualNetworkLink. Azure DNS has no routing policies. A record set's weighted, latency, failover, geolocation, geoproximity, multivalue answer, IP-based or AZ-affinity routing goes to an Azure Traffic Manager profile instead, which routes by priority, weight, performance, geography, multivalue or subnet. |

The ExternalDNS Deployment itself is translated like any other workload, and its flags are copied as they are, so set `--provider` and its credentials for the target yourself. The `HostedZone` and the `RecordSet` are each a decision in `translate-decisions.yaml`, `keep-source`, which leaves the zone with the source cluster's ACK, or `leave-out`, as for any [cloud resource](../commands/translate.md#what-it-rewrites).

An add-on `ExternalDNS` object translated from AKS gets its own note, and is a decision too, since only AKS serves it.

Cluster DNS configuration gets a note of its own too, naming the target's counterpart and what to change. Translated for EKS, AKS's `coredns-custom` gets this one.

> The export uses AKS's CoreDNS custom configuration (the source cluster's profile lists aks-coredns-custom). On EKS the equivalent is the CoreDNS add-on's `corefile` configuration value, a whole Corefile, or on EKS Auto Mode a Corefile ConfigMap a NodeClass names. The `.server` and `.override` entries of `coredns-custom` add to AKS's own Corefile. EKS takes a whole Corefile, so write its default server block and yours together. On EKS Auto Mode, start from Auto Mode's default Corefile and keep its `kubernetes` block's `kubeconfig` line and `health localhost:8080`.

The ConfigMap itself comes over as it is. When the target keeps or reads one of its name, the README says so and RESTORE.md says what to do, like merging a `coredns-custom` translated for AKS with the new cluster's own and restarting CoreDNS.

## What doesn't carry over

| From | To | What doesn't carry over |
|---|---|---|
| ExternalDNS | Any | Its provider and credentials, an IAM role allowed `route53:ChangeResourceRecordSets`, `route53:ListHostedZones` and `route53:ListResourceRecordSets` on EKS, a managed identity through Microsoft Entra Workload ID on AKS, a Cloud DNS role like `roles/dns.admin` through Workload Identity Federation for GKE. On AKS one ExternalDNS writes public zones or private ones, not both |
| ExternalDNS | Any | Its TXT owner id, `--txt-owner-id`. Give the new cluster its own to keep both writing their own records, or the old one's to take them over |
| AKS's add-on's ExternalDNS | EKS or GKE | `ExternalDNS` and `ClusterExternalDNS` are AKS's own. Set what ExternalDNS reads and where it writes in its flags, like `--source=gateway-httproute`, `--domain-filter`, `--label-filter`, and `--namespace` for one namespace's |
| Route 53 | Azure DNS | A private `HostedZone` becomes a `PrivateDnsZone` with a virtual network link for each network. Azure DNS has no routing policies or health checks, so weighted, latency, failover and other routing goes to an Azure Traffic Manager profile, whose endpoint monitoring checks its endpoints |
| Route 53 | Cloud DNS | A private zone becomes a `DNSManagedZone` with `visibility: private` that names its VPC networks. Cloud DNS's routing policies are weighted round robin, geolocation and failover, so latency, geoproximity, multivalue answer, IP-based and AZ-affinity routing have no counterpart. Failover checks its targets with Google Cloud health checks |
| Azure DNS | Route 53 or Cloud DNS | A `PrivateDnsZone` and its virtual network links become one private zone that names its networks. Azure's DNS Private Resolver and its forwarding rulesets become Route 53 Resolver endpoints and rules, which ACK's Route 53 controller doesn't serve, or a Cloud DNS forwarding zone or a `DNSPolicy` |
| Cloud DNS | Route 53 or Azure DNS | A `DNSPolicy`'s inbound forwarding and alternative name servers become Route 53 Resolver endpoints and rules, which ACK doesn't serve, or Azure's DNS Private Resolver. Routing policies go to Route 53's weighted, geolocation or failover records, or to Traffic Manager |
| AKS's `coredns-custom` | EKS | EKS takes a whole Corefile, so write its default server block and your entries together. On EKS Auto Mode, start from Auto Mode's default Corefile and keep its `kubernetes` block's `kubeconfig` line and `health localhost:8080` |
| EKS's Corefile or EKS Auto Mode's | AKS | AKS's own Corefile can't be changed. Your server blocks become `.server` entries, and what you added to the default block `.override` entries, with built-in CoreDNS plugins only. AKS applies one CoreDNS configuration to the whole cluster, not one per node class |
| CoreDNS on AKS or EKS | GKE | kube-dns takes only stub domains and upstream name servers. Rewrites, hosts entries, templates, logging and CoreDNS's other plugins have no counterpart, and Cloud DNS's VPC scope ignores the ConfigMap. From EKS Auto Mode, kube-dns applies one configuration to the whole cluster, not one per node class |
| GKE's stub domains | EKS | EKS takes a whole Corefile, so write its default server block and the stub domains together. On EKS Auto Mode, start from Auto Mode's default Corefile and keep its `kubernetes` block's `kubeconfig` line and `health localhost:8080` |
| GKE's stub domains | AKS | AKS's default server block forwards other names to the virtual network's DNS servers, so `upstreamNameservers` become the virtual network's DNS servers |

These come from each cloud's docs, read on 2026-12-25 and cited in SetDrift's feature table, `pkg/capability/features.yaml`.

## Not covered yet

- ExternalDNS's flags are copied as they are. Translate doesn't rewrite `--provider` or its credentials for the target.
- The CoreDNS add-on's `corefile` configuration value is only in the EKS API. A snapshot holds the Corefile it writes, so that's what SetDrift compares.
- An EKS Auto Mode cluster can run the CoreDNS add-on too, and then keeps a `coredns` ConfigMap as standard clusters do. Nothing in a snapshot tells, so RESTORE.md doesn't warn about one for Auto Mode.

## Permissions

None beyond what export reads in the cluster, see [Kubernetes permissions](../permissions/kubernetes.md). `export --cloud` doesn't read the cloud's DNS zones or the add-on's DNS settings, so the cluster's own objects are what SetDrift sees.

## See also

- [Cloud features](index.md), the three parts of a feature
- Ingress, in [Features across clouds](../commands/diff.md#features-across-clouds)
- [Container registries](registry.md)

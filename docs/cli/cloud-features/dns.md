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
| AKS's CoreDNS custom configuration, the `.server` and `.override` entries of `kube-system/coredns-custom` | EKS's CoreDNS Corefile, the CoreDNS add-on's `corefile` configuration value | | GKE's kube-dns stub domains, `stubDomains` and `upstreamNameservers` in the `kube-dns` ConfigMap |
| EKS's CoreDNS Corefile, from the add-on's `corefile` value or `kube-system/coredns` edited and kept with `PRESERVE` | | AKS's CoreDNS custom configuration, `.server` and `.override` entries of `coredns-custom` | GKE's kube-dns stub domains |
| GKE's kube-dns stub domains | EKS's CoreDNS Corefile, with a server block that forwards each stub domain | AKS's CoreDNS custom configuration, a `.server` entry that forwards each stub domain | |

Cloud DNS for GKE applies the `kube-dns` ConfigMap's stub domains too, in cluster scope on Standard clusters. Its VPC scope ignores the ConfigMap.

## What export does

| In the cluster | What export does |
|---|---|
| ExternalDNS's own Deployment, ServiceAccount and RBAC | Keeps them, like any workload |
| The application routing add-on's `ExternalDNS` and `ClusterExternalDNS` objects | Keeps them |
| ACK's, Azure Service Operator's and Config Connector's zones and records | Writes them to `cloud-resources/`, outside every kustomization, since each one manages a real zone or record in the cloud. See [Cloud resources](../output.md#cloud-resources) |
| AKS's `coredns-custom` as AKS creates it | Leaves it out, as AKS's own. Once you edit it, it's yours and is exported, with a `PLATFORM_OBJECT_CHANGED` finding |
| EKS's `coredns` ConfigMap | Leaves it out, as EKS's own |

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

The profile doesn't list the add-on's `ExternalDNS` objects or the zone kinds, so `diff` compares them as objects, each in one side only, and doesn't pair them.

## What translate tells you

The shop on EKS runs ExternalDNS with `--provider=aws` and `--txt-owner-id=eks-prod`, and makes its `shop.acme.com` zone with an ACK `HostedZone` and a `RecordSet`. Translated for AKS, the README's "Before you apply" gets one note.

| Translated for | The README's note |
|---|---|
| AKS | The export uses ExternalDNS (the source cluster's profile lists external-dns). On AKS the equivalent is ExternalDNS run yourself, with `--provider=azure` for Azure DNS or `--provider=azure-private-dns` for Azure Private DNS. AKS's application routing add-on runs ExternalDNS for you, for the Ingresses of its NGINX classes with `az aks approuting zone add`, and for Gateways of class `approuting-istio` or `istio` with its ExternalDNS and ClusterExternalDNS objects. ExternalDNS's provider and credentials are its cloud's. On AKS one ExternalDNS writes either public Azure DNS zones (`--provider=azure`) or private ones (`--provider=azure-private-dns`), with a managed identity through Microsoft Entra Workload ID. Its TXT records name the cluster that owns each record by `--txt-owner-id`. Give the new cluster's ExternalDNS its own to keep both writing their own records, or the old one's to take them over. |

The ExternalDNS Deployment itself is translated like any other workload, and its flags are copied as they are, so set `--provider` and its credentials for the target yourself. The `HostedZone` and the `RecordSet` are each a decision in `translate-decisions.yaml`, `keep-source`, which leaves the zone with the source cluster's ACK, or `leave-out`, as for any [cloud resource](../commands/translate.md#what-it-rewrites).

An add-on `ExternalDNS` object translated from AKS gets its own note, and is a decision too, since only AKS serves it.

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
| AKS's `coredns-custom` | EKS | EKS takes a whole Corefile, so write its default server block and your entries together. EKS Auto Mode has no `coredns` ConfigMap to customize |
| EKS's Corefile | AKS | AKS's own Corefile can't be changed. Your server blocks become `.server` entries, and what you added to the default block `.override` entries, with built-in CoreDNS plugins only |
| CoreDNS on AKS or EKS | GKE | kube-dns takes only stub domains and upstream name servers. Rewrites, hosts entries, templates, logging and CoreDNS's other plugins have no counterpart |
| GKE's stub domains | AKS | AKS's default server block forwards other names to the virtual network's DNS servers, so `upstreamNameservers` become the virtual network's DNS servers |

These come from each cloud's docs, read on 2026-12-25 and cited in SetDrift's feature table, `pkg/capability/features.yaml`.

## Not covered yet

- **The three cluster DNS rows aren't recognized yet.** They say what carries over, but a snapshot doesn't show them, so neither `diff` nor `translate` names them. AKS creates `coredns-custom` empty, and the profile doesn't read its entries. Every EKS cluster's `coredns` ConfigMap is EKS's, and telling an edited Corefile from EKS's default needs the profile to compare them. The profile reads kube-dns's flags and not its ConfigMap.
- **Zones and records made from the cluster get no note in the README.** They're held back in `cloud-resources/`, so translate gives each a decision but doesn't name the target's equivalent. This page's tables say it instead.
- ExternalDNS's flags are copied as they are. Translate doesn't rewrite `--provider` or its credentials for the target.

## Permissions

None beyond what export reads in the cluster, see [Kubernetes permissions](../permissions/kubernetes.md). `export --cloud` doesn't read the cloud's DNS zones or the add-on's DNS settings, so the cluster's own objects are what SetDrift sees.

## See also

- [Cloud features](index.md), the three parts of a feature
- Ingress, in [Features across clouds](../commands/diff.md#features-across-clouds)
- [Container registries](registry.md)

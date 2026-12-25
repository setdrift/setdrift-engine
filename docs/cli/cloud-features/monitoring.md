# Managed Prometheus

Each cloud's managed Prometheus reads its own kinds, and two of them keep their rules or scrape settings outside the cluster, so a monitor that works on one cloud goes unread on another. This page says what SetDrift does with them when it exports, compares and translates a cluster. It covers Prometheus scraping and rules, not each cloud's logging or Container Insights.

## On each cloud

| Feature | Cloud | What it reads in the cluster |
|---|---|---|
| Google Cloud Managed Service for Prometheus | GKE | `PodMonitoring`, `ClusterPodMonitoring`, `Rules`, `ClusterRules` and `GlobalRules` of `monitoring.googleapis.com` |
| Azure Monitor managed service for Prometheus | AKS | `ServiceMonitor` and `PodMonitor` of `azmonitoring.coreos.com`. Its rules are Prometheus rule groups, Azure resources |
| Amazon Managed Service for Prometheus, with an AWS managed collector | EKS | No objects. The scraper's configuration and the rules files are in AWS |
| The Prometheus Operator's monitors and rules | Any | `ServiceMonitor`, `PodMonitor`, `PrometheusRule`, `Probe` and `ScrapeConfig` of `monitoring.coreos.com`, read by the operator or another agent you run |

What each becomes on another cloud.

| On the source | On EKS | On AKS | On GKE |
|---|---|---|---|
| Google Cloud Managed Service for Prometheus | Amazon Managed Service for Prometheus | Azure Monitor managed service for Prometheus | |
| Azure Monitor managed service for Prometheus | Amazon Managed Service for Prometheus | | Google Cloud Managed Service for Prometheus, on by default from GKE 1.27 on Standard and 1.25 on Autopilot |
| Amazon Managed Service for Prometheus | | Azure Monitor managed service for Prometheus | Google Cloud Managed Service for Prometheus |
| The Prometheus Operator's monitors and rules | Amazon Managed Service for Prometheus, or the operator run on the new cluster | Azure Monitor managed service for Prometheus, or the operator | Google Cloud Managed Service for Prometheus, or the operator |

## What export does

| In the cluster | What export does |
|---|---|
| Your monitors and rules, of any of the kinds above | Keeps them |
| GKE's `gmp-system` and `gmp-public` | Leaves out what GKE wrote there. The `OperatorConfig` in `gmp-public` stays yours once anyone else edits it |
| The Prometheus Operator's governing Services, `prometheus-operated`, `alertmanager-operated` and `thanos-ruler-operated`, and the kubelet Service it keeps, with its Endpoints and EndpointSlices | Leaves them out as generated, the operator writes them again |
| The StatefulSets, config Secrets and rule ConfigMaps the operator makes from a `Prometheus` or `Alertmanager` | Leaves them out by their owner references |

## What the profile and diff show

The cluster profile lists the components it finds, `gke-managed-prometheus` and `azure-managed-prometheus` from their kinds (and Azure's from its collector's image), `prometheus-operator` from the operator's image, and `prometheus-operator-monitors` from the operator's kinds. The monitors are a component apart from the operator, since Grafana Alloy and the OpenTelemetry target allocator read the same objects.

Across clouds, [`diff`](../commands/diff.md#features-across-clouds) pairs each managed Prometheus with its counterpart. Amazon's collector runs in AWS, so a snapshot of EKS never shows it, and a counterpart there is listed and not counted. Here a snapshot of a GKE cluster is compared with one of an EKS cluster.

```
Counterpart not confirmed (1), shown, not counted:
  gke-managed-prometheus (Google Cloud Managed Service for Prometheus), in gke-prod, none in eks-prod (eks)
      equivalent on eks: Amazon Managed Service for Prometheus, with an AWS managed collector
      doesn't carry over: A managed collector's scrape configuration is a Prometheus configuration file in the scraper's definition (`aws amp create-scraper`), not objects in the cluster. It finds targets with `kubernetes_sd_configs` only and scrapes no more often than every 30 seconds
      doesn't carry over: Amazon's rules are rules files in the workspace's rule groups namespaces. A Rules object's `spec.groups` has the upstream Prometheus format those files take
      not counted: a snapshot doesn't always show its counterpart, so it can't tell eks-prod doesn't run one
```

## What translate tells you

The shop on EKS has a `ServiceMonitor` and a `PrometheusRule` for `web`. Translated, each README's "Before you apply" gets this note.

| Translated for | The README's note |
|---|---|
| GKE | The export uses the Prometheus Operator's monitors and rules (ServiceMonitor, PrometheusRule). On GKE the equivalent is Google Cloud Managed Service for Prometheus. They carry over as they are for a Prometheus Operator, or another agent that reads them, run on the new cluster. Google's managed collection reads PodMonitorings and ClusterPodMonitorings. A monitor's selector carries over as it is, but a PodMonitoring selects Pods, so a ServiceMonitor's selector has to match its Service's Pods. A PrometheusRule's groups go in a Rules object's `spec.groups`, which take the upstream Prometheus format. |
| AKS | The export uses the Prometheus Operator's monitors and rules (ServiceMonitor, PrometheusRule). On AKS the equivalent is Azure Monitor managed service for Prometheus. They carry over as they are for a Prometheus Operator, or another agent that reads them, run on the new cluster. Azure's add-on doesn't read `monitoring.coreos.com` monitors. The one change it needs is the group, `azmonitoring.coreos.com/v1`. Azure's rules are Prometheus rule groups, Azure resources outside the cluster. |

The `ServiceMonitor` and `PrometheusRule` are applied as they are. A cloud's own kind, like a `PodMonitoring` going to AKS, is a decision in `translate-decisions.yaml`, `keep-source` or `leave-out`.

## What doesn't carry over

| From | To | What doesn't carry over |
|---|---|---|
| The Prometheus Operator's monitors | AKS | The group, which becomes `azmonitoring.coreos.com/v1`. `Probe` and `ScrapeConfig`, since Azure's add-on reads PodMonitors and ServiceMonitors only |
| A ServiceMonitor or Azure's monitors | GKE | A `PodMonitoring` selects Pods, so a ServiceMonitor's selector has to match its Service's Pods |
| Any monitors | EKS | The scraper's configuration is a Prometheus configuration file in its definition (`aws amp create-scraper`). It finds targets with `kubernetes_sd_configs` only and scrapes no more often than every 30 seconds |
| `PrometheusRule` or Google's `Rules` | AKS | Azure's rules are Prometheus rule groups, Azure resources outside the cluster |
| `PrometheusRule` or Google's `Rules` | EKS | Amazon's rules are rules files in the workspace's rule groups namespaces |
| Azure's rule groups | GKE or EKS | They're Azure resources, not in the export. Write them as `Rules`, or as Amazon's rules files |
| Azure's add-on settings | GKE or EKS | kube-system's `ama-metrics-settings-configmap` is the add-on's own |
| Amazon's scraper and rules | AKS or GKE | They're in AWS, not in the export. Write the scrape jobs as the target's monitors |

These come from each cloud's docs, read on 2026-12-25 and cited in SetDrift's feature table, `pkg/capability/features.yaml`.

## Permissions

None beyond what export reads in the cluster, see [Kubernetes permissions](../permissions/kubernetes.md). Amazon Managed Service for Prometheus has no objects in the cluster, and `export --cloud` doesn't read its scrapers or workspaces, so SetDrift can't see it.

## See also

- [Cloud features](index.md), the three parts of a feature
- [Service mesh](service-mesh.md)
- [setdrift translate](../commands/translate.md#what-it-rewrites)

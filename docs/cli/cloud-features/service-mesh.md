# Service mesh

Each cloud offers Istio its own way and EKS offers none managed, so the same `VirtualService` needs a different control plane, and different injection labels, on each cloud. This page says what SetDrift does with a mesh when it exports, compares and translates a cluster.

## On each cloud

What each mesh becomes on the other clouds, as `translate` names it.

| On the source | On EKS | On AKS | On GKE |
|---|---|---|---|
| Istio, run yourself | Istio run yourself, from Istio's Helm charts or an Istio add-on from AWS Marketplace | AKS's Istio-based service mesh add-on, turned on with `az aks mesh enable` | Cloud Service Mesh with its managed control plane |
| GKE's Cloud Service Mesh | Istio run yourself, EKS has no managed mesh | AKS's Istio add-on | |
| AKS's Istio add-on | Istio run yourself | | Cloud Service Mesh |
| AWS App Mesh, whose support AWS ended on September 30, 2026 | Istio run yourself | AKS's Istio add-on | Cloud Service Mesh |

Linkerd isn't in the table. Its objects carry over as they are, and the cluster profile lists it.

## What export does

| In the cluster | What export does |
|---|---|
| Istio's sidecar on a bare Pod | Removes what injection added, its containers, volumes, labels and annotations, as its `sidecar.istio.io/status` annotation lists them, and only what no field manager owns. Each Pod gets an `ISTIO_SIDECAR_REMOVED` finding |
| Linkerd's proxy on a bare Pod | Removes it the same way when the injector's `linkerd.io/created-by` annotation is there, with a `LINKERD_PROXY_REMOVED` finding. A Pod written with `linkerd inject` keeps its proxy, since that's how it was applied |
| Istio's own kinds, like `VirtualService`, `DestinationRule` and `PeerAuthentication` | Keeps them |
| GKE's `ControlPlaneRevision` | Keeps it |
| AKS's Istio control plane in `aks-istio-system` | Leaves it out, as AKS's own |
| AKS's Istio mesh configuration, `istio-shared-configmap-<revision>` in `aks-istio-system` | Keeps it, as yours. The add-on reads it only under the name of a revision it runs, so `RESTORE.md` says to rename it for the new cluster's revision, and to copy it before a canary upgrade |

A Pod a Deployment or another controller made isn't exported, so its sidecar never shows. The controller's Pod template has none, since injection happens when each Pod is created. [How it works](../how-it-works.md) has the evidence each removal needs.

## What the profile and diff show

The cluster profile lists the mesh it finds as a component, `istio` from istiod's image, `linkerd` from its controller's, `gke-cloud-service-mesh` from a `ControlPlaneRevision`, `aws-app-mesh` from App Mesh's objects or its controller's `amazon/appmesh-controller` image, and `aks-istio-addon` from istiod in `aks-istio-system` or a namespace labeled with its revision. Istio's kinds alone don't add one.

Across clouds, [`diff`](../commands/diff.md#features-across-clouds) pairs each mesh with its counterpart, so Istio on one side and AKS's add-on on the other is a pair and not a difference. A mesh with no counterpart on the other side counts. Here a snapshot of a GKE cluster with Cloud Service Mesh is compared with one of an EKS cluster that runs no mesh.

```
No counterpart on the other cloud (1), features one side runs that the other doesn't:
  gke-cloud-service-mesh (GKE's Cloud Service Mesh), in gke-prod, none in eks-prod (eks)
      instead on eks: EKS has no managed service mesh, and AWS ended support for App Mesh on September 30, 2026. Run Istio yourself, from Istio's Helm charts or an Istio add-on from AWS Marketplace (`solo-io_istio-distro` or `tetrate-io_istio-distro`)
      doesn't carry over: ControlPlaneRevision is GKE's own and nothing on EKS serves it
      doesn't carry over: Cloud Service Mesh runs on EKS only as a GKE attached cluster with an in-cluster control plane, on its deprecated versions 1.29 and 1.30, and that support ends on March 17, 2027
```

Linkerd has no counterpart in the table, so it stays in the profile's components, shown and not counted.

## What translate tells you

The shop on GKE runs Cloud Service Mesh, with a `ControlPlaneRevision` in `istio-system` and a `VirtualService` in `shop`. Translated, each README's "Before you apply" gets one note per feature.

| Translated for | The README's notes |
|---|---|
| AKS | The export uses GKE's Cloud Service Mesh (ControlPlaneRevision). On AKS the equivalent is AKS's Istio-based service mesh add-on, turned on with `az aks mesh enable`. ControlPlaneRevision is GKE's own and AKS doesn't serve it. The add-on's revision is chosen with `az aks mesh enable --revision asm-X-Y` instead. |
| | The export uses Istio (VirtualService). On AKS the equivalent is AKS's Istio-based service mesh add-on, turned on with `az aks mesh enable`. Istio run yourself serves them too, but the add-on doesn't work on a cluster that has one. The add-on injects sidecars only in namespaces labeled with its revision, like `istio.io/rev=asm-1-24`, and skips namespaces labeled `istio-injection=enabled`. It doesn't support ambient mode or meshes across clusters. |
| EKS | The export uses GKE's Cloud Service Mesh (ControlPlaneRevision). EKS has no managed service mesh, and AWS ended support for App Mesh on September 30, 2026. Run Istio yourself, from Istio's Helm charts or an Istio add-on from AWS Marketplace (`solo-io_istio-distro` or `tetrate-io_istio-distro`). ControlPlaneRevision is GKE's own and nothing on EKS serves it. Cloud Service Mesh runs on EKS only as a GKE attached cluster with an in-cluster control plane, on its deprecated versions 1.29 and 1.30, and that support ends on March 17, 2027. |
| | The export uses Istio (VirtualService). EKS has no managed service mesh. Run Istio yourself, from Istio's Helm charts or an Istio add-on from AWS Marketplace (`solo-io_istio-distro` or `tetrate-io_istio-distro`). |

The `VirtualService` is translated like any other object. The `ControlPlaneRevision` is GKE's own API, so it's a decision in `translate-decisions.yaml`, `keep-source` or `leave-out`.

## What doesn't carry over

| From | To | What doesn't carry over |
|---|---|---|
| Istio | AKS's add-on | The add-on blocks `ProxyConfig`, `WorkloadEntry`, `WorkloadGroup`, `IstioOperator` and `WasmPlugin`. It allows `EnvoyFilter`, but problems one causes are outside its support. It injects only in namespaces labeled with its revision |
| Istio | Cloud Service Mesh | The `IstioOperator` API |
| AKS's add-on | Cloud Service Mesh | The add-on's revision labels. Cloud Service Mesh injects in namespaces labeled `istio-injection=enabled`, or with its own revision, like `istio.io/rev=asm-managed` |
| Cloud Service Mesh | AKS or EKS | `ControlPlaneRevision`, which only GKE serves |
| AWS App Mesh | Any | App Mesh's objects set it up through its API, which is gone. Write their routing again as Istio's |

These come from each cloud's docs, read on 2026-12-25 and cited in SetDrift's feature table, `pkg/capability/features.yaml`.

## Permissions

None beyond what export reads in the cluster, see [Kubernetes permissions](../permissions/kubernetes.md). `export --cloud` doesn't read a mesh's settings from AKS or GKE, like the Istio add-on's revision, so the cluster's own objects are what SetDrift sees.

## See also

- [Cloud features](index.md), the three parts of a feature
- [Managed Prometheus](monitoring.md)
- [setdrift translate](../commands/translate.md#what-it-rewrites)

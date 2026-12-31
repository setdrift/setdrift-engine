// tells which GitOps tool and app own an object from its metadata alone, and which field managers are the tool's own or the cluster's, for the agent's change capture

package provenance

import (
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// the GitOps tools Owner names
const (
	ToolArgoCD = "argocd"
	ToolFlux   = "flux"
)

// Owner is the GitOps tool and app that own an object, as the markers the tool writes on it name them
type Owner struct {
	// Tool is ToolArgoCD or ToolFlux
	Tool string
	// Kind is the kind of the tool's object that applies this one, Application, Kustomization or HelmRelease
	Kind string
	// App is that object's name, as namespace/name when the markers name its namespace
	App string
}

// ownerManagers are the field managers each GitOps tool writes with, by tool
// argocd-controller is Argo CD's server-side apply manager (ArgoCDSSAManager in common/common.go), and Argo CD 3.6.7 writes client-side applies with it too on kind
// argocd-application-controller is the client-side apply manager named after its binary
// kustomize-controller and helm-controller are Flux's, helm-controller applies through the Helm SDK, which names the manager after the binary
var ownerManagers = map[string]map[string]bool{
	ToolArgoCD: {"argocd-controller": true, "argocd-application-controller": true},
	ToolFlux:   {"kustomize-controller": true, "helm-controller": true},
}

// IsOwnerManager takes a field manager's name and tells if its the owner's tool writing
func (o Owner) IsOwnerManager(manager string) bool {
	return ownerManagers[o.Tool][manager]
}

// GitOpsOwner takes an object's API group, kind and metadata, and the custom Argo CD instance label if argocd-cm sets one, and gives back the GitOps tool and app that own it
// it reads the same markers as LabelClassifier, in the same order, the Flux labels, then an Argo CD tracking id naming this object, then a custom Argo CD instance label
// a Helm release annotation ahead of the instance label makes the object Helm's, as LabelClassifier does, so it has no GitOps owner
// the default instance label is never read, every Helm chart sets it too
func GitOpsOwner(group, kind string, meta metav1.Object, argoInstanceLabel string) (Owner, bool) {
	labels, ann := meta.GetLabels(), meta.GetAnnotations()
	// checking if theres a Flux Kustomization name label, if so Flux owns it, the app as namespace/name
	if name := labels[fluxKustomizeName]; name != "" {
		// invoking join to write the app as namespace/name, its defined in provenance.go
		return Owner{Tool: ToolFlux, Kind: "Kustomization", App: join(labels[fluxKustomizeNS], name)}, true
	}
	// checking if theres a Flux HelmRelease name label, if so Flux owns it, the app as namespace/name
	if name := labels[fluxHelmName]; name != "" {
		return Owner{Tool: ToolFlux, Kind: "HelmRelease", App: join(labels[fluxHelmNS], name)}, true
	}
	// checking if theres an Argo CD tracking id annotation
	if id := ann[argoTrackingID]; id != "" {
		// invoking parseTrackingID and matchesRef and checking if the tracking id names this object, theyre defined in provenance.go
		// a tracking id naming another object was copied, and Argo CD doesnt own the copy
		if t, ok := parseTrackingID(id); ok && t.matchesRef(group, kind, meta.GetNamespace(), meta.GetName()) {
			return Owner{Tool: ToolArgoCD, Kind: "Application", App: t.app}, true
		}
	}
	// checking if theres a Helm release annotation, if so Helm owns it, which isnt a GitOps tool
	if ann[helmReleaseName] != "" {
		return Owner{}, false
	}
	// checking if a custom instance label is set and the object has it, if so Argo CD owns it from label tracking
	if app := labels[argoInstanceLabel]; argoInstanceLabel != "" && argoInstanceLabel != DefaultArgoInstanceLabel && app != "" {
		// invoking argoApp to write the instance name as namespace/app, its defined in provenance.go
		return Owner{Tool: ToolArgoCD, Kind: "Application", App: argoApp(app)}, true
	}
	return Owner{}, false
}

// clusterControllers are field managers of Kubernetes' own components that the classifier doesnt need, the same ones normalize prunes in pkg/normalize/managedfields.go
// validatingadmissionpolicy-status is the API server's writer of a ValidatingAdmissionPolicy's type checks
var clusterControllers = map[string]bool{"cloud-controller-manager": true, "kube-scheduler": true, "kubelet": true,
	"validatingadmissionpolicy-status": true}

// aksControllers are field managers of controllers AKS runs that write to objects of AKS's own, seen on AKS 1.36 (azure-fixture)
// theyre not in aksManagers, so the classifier doesnt take an object they wrote for AKS's, only their writes count as the cluster's
// cilium-operator-generic is the operator of AKS's Cilium network, overlaymgr and requestcontroller are Azure CNI overlay's
var aksControllers = map[string]bool{"cilium-operator-generic": true, "overlaymgr": true, "requestcontroller": true}

// addonScalers are the field managers of the autoscalers and nannies that run in the cluster beside an add-on and resize it, on any cloud, a client-go client writes with its binary's name
// their writes follow from the cluster's size, like replicas or a container's resources, so theyre the cluster's, never a hand edit of the add-on:
// cpvpa, the cluster proportional vertical autoscaler, sets calico-node's and calico-typha's resources on GKE with Calico network policy (https://github.com/kubernetes-sigs/cluster-proportional-vertical-autoscaler),
// cluster-proportional-autoscaler sets the replicas of CoreDNS or kube-dns, konnectivity-agent and calico-typha (https://github.com/kubernetes-sigs/cluster-proportional-autoscaler),
// pod_nanny, the addon-resizer's binary, sets metrics-server's resources on AKS and GKE, addon-resizer is its image's name (https://github.com/kubernetes/autoscaler/tree/master/addon-resizer)
// pod_nanny was seen on AKS 1.36 (azure-fixture), cluster-proportional-autoscaler on AKS 1.36 and GKE (v0.3.0), cpvpa and addon-resizer are assumed from the projects' binaries, not captured
var addonScalers = map[string]bool{"cpvpa": true, "cluster-proportional-vertical-autoscaler": true, "cluster-proportional-autoscaler": true, "pod_nanny": true, "addon-resizer": true}

// karpenterManagers are the field managers Karpenter writes with, kept in step with defaultControllerManagers in pkg/normalize/managedfields.go, see pkg/normalize/karpenter.go for where each name comes from
// its writes on a NodePool or node class someone else defined are its hashes, finalizer and status, they dont say who manages the object or count as a hand edit
// an object only Karpenter wrote, like a NodeClaim, still has no writer of the user's, so nothing is inferred from it
var karpenterManagers = map[string]bool{"karpenter": true, "karpenter-aks": true}

// IsSystemManager takes a field manager's name and tells if its Kubernetes' own component, one EKS, AKS or GKE runs in the cluster, an add-on's autoscaler, or Karpenter
// their writes follow from what the cluster does, like a controller filling in a default or an autoscaler writing its status, rather than from a person
// GKE's namespace-only managers, like Managed Prometheus's operator, arent included, operator is too common a name to trust anywhere else
// AKS's add-on manager isnt either, it writes with kubectl's managers, so its objects are told by the labels it puts on them, see addonEvidence in provenance.go
func IsSystemManager(manager string) bool {
	return coreManagers[manager] || clusterControllers[manager] || addonScalers[manager] || eksManagers[manager] || aksManagers[manager] || aksControllers[manager] ||
		gkeManagers[manager] || karpenterManagers[manager]
}

// clusterNamespaces are the namespaces Kubernetes and the clouds create for the cluster's own components, default isnt one, its where people put their own
// gmp-system and gmp-public are GKE's Managed Prometheus, gke-managed-* (clusterNamespacePrefix) are GKE's other components
// aks-istio-system is where AKS runs the Istio add-on's control plane, and the application routing add-on's istiod for Gateway API
// its only object of the user's is the mesh configuration ConfigMap, istio-shared-configmap-asm-X-Y, written with kubectl, so a write after the first snapshot stays the user's
// aks-istio-ingress and aks-istio-egress arent here, the user's own Gateways and routes may live with the add-on's gateways there
// https://learn.microsoft.com/azure/aks/istio-deploy-addon
// https://learn.microsoft.com/azure/aks/istio-meshconfig
var clusterNamespaces = map[string]bool{"kube-system": true, "kube-public": true, "kube-node-lease": true, "gmp-system": true, "gmp-public": true,
	"aks-istio-system": true}

// clusterNamespacePrefix starts the names of the namespaces GKE creates for its components, like gke-managed-system and gke-managed-cim
const clusterNamespacePrefix = "gke-managed-"

// IsClusterNamespace takes a namespace and tells if Kubernetes or the cloud created it for the cluster's own components
// an object there with no marker of a tool is the cluster's, unless a person is seen writing it
func IsClusterNamespace(ns string) bool {
	return clusterNamespaces[ns] || strings.HasPrefix(ns, clusterNamespacePrefix)
}

// matchesRef tells if the tracking id names the object with this group, kind, namespace and name, the namespace isnt compared when either side is cluster-scoped
func (t trackingID) matchesRef(group, kind, ns, name string) bool {
	// checking if the group, kind or name differ, if so its another object
	if t.group != group || t.kind != kind || t.name != name {
		return false
	}
	return t.ns == "" || ns == "" || t.ns == ns
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

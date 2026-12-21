// tells which GitOps tool and app own an object from its metadata alone, and which field managers are the tool's own or the cluster's, for the agent's change capture

package provenance

import (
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
// argocd-controller is Argo CD's server-side apply manager, argocd-application-controller its client-side apply one, named after its binary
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
var clusterControllers = map[string]bool{"cloud-controller-manager": true, "kube-scheduler": true, "kubelet": true}

// IsSystemManager takes a field manager's name and tells if its Kubernetes' own component or one EKS, AKS or GKE runs in the cluster
// their writes follow from what the cluster does, like a controller filling in a default, rather than from a person
// GKE's namespace-only managers, like Managed Prometheus's operator, arent included, operator is too common a name to trust anywhere else
func IsSystemManager(manager string) bool {
	return coreManagers[manager] || clusterControllers[manager] || eksManagers[manager] || aksManagers[manager] || gkeManagers[manager]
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

// tests that the GitOps owner read from metadata alone agrees with the classifier, and which field managers are the owner's or the cluster's

package provenance

import (
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that GitOpsOwner names the tool and app the classifier names for Argo CD and Flux, and no owner for everything else
func TestGitOpsOwner(t *testing.T) {
	helmAnn := map[string]string{helmReleaseName: "web", helmReleaseNS: "shop"}
	const custom = "argocd.argoproj.io/instance"
	// going over each mix of markers and the owner it should give
	for _, tc := range []struct {
		name        string
		instance    string
		labels, ann map[string]string
		want        Owner
		owned       bool
	}{
		{name: "no markers"},
		{name: "flux kustomization over helm",
			labels: map[string]string{fluxKustomizeName: "apps", fluxKustomizeNS: "flux-system"}, ann: helmAnn,
			want: Owner{Tool: ToolFlux, Kind: "Kustomization", App: "flux-system/apps"}, owned: true},
		{name: "flux helmrelease",
			labels: map[string]string{fluxHelmName: "redis", fluxHelmNS: "flux-system"},
			want:   Owner{Tool: ToolFlux, Kind: "HelmRelease", App: "flux-system/redis"}, owned: true},
		{name: "argo tracking id",
			ann:  map[string]string{argoTrackingID: "payments:apps/Deployment:shop/web"},
			want: Owner{Tool: ToolArgoCD, Kind: "Application", App: "payments"}, owned: true},
		{name: "argo apps in any namespace",
			ann:  map[string]string{argoTrackingID: "team-a_web:apps/Deployment:shop/web"},
			want: Owner{Tool: ToolArgoCD, Kind: "Application", App: "team-a/web"}, owned: true},
		{name: "copied tracking id", ann: map[string]string{argoTrackingID: "payments:apps/Deployment:shop/other"}},
		{name: "helm annotations", ann: helmAnn},
		{name: "the default instance label is never read", instance: DefaultArgoInstanceLabel,
			labels: map[string]string{DefaultArgoInstanceLabel: "billing"}},
		{name: "custom instance label", instance: custom, labels: map[string]string{custom: "billing"},
			want: Owner{Tool: ToolArgoCD, Kind: "Application", App: "billing"}, owned: true},
		{name: "helm annotation ahead of a custom instance label", instance: custom,
			labels: map[string]string{custom: "billing"}, ann: helmAnn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := object("apps/v1", "Deployment", "shop", "web", tc.labels, tc.ann)
			// invoking GitOpsOwner with the object's metadata, its defined in owner.go
			got, ok := GitOpsOwner("apps", "Deployment", o, tc.instance)
			// checking if the owner is as expected
			if got != tc.want || ok != tc.owned {
				t.Fatalf("got %+v %v, want %+v %v", got, ok, tc.want, tc.owned)
			}
			// invoking Classify to check the classifier agrees on the tool and app, its defined in provenance.go
			p := LabelClassifier{ArgoInstanceLabel: tc.instance}.Classify(o)
			gitops := p.Source == snapshotv1alpha1.Source_SOURCE_ARGO_CD || p.Source == snapshotv1alpha1.Source_SOURCE_FLUX
			// checking if the classifier calls it a GitOps tool's exactly when GitOpsOwner does, with the same app
			if gitops != ok || (ok && p.Manager != got.App) {
				t.Errorf("classifier says %s %q, GitOpsOwner %+v %v", p.Source, p.Manager, got, ok)
			}
		})
	}
}

// check that a cluster-scoped object matches a tracking id with or without a namespace
func TestGitOpsOwnerClusterScoped(t *testing.T) {
	o := object("rbac.authorization.k8s.io/v1", "ClusterRole", "", "reader", nil,
		map[string]string{argoTrackingID: "platform:rbac.authorization.k8s.io/ClusterRole:/reader"})
	// checking if the tracking id is read for a cluster-scoped object
	if got, ok := GitOpsOwner("rbac.authorization.k8s.io", "ClusterRole", o, ""); !ok || got.App != "platform" {
		t.Fatalf("got %+v %v", got, ok)
	}
	// checking if another kind with the same name doesnt match
	if _, ok := GitOpsOwner("rbac.authorization.k8s.io", "Role", o, ""); ok {
		t.Fatal("a tracking id for a ClusterRole matched a Role")
	}
}

// check that each tool's own managers are its own and not the other tool's, and that a person's tools are neither
func TestIsOwnerManager(t *testing.T) {
	argo, flux := Owner{Tool: ToolArgoCD}, Owner{Tool: ToolFlux}
	// going over each owner, manager and whether its the owner's
	for _, tc := range []struct {
		owner   Owner
		manager string
		want    bool
	}{
		{argo, "argocd-controller", true},
		{argo, "argocd-application-controller", true},
		{argo, "kustomize-controller", false},
		{argo, "kubectl-edit", false},
		{flux, "kustomize-controller", true},
		{flux, "helm-controller", true},
		{flux, "argocd-controller", false},
		{flux, "kubectl-client-side-apply", false},
		{Owner{}, "argocd-controller", false},
	} {
		// checking if IsOwnerManager gives the expected answer, its defined in owner.go
		if got := tc.owner.IsOwnerManager(tc.manager); got != tc.want {
			t.Errorf("%s writing as %s: got %v, want %v", tc.owner.Tool, tc.manager, got, tc.want)
		}
	}
}

// check that Kubernetes', EKS's, AKS's, GKE's and Karpenter's managers are the system's, and a person's and the GitOps tools' arent
func TestIsSystemManager(t *testing.T) {
	// going over the managers the system runs
	for _, m := range []string{"kube-controller-manager", "kube-apiserver", "cloud-controller-manager", "kube-scheduler", "kubelet",
		"eks", "eks-auto-mode", "eno", "aks-webhook-reconciler", "kube-addon-manager", "glbc", "cluster-autoscaler",
		"cilium-operator-generic", "overlaymgr", "requestcontroller", "pod_nanny", "validatingadmissionpolicy-status",
		"karpenter", "karpenter-aks"} {
		// checking if its the system's, IsSystemManager is defined in owner.go
		if !IsSystemManager(m) {
			t.Errorf("%s is not the system's", m)
		}
	}
	// going over the managers people and GitOps tools write with, and GKE's namespace-only operator
	for _, m := range []string{"kubectl-edit", "kubectl-client-side-apply", "kubectl-patch", "argocd-controller", "kustomize-controller", "operator", "controller", ""} {
		// checking if its not the system's
		if IsSystemManager(m) {
			t.Errorf("%s is the system's", m)
		}
	}
}

// check that Kubernetes' and the clouds' own namespaces are the cluster's, and default and a person's arent
func TestIsClusterNamespace(t *testing.T) {
	for ns, want := range map[string]bool{
		"kube-system": true, "kube-public": true, "kube-node-lease": true, "gmp-system": true, "gmp-public": true,
		"gke-managed-system": true, "gke-managed-cim": true, "aks-istio-system": true,
		"default": false, "aks-istio-ingress": false, "shop": false, "": false, "gke-managed": false, "kube-systems": false,
	} {
		// checking if IsClusterNamespace gives the expected answer, its defined in owner.go
		if got := IsClusterNamespace(ns); got != want {
			t.Errorf("%q: got %v, want %v", ns, got, want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

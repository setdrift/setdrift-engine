// tests the platform rules for k3s and minikube, with objects shaped like the ones a k3d cluster (k3s 1.36) and a minikube cluster (docker driver, kindnet) showed

package provenance

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// localObj builds an object with the given annotations and field managers, a manager ending in /scale writes only the scale subresource
func localObj(apiVersion, kind, ns, name string, ann map[string]string, managers ...string) *resource.Object {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind}}
	u.SetName(name)
	u.SetNamespace(ns)
	u.SetAnnotations(ann)
	var mf []metav1.ManagedFieldsEntry
	// listing one managedFields entry per manager
	for _, m := range managers {
		mf = append(mf, metav1.ManagedFieldsEntry{Manager: m})
	}
	u.SetManagedFields(mf)
	return resource.New(u)
}

// localCase is an object, the cluster its on and what the classifier should say
type localCase struct {
	name    string
	o       *resource.Object
	cluster *platform.Stage
	want    string // the platform manager, or "" for not the platform's
	changed bool   // a PLATFORM_OBJECT_CHANGED finding
}

// checkLocal runs the classifier over each case and checks its platform manager and finding
func checkLocal(t *testing.T, cases []localCase) {
	t.Helper()
	for _, tc := range cases {
		// invoking Classify, its defined in provenance.go
		p := LabelClassifier{Platform: tc.cluster}.Classify(tc.o)
		got := ""
		// checking if its the platform's, if so its manager is the result
		if p.Source == snapshotv1alpha1.Source_SOURCE_PLATFORM {
			got = p.Manager
		}
		// checking if the only finding says the platform's object was changed
		changed := len(tc.o.Findings) == 1 && tc.o.Findings[0].Code == "PLATFORM_OBJECT_CHANGED"
		if got != tc.want || changed != tc.changed {
			t.Errorf("%s: platform %q, changed finding %v; want %q, %v", tc.name, got, changed, tc.want, tc.changed)
		}
	}
}

// check that k3s's own Addons, what they apply, its traefik chart's registration objects and its server's own objects are k3s's, and yours arent, on k3s or elsewhere
func TestK3s(t *testing.T) {
	// a cluster classified as k3s from its server version, and one classified as kind
	k3s := &platform.Stage{Result: platform.Decide(platform.FromServer("v1.36.4+k3s1", nil))}
	kind := &platform.Stage{Result: platform.Decide(platform.FromNodes([]platform.Node{{ProviderID: "kind://docker/x/x"}}))}
	// byAddon gives the annotations k3s's deploy controller writes on what it applies for an Addon
	byAddon := func(addon string) map[string]string {
		return map[string]string{objectsetOwnerGVK: k3sAddonGVK, objectsetOwnerName: addon, objectsetOwnerNS: "kube-system"}
	}
	// byChart gives the annotations helm-controller writes on what it applies for a HelmChart
	byChart := func(chart, ns string) map[string]string {
		return map[string]string{objectsetOwnerGVK: k3sHelmChartGVK, objectsetOwnerName: chart, objectsetOwnerNS: ns}
	}
	const deploy, supervisor, helmController = "deploy@k3d-shop-server-0", "k3s-supervisor@k3d-shop-server-0", "helm-controller@k3d-shop-server-0"
	traefikRelease := map[string]string{helmReleaseName: "traefik", helmReleaseNS: "kube-system"}
	checkLocal(t, []localCase{
		{"k3s's coredns Addon", localObj("k3s.cattle.io/v1", "Addon", "kube-system", "coredns", nil, deploy), k3s, "k3s", false},
		{"metrics-server's Addon", localObj("k3s.cattle.io/v1", "Addon", "kube-system", "metrics-server-deployment", nil, deploy), k3s, "k3s", false},
		{"an Addon from your own manifest", localObj("k3s.cattle.io/v1", "Addon", "kube-system", "shop", nil, deploy), k3s, "", false},
		{"CoreDNS's Deployment from its Addon", localObj("apps/v1", "Deployment", "kube-system", "coredns", byAddon("coredns"), deploy, "k3s"), k3s, "k3s", false},
		{"CoreDNS's ConfigMap from its Addon", localObj("v1", "ConfigMap", "kube-system", "coredns", byAddon("coredns"), deploy), k3s, "k3s", false},
		{"CoreDNS's ConfigMap once you edit it", localObj("v1", "ConfigMap", "kube-system", "coredns", byAddon("coredns"), deploy, "kubectl-edit"), k3s, "", true},
		{"the cloud controller's ClusterRole", localObj("rbac.authorization.k8s.io/v1", "ClusterRole", "", "k3s-cloud-controller-manager", byAddon("ccm"), deploy), k3s, "k3s", false},
		{"a RuntimeClass from runtimes", localObj("node.k8s.io/v1", "RuntimeClass", "", "crun", byAddon("runtimes"), deploy), k3s, "k3s", false},
		{"local-path StorageClass", localObj("storage.k8s.io/v1", "StorageClass", "", "local-path", byAddon("local-storage"), deploy), k3s, "k3s", false},
		{"metrics-server's APIService", localObj("apiregistration.k8s.io/v1", "APIService", "", "v1beta1.metrics.k8s.io", byAddon("metrics-apiservice"), deploy, "k3s"), k3s, "k3s", false},
		{"what your own manifest's Addon applied", localObj("apps/v1", "Deployment", "shop", "web", byAddon("shop"), deploy), k3s, "", false},
		{"k3s's traefik HelmChart", localObj("helm.cattle.io/v1", "HelmChart", "kube-system", "traefik", byAddon("traefik"), deploy, helmController), k3s, "k3s", false},
		{"traefik's chart registration binding", localObj("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "", "helm-kube-system-traefik", byChart("traefik", "kube-system"), helmController), k3s, "k3s", false},
		{"traefik's install Job", localObj("batch/v1", "Job", "kube-system", "helm-install-traefik", byChart("traefik", "kube-system"), helmController, "k3s"), k3s, "k3s", false},
		{"your HelmChart, applied with kubectl", localObj("helm.cattle.io/v1", "HelmChart", "kube-system", "shop", nil, "kubectl-client-side-apply", helmController), k3s, "", false},
		{"your chart's registration binding", localObj("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "", "helm-kube-system-shop", byChart("shop", "kube-system"), helmController), k3s, "", false},
		{"a chart named traefik in your namespace", localObj("v1", "ServiceAccount", "shop", "helm-traefik", byChart("traefik", "shop"), helmController), k3s, "", false},
		{"helm-controller with no chart named", localObj("v1", "ConfigMap", "kube-system", "settings", nil, helmController), k3s, "", false},
		{"traefik's Deployment, which Helm installed", localObj("apps/v1", "Deployment", "kube-system", "traefik", traefikRelease, "helm", "k3s"), k3s, "", false},
		{"cluster-dns from the supervisor", localObj("v1", "ConfigMap", "kube-system", "cluster-dns", nil, supervisor), k3s, "k3s", false},
		{"k3s's CRDs", localObj("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", "addons.k3s.cattle.io", nil, "k3s", supervisor), k3s, "k3s", false},
		{"a service load balancer DaemonSet", localObj("apps/v1", "DaemonSet", "kube-system", "svclb-traefik-035bf3b1",
			map[string]string{objectsetOwnerGVK: "/v1, Kind=Service", objectsetOwnerName: "traefik", objectsetOwnerNS: "kube-system"}, "k3s"), k3s, "k3s", false},
		{"svclb's ServiceAccount, with no manager", localObj("v1", "ServiceAccount", "kube-system", "svclb", nil), k3s, "k3s", false},
		{"your ConfigMap on k3s", localObj("v1", "ConfigMap", "shop", "settings", nil, "kubectl-client-side-apply"), k3s, "", false},
		{"your ConfigMap with no manager on k3s", localObj("v1", "ConfigMap", "kube-system", "settings", nil), k3s, "", false},
		{"k3s's managers on kind arent k3s's", localObj("v1", "ConfigMap", "kube-system", "coredns", byAddon("coredns"), deploy), kind, "", false},
		{"svclb on kind isnt k3s's", localObj("v1", "ServiceAccount", "kube-system", "svclb", nil), kind, "", false},
		{"k3s's managers on an unknown cluster", localObj("v1", "ConfigMap", "kube-system", "cluster-dns", nil, supervisor), nil, "", false},
	})
}

// check that minikube's own objects are minikube's, its kindnet, its RBAC, its storage provisioner's lock and kubeadm's CoreDNS as minikube changed it, and the same objects elsewhere or once you change them arent
func TestMinikube(t *testing.T) {
	// a cluster classified as minikube from its node labels, and one classified as kubeadm
	minikube := &platform.Stage{Result: platform.Decide(platform.FromNodes([]platform.Node{{Labels: map[string]string{"minikube.k8s.io/name": "shop"}}}))}
	kubeadm := &platform.Stage{Result: &platform.Classification{Distribution: platform.Kubeadm, Confidence: platform.HighConfidence}}
	// coreDNS builds kube-system's coredns ConfigMap with the Corefile and managers given
	coreDNS := func(corefile string, managers ...string) *resource.Object {
		o := localObj("v1", "ConfigMap", "kube-system", "coredns", nil, managers...)
		o.Object["data"] = map[string]any{"Corefile": corefile}
		return o
	}
	// the Corefile minikube writes, with its hosts block
	const minikubeCorefile = ".:53 {\n    hosts {\n       192.168.5.2 host.minikube.internal\n       fallthrough\n    }\n    forward . /etc/resolv.conf\n}\n"
	const kubeadmCorefile = ".:53 {\n    forward . /etc/resolv.conf\n}\n"
	checkLocal(t, []localCase{
		{"kindnet's DaemonSet", localObj("apps/v1", "DaemonSet", "kube-system", "kindnet", nil, "kubectl-client-side-apply", "kube-controller-manager"), minikube, "minikube", false},
		{"kindnet's ClusterRole", localObj("rbac.authorization.k8s.io/v1", "ClusterRole", "", "kindnet", nil, "kubectl-client-side-apply"), minikube, "minikube", false},
		{"kindnet's ServiceAccount", localObj("v1", "ServiceAccount", "kube-system", "kindnet", nil, "kubectl-client-side-apply"), minikube, "minikube", false},
		{"kindnet on kubeadm isnt minikube's", localObj("apps/v1", "DaemonSet", "kube-system", "kindnet", nil, "kubectl-client-side-apply"), kubeadm, "", false},
		{"minikube-rbac", localObj("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "", "minikube-rbac", nil, "kubectl-create"), minikube, "minikube", false},
		{"minikube-rbac once you change it", localObj("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "", "minikube-rbac", nil, "kubectl-create", "kubectl-edit"), minikube, "", false},
		{"minikube-rbac on kubeadm", localObj("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "", "minikube-rbac", nil, "kubectl-create"), kubeadm, "", false},
		{"the storage provisioner's lock", localObj("v1", "Endpoints", "kube-system", "k8s.io-minikube-hostpath", nil, "storage-provisioner"), minikube, "minikube", false},
		{"CoreDNS's Deployment that minikube scaled", localObj("apps/v1", "Deployment", "kube-system", "coredns", nil, "minikube", "kubeadm", "kube-controller-manager"), minikube, "minikube", false},
		{"CoreDNS's Deployment, scaled by you too", localObj("apps/v1", "Deployment", "kube-system", "coredns", nil, "minikube", "kubeadm", "kubectl-scale"), minikube, "", true},
		{"CoreDNS's Corefile as minikube replaced it", coreDNS(minikubeCorefile, "kubeadm", "kubectl-replace"), minikube, "minikube", false},
		{"CoreDNS's Corefile, replaced without minikube's host", coreDNS(kubeadmCorefile, "kubeadm", "kubectl-replace"), minikube, "", true},
		{"CoreDNS's Corefile, edited after minikube", coreDNS(minikubeCorefile, "kubeadm", "kubectl-replace", "kubectl-edit"), minikube, "", true},
		{"the same Corefile on kubeadm", coreDNS(minikubeCorefile, "kubeadm", "kubectl-replace"), kubeadm, "", true},
		{"kubeadm's SA with no manager on minikube", localObj("v1", "ServiceAccount", "kube-system", "kube-proxy", nil), minikube, "kubeadm", false},
		{"minikube's storage class, by its add-on label", func() *resource.Object {
			o := localObj("storage.k8s.io/v1", "StorageClass", "", "standard", nil, "kubectl-client-side-apply")
			o.SetLabels(map[string]string{addonModeLabel: "EnsureExists"})
			return o
		}(), minikube, "minikube", false},
		{"your ConfigMap on minikube", localObj("v1", "ConfigMap", "shop", "settings", nil, "kubectl-client-side-apply"), minikube, "", false},
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

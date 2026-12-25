// tests the platform rules for k3s, RKE2, Rancher Desktop, minikube and Docker Desktop, with objects shaped like the ones a k3d cluster (k3s 1.36) and a minikube cluster (docker driver, kindnet) showed
// RKE2's are shaped from its source, its charts in kube-system named after their files and k3s's controllers named with rke2

package provenance

import (
	"context"
	"maps"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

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
		{"k3s's gateway-api-crd Addon", localObj("k3s.cattle.io/v1", "Addon", "kube-system", "gateway-api-crd", nil, deploy), k3s, "k3s", false},
		{"k3s's gateway-api-crd HelmChart", localObj("helm.cattle.io/v1", "HelmChart", "kube-system", "gateway-api-crd", byAddon("gateway-api-crd"), deploy, helmController), k3s, "k3s", false},
		{"gateway-api-crd's chart registration binding", localObj("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "", "helm-kube-system-gateway-api-crd", byChart("gateway-api-crd", "kube-system"), helmController), k3s, "k3s", false},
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

// k3sChartObj builds a HelmChart in kube-system, k3s's own when its traefik Addon applied it and only k3s's controllers wrote it
func k3sChartObj(name, uid string, ann map[string]string, managers ...string) *resource.Object {
	o := localObj("helm.cattle.io/v1", "HelmChart", "kube-system", name, ann, managers...)
	o.SetUID(types.UID(uid))
	return o
}

// k3sTraefikAddon gives the annotations k3s's deploy controller writes on the HelmCharts of its traefik Addon
func k3sTraefikAddon() map[string]string {
	return map[string]string{objectsetOwnerGVK: k3sAddonGVK, objectsetOwnerName: "traefik", objectsetOwnerNS: "kube-system"}
}

// check that the objects of the Helm releases helm-controller installs for k3s's own traefik charts are k3s's, and a release of yours named traefik stays Helm's
func TestK3sReleases(t *testing.T) {
	k3s := &platform.Stage{Result: platform.Decide(platform.FromServer("v1.36.4+k3s1", nil))}
	kind := &platform.Stage{Result: platform.Decide(platform.FromNodes([]platform.Node{{ProviderID: "kind://docker/x/x"}}))}
	const deploy, helmController = "deploy@k3d-shop-server-0", "helm-controller@k3d-shop-server-0"
	// release gives Helm's release annotations
	release := func(name, ns string) map[string]string {
		return map[string]string{helmReleaseName: name, helmReleaseNS: ns}
	}
	// k3s's two charts, as a k3d cluster showed them
	traefik := func() *resource.Object {
		return k3sChartObj("traefik", "c1", k3sTraefikAddon(), deploy, helmController)
	}
	traefikCRD := func() *resource.Object {
		return k3sChartObj("traefik-crd", "c2", k3sTraefikAddon(), deploy, helmController)
	}
	// the objects Helm installed for the traefik and traefik-crd releases
	deployment := func(managers ...string) *resource.Object {
		return localObj("apps/v1", "Deployment", "kube-system", "traefik", release("traefik", "kube-system"), managers...)
	}
	crd := func() *resource.Object {
		return localObj("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", "ingressroutes.traefik.io", release("traefik-crd", "kube-system"), "helm")
	}
	cases := []struct {
		name    string
		objs    []*resource.Object
		cluster *platform.Stage
		want    snapshotv1alpha1.Source // of the last object
		changed bool                    // a PLATFORM_OBJECT_CHANGED finding on the last object
	}{
		{"k3s's traefik Deployment", []*resource.Object{traefik(), deployment("helm", "k3s")}, k3s, snapshotv1alpha1.Source_SOURCE_PLATFORM, false},
		{"k3s's traefik CRDs", []*resource.Object{traefikCRD(), crd()}, k3s, snapshotv1alpha1.Source_SOURCE_PLATFORM, false},
		{"k3s's Gateway API CRDs", []*resource.Object{
			k3sChartObj("gateway-api-crd", "c5", map[string]string{objectsetOwnerGVK: k3sAddonGVK, objectsetOwnerName: "gateway-api-crd", objectsetOwnerNS: "kube-system"}, deploy, helmController),
			localObj("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", "httproutes.gateway.networking.k8s.io", release("gateway-api-crd", "kube-system"), "helm")}, k3s, snapshotv1alpha1.Source_SOURCE_PLATFORM, false},
		{"the Gateway API's upgrade policy from k3s's chart", []*resource.Object{
			k3sChartObj("gateway-api-crd", "c6", map[string]string{objectsetOwnerGVK: k3sAddonGVK, objectsetOwnerName: "gateway-api-crd", objectsetOwnerNS: "kube-system"}, deploy, helmController),
			localObj("admissionregistration.k8s.io/v1", "ValidatingAdmissionPolicy", "", "safe-upgrades.gateway.networking.k8s.io", release("gateway-api-crd", "kube-system"), "helm")}, k3s, snapshotv1alpha1.Source_SOURCE_PLATFORM, false},
		{"k3s's traefik Deployment once you edit it", []*resource.Object{traefik(), deployment("helm", "kubectl-edit")}, k3s, snapshotv1alpha1.Source_SOURCE_HELM, true},
		{"helm install traefik with k3s's traefik turned off", []*resource.Object{deployment("helm")}, k3s, snapshotv1alpha1.Source_SOURCE_HELM, false},
		{"your HelmChart named traefik, applied with kubectl", []*resource.Object{
			k3sChartObj("traefik", "c3", nil, "kubectl-client-side-apply", helmController), deployment("helm")}, k3s, snapshotv1alpha1.Source_SOURCE_HELM, false},
		{"k3s's chart that you edited", []*resource.Object{
			k3sChartObj("traefik", "c4", k3sTraefikAddon(), deploy, helmController, "kubectl-edit"), deployment("helm")}, k3s, snapshotv1alpha1.Source_SOURCE_HELM, false},
		{"a traefik release in your namespace", []*resource.Object{traefik(),
			localObj("apps/v1", "Deployment", "shop", "traefik", release("traefik", "shop"), "helm")}, k3s, snapshotv1alpha1.Source_SOURCE_HELM, false},
		{"the same objects on kind", []*resource.Object{traefik(), deployment("helm")}, kind, snapshotv1alpha1.Source_SOURCE_HELM, false},
	}
	for _, tc := range cases {
		// invoking Process over the objects, its defined in provenance.go
		out, _, err := LabelClassifier{Platform: tc.cluster}.Process(context.Background(), tc.objs)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		o := out[len(out)-1]
		changed := len(o.Findings) == 1 && o.Findings[0].Code == "PLATFORM_OBJECT_CHANGED"
		if o.Provenance.Source != tc.want || changed != tc.changed {
			t.Errorf("%s: source %v, changed finding %v; want %v, %v", tc.name, o.Provenance.Source, changed, tc.want, tc.changed)
		}
		// checking if its k3s's, if so the evidence names its chart
		if tc.want == snapshotv1alpha1.Source_SOURCE_PLATFORM && (o.Provenance.Manager != "k3s" || o.Provenance.Evidence["helmChart"] == "") {
			t.Errorf("%s: provenance %v, want k3s with its chart", tc.name, o.Provenance)
		}
	}
}

// check that the install Jobs of k3s's own charts are found, and a Job of your chart, or one you changed, isnt
func TestK3sChartJobs(t *testing.T) {
	const deploy, helmController = "deploy@k3d-shop-server-0", "helm-controller@k3d-shop-server-0"
	// job builds the install Job helm-controller applies for the chart with that name and uid
	job := func(name, chart, chartUID string, managers ...string) *resource.Object {
		o := localObj("batch/v1", "Job", "kube-system", name,
			map[string]string{objectsetOwnerGVK: k3sHelmChartGVK, objectsetOwnerName: chart, objectsetOwnerNS: "kube-system"}, managers...)
		o.SetUID(types.UID(name))
		o.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "helm.cattle.io/v1", Kind: "HelmChart", Name: chart, UID: types.UID(chartUID)}})
		return o
	}
	objs := []*resource.Object{
		k3sChartObj("traefik", "c1", k3sTraefikAddon(), deploy, helmController),
		k3sChartObj("traefik-crd", "c2", k3sTraefikAddon(), deploy, helmController),
		k3sChartObj("shop", "c3", nil, "kubectl-client-side-apply", helmController),
		job("helm-install-traefik", "traefik", "c1", helmController, "k3s"),
		job("helm-install-traefik-crd", "traefik-crd", "c2", helmController),
		job("helm-install-shop", "shop", "c3", helmController),
		// k3s's install Job someone changed, and one whose annotations name another chart than its owner
		job("helm-install-traefik-edited", "traefik", "c1", helmController, "kubectl-edit"),
		job("helm-install-mismatch", "traefik", "c2", helmController),
	}
	// invoking K3sChartJobs, its defined in local.go
	got := K3sChartJobs(objs)
	want := map[types.UID]bool{"helm-install-traefik": true, "helm-install-traefik-crd": true}
	if !maps.Equal(got, want) {
		t.Errorf("K3sChartJobs = %v, want %v", got, want)
	}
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

// check that RKE2's own Addons, HelmCharts, what they apply, the objects Helm installed for them and its bootstrap RBAC are RKE2's, and yours arent, on RKE2 or elsewhere
func TestRKE2(t *testing.T) {
	// a cluster classified as RKE2 from its node provider ID, and one classified as k3s
	rke2 := &platform.Stage{Result: platform.Decide(platform.FromNodes([]platform.Node{{ProviderID: "rke2://shop-server-0"}}))}
	k3s := &platform.Stage{Result: platform.Decide(platform.FromServer("v1.36.4+k3s1", nil))}
	const deploy, supervisor, helmController = "deploy@shop-server-0", "rke2-supervisor@shop-server-0", "helm-controller@shop-server-0"
	// byAddon gives the annotations the deploy controller writes on what it applies for an Addon
	byAddon := func(addon string) map[string]string {
		return map[string]string{objectsetOwnerGVK: k3sAddonGVK, objectsetOwnerName: addon, objectsetOwnerNS: "kube-system"}
	}
	// byChart gives the annotations helm-controller writes on what it applies for a HelmChart
	byChart := func(chart string) map[string]string {
		return map[string]string{objectsetOwnerGVK: k3sHelmChartGVK, objectsetOwnerName: chart, objectsetOwnerNS: "kube-system"}
	}
	// bootstrap builds one of the roles RKE2 reconciles at every start
	bootstrap := func(labels map[string]string) *resource.Object {
		o := localObj("rbac.authorization.k8s.io/v1", "ClusterRole", "", "system:rke2-controller", map[string]string{"rbac.authorization.kubernetes.io/autoupdate": "true"}, "rke2")
		o.SetLabels(labels)
		return o
	}
	checkLocal(t, []localCase{
		{"rke2-coredns's Addon", localObj("k3s.cattle.io/v1", "Addon", "kube-system", "rke2-coredns", nil, deploy), rke2, "rke2", false},
		{"rke2-canal's HelmChart", localObj("helm.cattle.io/v1", "HelmChart", "kube-system", "rke2-canal", byAddon("rke2-canal"), deploy, helmController), rke2, "rke2", false},
		{"rke2-coredns's HelmChart once you edit it", localObj("helm.cattle.io/v1", "HelmChart", "kube-system", "rke2-coredns", byAddon("rke2-coredns"), deploy, helmController, "kubectl-edit"), rke2, "", true},
		{"an Addon from your own manifest", localObj("k3s.cattle.io/v1", "Addon", "kube-system", "shop", nil, deploy), rke2, "", false},
		{"what your own manifest's Addon applied", localObj("apps/v1", "Deployment", "shop", "web", byAddon("shop"), deploy), rke2, "", false},
		{"rke2-coredns's chart registration binding", localObj("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "", "helm-kube-system-rke2-coredns", byChart("rke2-coredns"), helmController), rke2, "rke2", false},
		{"your chart's registration binding", localObj("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "", "helm-kube-system-shop", byChart("shop"), helmController), rke2, "", false},
		{"a ConfigMap from the supervisor", localObj("v1", "ConfigMap", "kube-system", "rke2-etcd-snapshots", nil, supervisor), rke2, "rke2", false},
		{"RKE2's bootstrap ClusterRole", bootstrap(map[string]string{rke2BootstrapLabel: "rbac-defaults"}), rke2, "rke2", false},
		{"a ClusterRole without RKE2's bootstrap label, written by kubectl", localObj("rbac.authorization.k8s.io/v1", "ClusterRole", "", "shop", nil, "kubectl-client-side-apply"), rke2, "", false},
		{"your ConfigMap on RKE2", localObj("v1", "ConfigMap", "shop", "settings", nil, "kubectl-client-side-apply"), rke2, "", false},
		{"RKE2's chart on k3s isnt k3s's", localObj("k3s.cattle.io/v1", "Addon", "kube-system", "rke2-coredns", nil, deploy), k3s, "", false},
		{"k3s's coredns Addon on RKE2 isnt RKE2's", localObj("k3s.cattle.io/v1", "Addon", "kube-system", "coredns", nil, deploy), rke2, "", false},
		{"RKE2's bootstrap label on k3s", bootstrap(map[string]string{rke2BootstrapLabel: "rbac-defaults"}), k3s, "", false},
		{"RKE2's managers on an unknown cluster", localObj("v1", "ConfigMap", "kube-system", "rke2-etcd-snapshots", nil, supervisor), nil, "", false},
	})
}

// check that the objects of the Helm releases helm-controller installs for RKE2's own charts are RKE2's, and a release of yours stays Helm's
func TestRKE2Releases(t *testing.T) {
	rke2 := &platform.Stage{Result: platform.Decide(platform.FromNodes([]platform.Node{{ProviderID: "rke2://shop-server-0"}}))}
	const deploy, helmController = "deploy@shop-server-0", "helm-controller@shop-server-0"
	// coreDNSChart is RKE2's rke2-coredns HelmChart, applied by its own Addon
	coreDNSChart := func() *resource.Object {
		return k3sChartObj("rke2-coredns", "r1", map[string]string{objectsetOwnerGVK: k3sAddonGVK, objectsetOwnerName: "rke2-coredns", objectsetOwnerNS: "kube-system"}, deploy, helmController)
	}
	// deployment is the Deployment Helm installed for the release with the managers given
	deployment := func(release string, managers ...string) *resource.Object {
		return localObj("apps/v1", "Deployment", "kube-system", "rke2-coredns-rke2-coredns", map[string]string{helmReleaseName: release, helmReleaseNS: "kube-system"}, managers...)
	}
	for _, tc := range []struct {
		name    string
		objs    []*resource.Object
		want    snapshotv1alpha1.Source
		changed bool
	}{
		{"rke2-coredns's Deployment", []*resource.Object{coreDNSChart(), deployment("rke2-coredns", "helm", "rke2")}, snapshotv1alpha1.Source_SOURCE_PLATFORM, false},
		{"rke2-coredns's Deployment once you scale it", []*resource.Object{coreDNSChart(), deployment("rke2-coredns", "helm", "kubectl-scale")}, snapshotv1alpha1.Source_SOURCE_HELM, true},
		{"helm install rke2-coredns of your own", []*resource.Object{deployment("rke2-coredns", "helm")}, snapshotv1alpha1.Source_SOURCE_HELM, false},
	} {
		// invoking Process over the objects, its defined in provenance.go
		out, _, err := LabelClassifier{Platform: rke2}.Process(context.Background(), tc.objs)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		o := out[len(out)-1]
		changed := len(o.Findings) == 1 && o.Findings[0].Code == "PLATFORM_OBJECT_CHANGED"
		if o.Provenance.Source != tc.want || changed != tc.changed {
			t.Errorf("%s: source %v, changed finding %v; want %v, %v", tc.name, o.Provenance.Source, changed, tc.want, tc.changed)
		}
		// checking if its RKE2's, if so the evidence names its chart
		if tc.want == snapshotv1alpha1.Source_SOURCE_PLATFORM && (o.Provenance.Manager != "rke2" || o.Provenance.Evidence["helmChart"] != "kube-system/rke2-coredns") {
			t.Errorf("%s: provenance %v, want rke2 with its chart", tc.name, o.Provenance)
		}
	}
	// checking if RKE2's install Job is left out like k3s's, invoking K3sChartJobs, its defined in local.go
	job := localObj("batch/v1", "Job", "kube-system", "helm-install-rke2-coredns",
		map[string]string{objectsetOwnerGVK: k3sHelmChartGVK, objectsetOwnerName: "rke2-coredns", objectsetOwnerNS: "kube-system"}, helmController, "rke2")
	job.SetUID("j1")
	job.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "helm.cattle.io/v1", Kind: "HelmChart", Name: "rke2-coredns", UID: "r1"}})
	if got := K3sChartJobs([]*resource.Object{coreDNSChart(), job}); !got["j1"] {
		t.Errorf("K3sChartJobs = %v, want RKE2's install Job", got)
	}
}

// check that kubeadm's service accounts with no manager count as kubeadm's on Docker Desktop, which is built with kubeadm, and not on an unknown cluster
func TestDockerDesktop(t *testing.T) {
	desktop := &platform.Stage{Result: platform.Decide(platform.FromNodes([]platform.Node{{Name: "docker-desktop"}}))}
	checkLocal(t, []localCase{
		{"kubeadm's SA with no manager on Docker Desktop", localObj("v1", "ServiceAccount", "kube-system", "kube-proxy", nil), desktop, "kubeadm", false},
		{"kubeadm's CoreDNS on Docker Desktop", localObj("apps/v1", "Deployment", "kube-system", "coredns", nil, "kubeadm"), desktop, "kubeadm", false},
		{"the same SA on an unknown cluster", localObj("v1", "ServiceAccount", "kube-system", "kube-proxy", nil), nil, "", false},
	})
}

// check that what Rancher Desktop adds to its k3s, its RuntimeClasses and its cert-manager and spin operator charts, is Rancher Desktop's,
// and the same names on a k3s cluster without Rancher Desktop's signals, or once you change them, arent
// shaped from rancher-desktop's backendHelper.ts and k3s's deploy controller, which names an Addon after its file up to the first dot
func TestRancherDesktop(t *testing.T) {
	// k3s with Rancher Desktop's context name, k3s with its node name, and plain k3s from k3d
	byContext := &platform.Stage{Result: platform.Decide(append(platform.FromKubeconfig(platform.Kubeconfig{Context: "rancher-desktop", Server: "https://127.0.0.1:6443"}),
		platform.FromServer("v1.36.4+k3s1", []string{"k3s.cattle.io"})...))}
	byNode := &platform.Stage{Result: platform.Decide(append(platform.FromServer("v1.36.4+k3s1", nil),
		platform.FromNodes([]platform.Node{{Name: "lima-rancher-desktop", ProviderID: "k3s://lima-rancher-desktop"}})...))}
	k3s := &platform.Stage{Result: platform.Decide(platform.FromKubeconfig(platform.Kubeconfig{Context: "k3d-shop"}))}
	const deploy, helmController = "deploy@lima-rancher-desktop", "helm-controller@lima-rancher-desktop"
	// byAddon gives the annotations k3s's deploy controller writes on what it applies for an Addon
	byAddon := func(addon string) map[string]string {
		return map[string]string{objectsetOwnerGVK: k3sAddonGVK, objectsetOwnerName: addon, objectsetOwnerNS: "kube-system"}
	}
	runtime := func(managers ...string) *resource.Object {
		return localObj("node.k8s.io/v1", "RuntimeClass", "", "spin", byAddon("z100-runtimes"), managers...)
	}
	checkLocal(t, []localCase{
		{"the runtimes Addon", localObj("k3s.cattle.io/v1", "Addon", "kube-system", "z100-runtimes", nil, deploy), byContext, "rancher-desktop", false},
		{"a RuntimeClass of its runtimes Addon", runtime(deploy), byContext, "rancher-desktop", false},
		{"the same RuntimeClass found by the node name", runtime(deploy), byNode, "rancher-desktop", false},
		{"cert-manager's CRDs Addon", localObj("k3s.cattle.io/v1", "Addon", "kube-system", "z110-cert-manager", nil, deploy), byContext, "rancher-desktop", false},
		{"cert-manager's HelmChart", localObj("helm.cattle.io/v1", "HelmChart", "kube-system", "cert-manager", byAddon("z115-cert-manager"), deploy, helmController), byContext, "rancher-desktop", false},
		{"the spin operator's namespace", localObj("v1", "Namespace", "", "spin-operator", byAddon("z125-spin-operator"), deploy), byContext, "rancher-desktop", false},
		{"the RuntimeClass once you edit it", runtime(deploy, "kubectl-edit"), byContext, "", true},
		{"an Addon from your own manifest", localObj("k3s.cattle.io/v1", "Addon", "kube-system", "shop", nil, deploy), byContext, "", false},
		{"k3s's own coredns Addon stays k3s's", localObj("k3s.cattle.io/v1", "Addon", "kube-system", "coredns", nil, deploy), byContext, "k3s", false},
		{"the same RuntimeClass on k3s without Rancher Desktop", runtime(deploy), k3s, "", false},
		{"the same Addon on an unknown cluster", localObj("k3s.cattle.io/v1", "Addon", "kube-system", "z100-runtimes", nil, deploy), nil, "", false},
	})
}

// check that the objects of the cert-manager release helm-controller installs for Rancher Desktop's chart are Rancher Desktop's, and a release of yours stays Helm's
func TestRancherDesktopReleases(t *testing.T) {
	desktop := &platform.Stage{Result: platform.Decide(append(platform.FromKubeconfig(platform.Kubeconfig{Context: "rancher-desktop"}),
		platform.FromServer("v1.36.4+k3s1", nil)...))}
	const deploy, helmController = "deploy@lima-rancher-desktop", "helm-controller@lima-rancher-desktop"
	chart := func() *resource.Object {
		o := k3sChartObj("cert-manager", "c1", map[string]string{objectsetOwnerGVK: k3sAddonGVK, objectsetOwnerName: "z115-cert-manager", objectsetOwnerNS: "kube-system"}, deploy, helmController)
		_ = unstructured.SetNestedField(o.Object, "cert-manager", "spec", "targetNamespace")
		return o
	}
	deployment := func(managers ...string) *resource.Object {
		return localObj("apps/v1", "Deployment", "cert-manager", "cert-manager", map[string]string{helmReleaseName: "cert-manager", helmReleaseNS: "cert-manager"}, managers...)
	}
	for _, tc := range []struct {
		name string
		objs []*resource.Object
		want snapshotv1alpha1.Source
	}{
		{"cert-manager's Deployment", []*resource.Object{chart(), deployment("helm")}, snapshotv1alpha1.Source_SOURCE_PLATFORM},
		{"helm install cert-manager of your own", []*resource.Object{deployment("helm")}, snapshotv1alpha1.Source_SOURCE_HELM},
	} {
		// invoking Process over the objects, its defined in provenance.go
		out, _, err := LabelClassifier{Platform: desktop}.Process(context.Background(), tc.objs)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		o := out[len(out)-1]
		if o.Provenance.Source != tc.want {
			t.Errorf("%s: source %v, want %v", tc.name, o.Provenance.Source, tc.want)
		}
		// checking if its Rancher Desktop's, if so the evidence names its chart
		if tc.want == snapshotv1alpha1.Source_SOURCE_PLATFORM && (o.Provenance.Manager != "rancher-desktop" || o.Provenance.Evidence["helmChart"] != "kube-system/cert-manager") {
			t.Errorf("%s: provenance %v, want rancher-desktop with its chart", tc.name, o.Provenance)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests the platform rules of the classifier, the objects EKS, kubeadm and kind create that the export leaves out

package provenance

import (
	"context"
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that the objects EKS creates and keeps are the platform's, by label, field manager, name or CRD group, and a user's own lookalikes arent
func TestPlatform(t *testing.T) {
	// mk builds a cluster-scoped object with the given labels and field managers
	mk := func(apiVersion, kind, name string, labels map[string]string, managers ...string) *resource.Object {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind}}
		u.SetName(name)
		u.SetLabels(labels)
		var mf []metav1.ManagedFieldsEntry
		// listing one managedFields entry per manager
		for _, m := range managers {
			mf = append(mf, metav1.ManagedFieldsEntry{Manager: m})
		}
		u.SetManagedFields(mf)
		return resource.New(u)
	}
	// inKubeSystem moves an object to kube-system
	inKubeSystem := func(o *resource.Object) *resource.Object {
		o.SetNamespace("kube-system")
		return o
	}
	// statusBy adds a status-only write by manager m, which doesnt change what the export keeps
	statusBy := func(o *resource.Object, m string) *resource.Object {
		o.SetManagedFields(append(o.GetManagedFields(), metav1.ManagedFieldsEntry{Manager: m, Subresource: "status"}))
		return o
	}
	gp2 := mk("storage.k8s.io/v1", "StorageClass", "gp2", nil, "kubectl-client-side-apply")
	gp2.Object["provisioner"] = "kubernetes.io/aws-ebs"
	myGP2 := mk("storage.k8s.io/v1", "StorageClass", "gp2", nil, "kubectl-client-side-apply")
	myGP2.Object["provisioner"] = "ebs.csi.aws.com"
	// going over each object and whether its the platform's
	for _, tc := range []struct {
		name string
		o    *resource.Object
		want bool
	}{
		{"add-on label", mk("apps/v1", "Deployment", "metrics-server", map[string]string{"app.kubernetes.io/managed-by": "EKS", "app.kubernetes.io/instance": "metrics-server"}, "eks", "kube-controller-manager"), true},
		{"auto mode label", mk("karpenter.sh/v1", "NodePool", "system", map[string]string{"app.kubernetes.io/managed-by": "eks"}, "eks-auto-mode"), true},
		{"only EKS managers", mk("rbac.authorization.k8s.io/v1", "Role", "x", nil, "eks-internal", "kube-apiserver"), true},
		{"Auto Mode's resource optimizer policy", mk("admissionregistration.k8s.io/v1", "MutatingAdmissionPolicy", "resource-optimization.eks.amazonaws.com", nil, "eks-resource-optimizer"), true},
		{"EKS manager and a person", mk("v1", "ConfigMap", "x", nil, "eks", "kubectl-edit"), false},
		{"EKS manager and another's status write", statusBy(mk("eks.amazonaws.com/v1", "TargetGroupBinding", "x", nil, "eks-auto-mode"), "my-controller"), true},
		{"only a status write by EKS", statusBy(mk("v1", "ConfigMap", "x", nil), "eks"), false},
		{"eks: RBAC applied with kubectl", mk("rbac.authorization.k8s.io/v1", "ClusterRole", "eks:addon-manager", nil, "kubectl-client-side-apply"), true},
		{"bootstrap webhook", mk("admissionregistration.k8s.io/v1", "MutatingWebhookConfiguration", "pod-identity-webhook", nil, "kubectl-client-side-apply"), true},
		{"EKS gp2", gp2, true},
		{"own gp2", myGP2, false},
		{"VPC CNI CRD", mk("apiextensions.k8s.io/v1", "CustomResourceDefinition", "policyendpoints.networking.k8s.aws", nil, "kubectl-client-side-apply", "kube-apiserver"), true},
		{"own CRD", mk("apiextensions.k8s.io/v1", "CustomResourceDefinition", "widgets.example.com", nil, "kubectl-client-side-apply", "kube-apiserver"), false},
		{"own ClusterRole", mk("rbac.authorization.k8s.io/v1", "ClusterRole", "reader", nil, "kubectl-client-side-apply"), false},
		// the namespaces Kubernetes creates in every cluster are the cluster's own while no one set a label or annotation on them, see TestBuiltinNamespaceEdit
		{"built-in namespace", mk("v1", "Namespace", "kube-system", nil, "kube-apiserver"), true},
		{"built-in namespace kubectl wrote with no fields known", mk("v1", "Namespace", "kube-system", nil, "kubectl"), true},
		{"own namespace", mk("v1", "Namespace", "shop", nil, "kubectl"), false},
		{"no managers", mk("v1", "ConfigMap", "x", nil), false},
		{"aws-auth as EKS wrote it", inKubeSystem(mk("v1", "ConfigMap", "aws-auth", nil, "Kubernetes Java Client")), true},
		{"aws-auth once you edit it", inKubeSystem(mk("v1", "ConfigMap", "aws-auth", nil, "Kubernetes Java Client", "kubectl-edit")), false},
		{"the Java client on another ConfigMap", inKubeSystem(mk("v1", "ConfigMap", "settings", nil, "Kubernetes Java Client")), false},
	} {
		// checking if the classifier calls it the platform's as expected
		got := LabelClassifier{}.Classify(tc.o).Source == snapshotv1alpha1.Source_SOURCE_PLATFORM
		if got != tc.want {
			t.Errorf("%s: platform %v, want %v", tc.name, got, tc.want)
		}
	}
}

// check that the default instance label alone doesnt make an object Argo CD's even with an Application of that name, every Helm chart sets it, and a custom one finds its Application's namespace
func TestInstanceLabelWithoutApplication(t *testing.T) {
	// mk builds a namespaced object with the given labels
	mk := func(apiVersion, kind, ns, name string, labels map[string]string) *resource.Object {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind}}
		u.SetNamespace(ns)
		u.SetName(name)
		u.SetLabels(labels)
		return resource.New(u)
	}
	const custom = "argocd.argoproj.io/instance"
	app := mk("argoproj.io/v1alpha1", "Application", "argocd", "guestbook", nil)
	chart := mk("v1", "ConfigMap", "shop", "ui", map[string]string{DefaultArgoInstanceLabel: "guestbook"})
	tracked := mk("v1", "ConfigMap", "shop", "api", map[string]string{custom: "guestbook"})
	flux := mk("apps/v1", "Deployment", "flux-system", "source-controller", map[string]string{DefaultArgoInstanceLabel: "flux-system"})
	// invoking Process on the four objects, its defined in provenance.go
	out, _, err := LabelClassifier{ArgoInstanceLabel: custom}.Process(context.Background(), []*resource.Object{app, chart, tracked, flux})
	// checking if every object passed through
	if err != nil || len(out) != 4 {
		t.Fatal(err)
	}
	// checking if the default label alone leaves the object unmanaged
	if chart.Provenance.Source != snapshotv1alpha1.Source_SOURCE_UNMANAGED {
		t.Errorf("default label: %v", chart.Provenance)
	}
	// checking if the custom label finds its Application
	if tracked.Provenance.Source != snapshotv1alpha1.Source_SOURCE_ARGO_CD || tracked.Provenance.Manager != "argocd/guestbook" {
		t.Errorf("custom label: %v", tracked.Provenance)
	}
	// checking if Flux's own object with the default label is unmanaged with no finding
	if flux.Provenance.Source != snapshotv1alpha1.Source_SOURCE_UNMANAGED || len(flux.Findings) != 0 {
		t.Errorf("flux: %v %v", flux.Provenance, flux.Findings)
	}
}

// check that kubeadm's objects are the platform's by their field manager on any cluster and the user's once changed, and kind's add-ons count only on a cluster classified as kind
func TestKubeadmAndKind(t *testing.T) {
	// mk builds an object with the given field managers
	mk := func(apiVersion, kind, ns, name string, managers ...string) *resource.Object {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind}}
		u.SetName(name)
		u.SetNamespace(ns)
		// listing one managedFields entry per manager
		var mf []metav1.ManagedFieldsEntry
		for _, m := range managers {
			mf = append(mf, metav1.ManagedFieldsEntry{Manager: m})
		}
		u.SetManagedFields(mf)
		return resource.New(u)
	}
	// statusBy adds a status-only write by manager m, which doesnt change what the export keeps
	statusBy := func(o *resource.Object, m string) *resource.Object {
		o.SetManagedFields(append(o.GetManagedFields(), metav1.ManagedFieldsEntry{Manager: m, Subresource: "status"}))
		return o
	}
	// a cluster classified as kind and one classified as EKS
	kindCluster := &platform.Stage{Result: platform.Decide(platform.FromNodes([]platform.Node{{ProviderID: "kind://docker/x/x"}}))}
	eksCluster := &platform.Stage{Result: platform.Decide(platform.FromKubeconfig(platform.Kubeconfig{Context: "arn:aws:eks:us-east-2:1:cluster/x"}))}
	// a StorageClass for kind's local-path provisioner
	localPath := mk("storage.k8s.io/v1", "StorageClass", "", "standard", "kubectl-client-side-apply")
	localPath.Object["provisioner"] = "rancher.io/local-path"
	// going over each object, the cluster its on and what the classifier should say
	for _, tc := range []struct {
		name    string
		o       *resource.Object
		cluster *platform.Stage
		want    string // the platform manager, or "" for not the platform's
		changed bool   // a PLATFORM_OBJECT_CHANGED finding
	}{
		{"kubeadm's CoreDNS config", mk("v1", "ConfigMap", "kube-system", "coredns", "kubeadm"), nil, "kubeadm", false},
		{"kubeadm's, with the controller manager's status", mk("apps/v1", "Deployment", "kube-system", "coredns", "kubeadm", "kube-controller-manager"), nil, "kubeadm", false},
		{"kubeadm's, with another's status write", statusBy(mk("apps/v1", "Deployment", "kube-system", "coredns", "kubeadm"), "my-controller"), nil, "kubeadm", false},
		{"only a status write by kubeadm", statusBy(mk("v1", "ConfigMap", "kube-system", "settings"), "kubeadm"), nil, "", false},
		{"CoreDNS config edited by a person", mk("v1", "ConfigMap", "kube-system", "coredns", "kubeadm", "kubectl-edit"), nil, "", true},
		{"kubeadm's SA, no manager, on kind", mk("v1", "ServiceAccount", "kube-system", "coredns"), kindCluster, "kubeadm", false},
		{"same SA name on an unknown cluster", mk("v1", "ServiceAccount", "kube-system", "coredns"), nil, "", false},
		{"kindnet on kind", mk("apps/v1", "DaemonSet", "kube-system", "kindnet", "kubectl-create"), kindCluster, "kind", false},
		{"kindnet on EKS is not kind's", mk("apps/v1", "DaemonSet", "kube-system", "kindnet", "kubectl-create"), eksCluster, "", false},
		{"local-path storage class on kind", localPath, kindCluster, "kind", false},
		{"a user's object in local-path-storage on kind", mk("v1", "ConfigMap", "local-path-storage", "local-path-config", "kubectl-client-side-apply"), kindCluster, "kind", false},
		{"a user's ConfigMap on kind", mk("v1", "ConfigMap", "shop", "settings", "kubectl-client-side-apply"), kindCluster, "", false},
		// the rest of what a populated kind cluster (kind 1.37, test/e2e/kind.sh) lists, its own objects and the tools a user installed with kubectl
		{"kindnet's ServiceAccount, no manager, on kind", mk("v1", "ServiceAccount", "kube-system", "kindnet"), kindCluster, "kind", false},
		{"kindnet's ClusterRole on kind", mk("rbac.authorization.k8s.io/v1", "ClusterRole", "", "kindnet", "kubectl-create"), kindCluster, "kind", false},
		{"local-path's ClusterRoleBinding on kind", mk("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "", "local-path-provisioner-bind", "kubectl-client-side-apply"), kindCluster, "kind", false},
		{"the local-path-storage Namespace on kind", mk("v1", "Namespace", "", "local-path-storage", "kubectl-client-side-apply"), kindCluster, "kind", false},
		{"kube-proxy's SA, no manager, on kind", mk("v1", "ServiceAccount", "kube-system", "kube-proxy"), kindCluster, "kubeadm", false},
		{"bootstrap-signer's SA, no manager, on kind", mk("v1", "ServiceAccount", "kube-system", "bootstrap-signer"), kindCluster, "kubeadm", false},
		{"kubeadm's cluster-info with the controller manager's write", mk("v1", "ConfigMap", "kube-public", "cluster-info", "kubeadm", "kube-controller-manager"), kindCluster, "kubeadm", false},
		{"kubeadm's kube-proxy DaemonSet on kind", mk("apps/v1", "DaemonSet", "kube-system", "kube-proxy", "kubeadm", "kube-controller-manager"), kindCluster, "kubeadm", false},
		{"Argo CD's own ConfigMap, installed with kubectl, on kind", mk("v1", "ConfigMap", "argocd", "argocd-cm", "kubectl"), kindCluster, "", false},
		{"Flux's own ResourceQuota, installed with kubectl, on kind", mk("v1", "ResourceQuota", "flux-system", "critical-pods", "kubectl", "kube-apiserver", "kube-controller-manager"), kindCluster, "", false},
	} {
		// invoking Classify, its defined in provenance.go
		p := LabelClassifier{Platform: tc.cluster}.Classify(tc.o)
		got := ""
		// checking if its the platform's, if so its manager is the result
		if p.Source == snapshotv1alpha1.Source_SOURCE_PLATFORM {
			got = p.Manager
		}
		// checking if the only finding says the platform's object was changed
		changed := len(tc.o.Findings) == 1 && tc.o.Findings[0].Code == "PLATFORM_OBJECT_CHANGED"
		// checking if the manager and the finding are as expected
		if got != tc.want || changed != tc.changed {
			t.Errorf("%s: platform %q, changed finding %v; want %q, %v", tc.name, got, changed, tc.want, tc.changed)
		}
	}
}

// check that AKS's and GKE's objects are the platform's by the labels and field managers the platform writes itself, an EnsureExists object only until someone else changes it, and the same managers on another platform, or a user's object, arent
func TestAKSAndGKE(t *testing.T) {
	// the helpers by short names, so each case fits on a line, theyre defined below
	mk, on, in, as, timed, sameSecond := kubeSystemConfigMap, confidentlyOn, movedTo, withAPIVersion, timedWrites, sameSecondWrites
	// the add-on manager's modes, Reconcile keeps the object as the platform wrote it, EnsureExists creates it once
	reconcile := map[string]string{addonModeLabel: "Reconcile"}
	ensure := map[string]string{addonModeLabel: "EnsureExists"}
	// the labels AKS's Eno puts on coredns-custom, and EKS's on its coredns ConfigMap
	eno := map[string]string{managedByLabel: "Eno", "k8s-app": "kube-dns", "kubernetes.io/cluster-service": "true"}
	eksDNS := map[string]string{"eks.amazonaws.com/component": "coredns", "k8s-app": "kube-dns"}
	// going over each object, the cluster its on and what the classifier should say
	for _, tc := range []struct {
		name    string
		o       *resource.Object
		cluster *platform.Stage
		want    string // the platform manager, or "" for not the platform's
		changed bool   // a PLATFORM_OBJECT_CHANGED finding
	}{
		{"AKS's label", mk("cns-config", map[string]string{aksManagedByLabel: "aks"}, "eno"), on(platform.AKS), "aks", false},
		{"an AKS add-on, Reconcile", mk("azure-ip-masq-agent-config", reconcile, "kubectl-client-side-apply"), on(platform.AKS), "aks", false},
		{"a GKE add-on, Reconcile", mk("kube-dns", reconcile, "kube-addon-manager"), on(platform.GKE), "gke", false},
		{"AKS's coredns-custom, as created", mk("coredns-custom", ensure, "eno-reconciler"), on(platform.AKS), "aks", false},
		{"AKS's coredns-custom, edited", mk("coredns-custom", ensure, "eno-reconciler", "kubectl-edit"), on(platform.AKS), "", true},
		// coredns-custom as the kept AKS snapshots have it (2026-12-21 to 12-23), Eno's labels and no add-on mode, its only writer eno-reconciler
		// an edit of yours adds your writer, so its your DNS configuration and stays in the export
		{"AKS's coredns-custom with Eno's labels, as created", mk("coredns-custom", eno, "eno-reconciler"), on(platform.AKS), "aks", false},
		{"AKS's coredns-custom with Eno's labels, applied over", mk("coredns-custom", eno, "eno-reconciler", "kubectl-client-side-apply"), on(platform.AKS), "", false},
		{"AKS's coredns-custom with Eno's labels, edited", mk("coredns-custom", eno, "eno-reconciler", "kubectl-edit"), on(platform.AKS), "", false},
		// GKE's kube-dns ConfigMap is EnsureExists, stub domains you add to it are yours
		{"GKE's kube-dns ConfigMap, edited", mk("kube-dns", ensure, "kube-addon-manager", "kubectl-edit"), on(platform.GKE), "", true},
		// EKS's coredns ConfigMap, the add-on's corefile value is written as eks and comes back from the add-on, a kubectl edit is yours
		{"EKS's coredns ConfigMap, from the add-on", mk("coredns", eksDNS, "eks"), on(platform.EKS), "eks", false},
		{"EKS's coredns ConfigMap, edited", mk("coredns", eksDNS, "eks", "kubectl-edit"), on(platform.EKS), "", false},
		// an EKS Auto Mode Corefile, a kube-system ConfigMap you write and a NodeClass names, nothing of EKS's marks it, so its yours with or without a writer
		{"an Auto Mode Corefile ConfigMap, applied with kubectl", mk("shop-coredns", nil, "kubectl-client-side-apply"), on(platform.EKS), "", false},
		{"an Auto Mode Corefile ConfigMap, with no writer", mk("shop-coredns", nil), on(platform.EKS), "", false},
		{"written only by eno on AKS", mk("upcoming-maintenance-window", nil, "eno"), on(platform.AKS), "aks", false},
		{"azure cni's object", mk("node-network", nil, "dnc-rc", "kube-controller-manager"), on(platform.AKS), "aks", false},
		{"eno on GKE isnt AKS's", mk("settings", nil, "eno"), on(platform.GKE), "", false},
		{"written only by GKE's add-on manager", mk("cluster-autoscaler-status", nil, "kube-addon-manager"), on(platform.GKE), "gke", false},
		{"GKE's manager on AKS isnt GKE's", mk("settings", nil, "glbc"), on(platform.AKS), "", false},
		{"a user's ConfigMap on AKS", mk("settings", nil, "kubectl-client-side-apply"), on(platform.AKS), "", false},
		{"GKE's heartbeat, with no marker, on GKE", mk("gke-common-webhook-heartbeat", nil), on(platform.GKE), "gke", false},
		{"the same name on AKS isnt GKE's", mk("gke-common-webhook-heartbeat", nil), on(platform.AKS), "", false},
		{"eno and a user", timed(mk("settings", nil, "eno", "kubectl-edit")), on(platform.AKS), "", true},
		// GKE's objects found in M1 of v0.3.0
		{"Managed Prometheus's operator in gmp-system", in(mk("collector", nil, "operator"), "gmp-system", "ConfigMap"), on(platform.GKE), "gke", false},
		{"a manager named operator elsewhere isnt GKE's", in(mk("settings", nil, "operator"), "shop", "ConfigMap"), on(platform.GKE), "", false},
		{"Managed Prometheus's OperatorConfig as GKE wrote it", in(mk("config", nil, "kube-addon-manager", "operator"), "gmp-public", "OperatorConfig"), on(platform.GKE), "gke", false},
		{"Managed Prometheus's OperatorConfig once you edit it", timed(in(mk("config", nil, "kube-addon-manager", "operator", "kubectl-edit"), "gmp-public", "OperatorConfig")), on(platform.GKE), "", true},
		// as GKE creates it, EnsureExists, the add-on manager then Managed Prometheus's operator
		{"Managed Prometheus's EnsureExists OperatorConfig as GKE wrote it", timed(in(mk("config", ensure, "kube-addon-manager", "operator"), "gmp-public", "OperatorConfig")), on(platform.GKE), "gke", false},
		{"Managed Prometheus's EnsureExists OperatorConfig, untimed", in(mk("config", ensure, "kube-addon-manager", "operator"), "gmp-public", "OperatorConfig"), on(platform.GKE), "gke", false},
		{"Managed Prometheus's EnsureExists OperatorConfig once you edit it", timed(in(mk("config", ensure, "kube-addon-manager", "operator", "kubectl-edit"), "gmp-public", "OperatorConfig")), on(platform.GKE), "", true},
		// a manager named operator outside Managed Prometheus's namespaces, or off GKE, is someone else's
		{"an EnsureExists add-on a user's operator wrote on GKE", timed(mk("settings", ensure, "kube-addon-manager", "operator")), on(platform.GKE), "", true},
		{"an EnsureExists add-on in gmp-public an operator wrote on AKS", timed(in(mk("config", ensure, "eno-reconciler", "operator"), "gmp-public", "OperatorConfig")), on(platform.AKS), "", true},
		{"kube-dns's autoscaler", mk("kube-dns-autoscaler", nil, "cluster-proportional-autoscaler"), on(platform.GKE), "gke", false},
		{"GKE's cloud-provider ServiceAccount", in(mk("cloud-provider", nil, "kubectl"), "kube-system", "ServiceAccount"), on(platform.GKE), "gke", false},
		{"GKE's leader election Role, written with kubectl", in(mk("system:gke-kcm-ccm-leader-election", nil, "kubectl"), "kube-system", "Role"), on(platform.GKE), "gke", false},
		{"the same Role name on AKS isnt GKE's", in(mk("system:gke-kcm-ccm-leader-election", nil, "kubectl"), "kube-system", "Role"), on(platform.AKS), "", false},
		// AKS's objects found in v0.3.0's Azure run
		{"CoreDNS's autoscaler on AKS", mk("coredns-autoscaler", nil, "cluster-proportional-autoscaler"), on(platform.AKS), "aks", false},
		{"AKS's cluster-autoscaler-status", mk("cluster-autoscaler-status", nil, "cluster-autoscaler"), on(platform.AKS), "aks", false},
		{"AKS's cluster-autoscaler-status, edited", timed(mk("cluster-autoscaler-status", nil, "cluster-autoscaler", "kubectl-edit")), on(platform.AKS), "", true},
		{"AKS's azure-cns ServiceAccount, with no manager", in(mk("azure-cns", nil), "kube-system", "ServiceAccount"), on(platform.AKS), "aks", false},
		{"AKS's bootstrap-signer ServiceAccount, with no manager", in(mk("bootstrap-signer", nil), "kube-system", "ServiceAccount"), on(platform.AKS), "aks", false},
		{"AKS's overlay-upgrade-data, from its own Flux", mk("overlay-upgrade-data", map[string]string{"k8s-app": "overlay-upgrade"}), on(platform.AKS), "aks", false},
		{"the same ServiceAccount name on GKE isnt AKS's", in(mk("azure-cns", nil), "kube-system", "ServiceAccount"), on(platform.GKE), "", false},
		{"azure-cns in another namespace isnt AKS's", in(mk("azure-cns", nil), "shop", "ServiceAccount"), on(platform.AKS), "", false},
		{"AKS's managed Cilium CRD, with Helm's manager", in(mk("ciliumnodeconfigs.cilium.io", nil, "helm"), "", "CustomResourceDefinition"), on(platform.AKS), "aks", false},
		{"a Cilium CRD its operator made on AKS", in(mk("ciliumendpoints.cilium.io", nil, "cilium-operator-generic"), "", "CustomResourceDefinition"), on(platform.AKS), "aks", false},
		{"the same Cilium CRD on GKE is GKE's, its Dataplane V2", in(mk("ciliumnodeconfigs.cilium.io", nil, "helm"), "", "CustomResourceDefinition"), on(platform.GKE), "gke", false},
		{"the same Cilium CRD on EKS isnt the platform's", in(mk("ciliumnodeconfigs.cilium.io", nil, "helm"), "", "CustomResourceDefinition"), on(platform.EKS), "", false},
		// AKS's objects found in the kept AKS Automatic and Standard snapshots (2026-12-21)
		{"the Azure Policy add-on's constraint", in(mk("azurepolicy-k8sazurev2noprivilege-0123456789", nil, "azurepolicyaddon"), "", "K8sAzureV2NoPrivilege"), on(platform.AKS), "aks", false},
		{"the Azure Policy add-on's manager on GKE isnt AKS's", in(mk("shop-labels", nil, "azurepolicyaddon"), "", "K8sRequiredLabels"), on(platform.GKE), "", false},
		{"the Azure Policy add-on's template", as(in(mk("k8sazurev2noprivilege", nil, "azurepolicyaddon"), "", "ConstraintTemplate"), "templates.gatekeeper.sh/v1"), on(platform.AKS), "aks", false},
		{"the same template on GKE isnt AKS's", as(in(mk("k8sazurev2noprivilege", nil, "azurepolicyaddon"), "", "ConstraintTemplate"), "templates.gatekeeper.sh/v1"), on(platform.GKE), "", false},
		{"the Azure Policy add-on's Gatekeeper config", as(in(mk("config", nil, "azurepolicyaddon"), "gatekeeper-system", "Config"), "config.gatekeeper.sh/v1alpha1"), on(platform.AKS), "aks", false},
		{"the same Gatekeeper config on GKE isnt AKS's", as(in(mk("config", nil, "azurepolicyaddon"), "gatekeeper-system", "Config"), "config.gatekeeper.sh/v1alpha1"), on(platform.GKE), "", false},
		{"a cluster extension's settings", mk("extension-immutable-values", nil, "ConfigurationAgent"), on(platform.AKS), "aks", false},
		{"an add-on's identity token", in(mk("aad-msi-auth-token", nil, "addon-token-reconciler"), "kube-system", "Secret"), on(platform.AKS), "aks", false},
		{"Azure Monitor's TLS Secret", in(mk("ama-metrics-operator-targets-client-tls-secret", nil, "configurationreader"), "kube-system", "Secret"), on(platform.AKS), "aks", false},
		{"a deployment safeguards policy", in(mk("aks-managed-baseline-apparmor", nil, "guardrails"), "", "ValidatingAdmissionPolicy"), on(platform.AKS), "aks", false},
		{"App Routing's gateway ServiceAccount", in(mk("web-approuting-istio", nil, "istio.aks.azure.com/gateway-controller"), "shop", "ServiceAccount"), on(platform.AKS), "aks", false},
		{"a node health record, written as controller", as(in(mk("boot-0123abcd-aks-system-00000", nil, "controller", "nodechecker"), "", "CheckNodeHealth"), "clusterhealthmonitor.azure.com/v1alpha1"), on(platform.AKS), "aks", false},
		{"the same group on GKE isnt AKS's", as(in(mk("boot-0123abcd", nil, "controller"), "", "CheckNodeHealth"), "clusterhealthmonitor.azure.com/v1alpha1"), on(platform.GKE), "", false},
		{"the node health monitor's ServiceAccount, with no manager", in(mk("checknodehealth-checker", nil), "kube-system", "ServiceAccount"), on(platform.AKS), "aks", false},
		// AKS's own Flux, from its control plane, and its managed VPA's Helm hooks (2026-12-21)
		{"an add-on AKS's own Flux applied", in(mk("system:vpa-actor", map[string]string{"helm.toolkit.fluxcd.io/name": "overlay-vpa-adapter-helmrelease", "helm.toolkit.fluxcd.io/namespace": "0123456789abcdef01234567"}, "helm-controller"), "", "ClusterRole"), on(platform.AKS), "aks", false},
		{"an add-on AKS's own Flux applied with a Kustomization", mk("upgrade-data", map[string]string{"kustomize.toolkit.fluxcd.io/name": "overlay", "kustomize.toolkit.fluxcd.io/namespace": "0123456789abcdef01234567"}, "kustomize-controller"), on(platform.AKS), "aks", false},
		{"a HelmRelease of yours on AKS isnt AKS's", in(mk("web", map[string]string{"helm.toolkit.fluxcd.io/name": "web", "helm.toolkit.fluxcd.io/namespace": "flux-system"}, "helm-controller"), "shop", "Deployment"), on(platform.AKS), "", false},
		{"an uppercase hex namespace isnt AKS's", in(mk("web", map[string]string{"helm.toolkit.fluxcd.io/name": "web", "helm.toolkit.fluxcd.io/namespace": "0123456789ABCDEF01234567"}, "helm-controller"), "shop", "Deployment"), on(platform.AKS), "", false},
		{"the control plane's namespace on GKE isnt AKS's", in(mk("web", map[string]string{"helm.toolkit.fluxcd.io/name": "web", "helm.toolkit.fluxcd.io/namespace": "0123456789abcdef01234567"}, "helm-controller"), "shop", "Deployment"), on(platform.GKE), "", false},
		{"AKS's managed VPA's Helm hook", in(mk("vpa-webhook-tls-manager-webhook", nil, "helm-controller"), "", "ClusterRole"), on(platform.AKS), "aks", false},
		{"AKS's managed VPA's webhook config", mk("vpa-webhook-config", nil, "helm-controller"), on(platform.AKS), "aks", false},
		// node auto-provisioning's default NodePool, which AKS's own Flux applies, after the user caps it (kept AKS Automatic snapshots, 2026-12-25)
		{"AKS's default NodePool, with Karpenter's writes", as(in(mk("default", map[string]string{"helm.toolkit.fluxcd.io/name": "karpenter-nodepools", "helm.toolkit.fluxcd.io/namespace": "0123456789abcdef01234567"}, "helm-controller", "karpenter"), "", "NodePool"), "karpenter.sh/v1"), on(platform.AKS), "aks", false},
		{"AKS's default NodePool, patched", as(in(mk("default", map[string]string{"helm.toolkit.fluxcd.io/name": "karpenter-nodepools", "helm.toolkit.fluxcd.io/namespace": "0123456789abcdef01234567"}, "helm-controller", "karpenter", "kubectl-patch"), "", "NodePool"), "karpenter.sh/v1"), on(platform.AKS), "", true},
		{"the same hook name on GKE isnt AKS's", in(mk("vpa-webhook-tls-manager-webhook", nil, "helm-controller"), "", "ClusterRole"), on(platform.GKE), "", false},
		// GKE's objects found in the kept GKE Standard and Autopilot snapshots (2026-12-21 to 12-23)
		{"the egress NAT controller's ip-masq-agent", mk("ip-masq-agent", nil, "egress-nat-controller"), on(platform.GKE), "gke", false},
		{"the GKE Gateway controller's GatewayClass", in(mk("gke-l7-rilb", nil, "Google GKE Gateway Controller"), "", "GatewayClass"), on(platform.GKE), "gke", false},
		{"a MachineConfig GKE writes per machine family", in(mk("e2", nil, "machine-config-sot-controller"), "", "MachineConfig"), on(platform.GKE), "gke", false},
		{"Dataplane V2's fast start config, as GKE wrote it", mk("dpv2-fast-start-config", ensure, "kube-addon-manager", "fast-start-controller"), on(platform.GKE), "gke", false},
		{"Dataplane V2's fast start config, edited", mk("dpv2-fast-start-config", ensure, "kube-addon-manager", "fast-start-controller", "kubectl-edit"), on(platform.GKE), "", true},
		{"Autopilot's Managed Prometheus operator", in(mk("collector", nil, "operator"), "gke-gmp-system", "ConfigMap"), on(platform.GKE), "gke", false},
		{"a Cilium CRD on GKE's Dataplane V2", in(mk("ciliumendpoints.cilium.io", nil, "cilium-operator-generic"), "", "CustomResourceDefinition"), on(platform.GKE), "gke", false},
		{"GKE's managed VPA webhook", in(mk("gke-vpa-webhook-config", nil, "vpa-admission-controller"), "", "MutatingWebhookConfiguration"), on(platform.GKE), "gke", false},
		{"a VPA webhook you install on GKE", in(mk("vpa-webhook-config", nil, "vpa-admission-controller"), "", "MutatingWebhookConfiguration"), on(platform.GKE), "", false},
		// add-on objects found replaying the kept EKS, AKS and GKE snapshots (2026-12-25)
		{"AKS's managed VPA webhook, labeled managed-by aks", in(mk("vpa-webhook-config", map[string]string{managedByLabel: "aks"}, "webhook-tls-manager"), "", "MutatingWebhookConfiguration"), on(platform.AKS), "aks", false},
		{"AKS's managed VPA TLS Secret, labeled managed-by aks", in(mk("vpa-tls-certs", map[string]string{managedByLabel: "aks"}, "webhook-tls-manager"), "kube-system", "Secret"), on(platform.AKS), "aks", false},
		{"managed-by aks on GKE isnt AKS's", in(mk("vpa-tls-certs", map[string]string{managedByLabel: "aks"}, "webhook-tls-manager"), "kube-system", "Secret"), on(platform.GKE), "", false},
		{"a cluster extension's chart, written by the extension manager", in(mk("ama-logs-reader", nil, "extensionmanager"), "", "ClusterRole"), on(platform.AKS), "aks", false},
		{"a cluster extension's config, by the configuration agent and the extension manager", in(mk("ama-logs", nil, "ConfigurationAgent", "extensionmanager"), "kube-system", "ExtensionConfig"), on(platform.AKS), "aks", false},
		{"a cluster extension's chart, edited", timed(in(mk("ama-logs-reader", nil, "extensionmanager", "kubectl-edit"), "", "ClusterRole")), on(platform.AKS), "", true},
		{"the extension manager on GKE isnt AKS's", in(mk("reader", nil, "extensionmanager"), "", "ClusterRole"), on(platform.GKE), "", false},
		{"the CloudWatch add-on's namespace, with no manager", in(mk("amazon-cloudwatch", nil), "", "Namespace"), on(platform.EKS), "eks", false},
		{"the Secrets Manager CSI add-on's namespace, with no manager", in(mk("aws-secrets-manager", nil), "", "Namespace"), on(platform.EKS), "eks", false},
		{"the CloudWatch agent's ServiceAccount, with no manager", in(mk("cloudwatch-agent", nil), "amazon-cloudwatch", "ServiceAccount"), on(platform.EKS), "eks", false},
		{"the CloudWatch namespace applied with kubectl", in(mk("amazon-cloudwatch", nil, "kubectl-client-side-apply"), "", "Namespace"), on(platform.EKS), "", false},
		{"the CloudWatch namespace on AKS isnt EKS's", in(mk("amazon-cloudwatch", nil), "", "Namespace"), on(platform.AKS), "", false},
		{"the CloudWatch namespace with no platform", in(mk("amazon-cloudwatch", nil), "", "Namespace"), nil, "", false},
		// an object a writers rule would claim, changed by someone else since, is exported with a finding, as an EnsureExists one is
		{"AKS's coredns-custom with no add-on label, edited", timed(mk("coredns-custom", nil, "eno-reconciler", "kubectl-edit")), on(platform.AKS), "", true},
		{"an EKS object, edited", timed(mk("settings", nil, "eks", "kubectl-patch")), on(platform.EKS), "", true},
		{"an EKS object, edited, on an unknown cluster", timed(mk("settings", nil, "eks-internal", "kubectl-edit")), nil, "", true},
		{"GKE's object, edited", timed(mk("kube-dns-autoscaler", nil, "cluster-proportional-autoscaler", "kubectl-edit")), on(platform.GKE), "", true},
		{"edited with no write times", mk("settings", nil, "eno", "kubectl-edit"), on(platform.AKS), "", false},
		{"AKS's object written later by another cluster component", timed(mk("settings", nil, "eno", "karpenter")), on(platform.AKS), "", false},
		{"a user's object with a platform-like name, written later by AKS", timed(mk("coredns-custom", nil, "kubectl-create", "eno")), on(platform.AKS), "", false},
		{"a user's NodePool EKS Auto Mode adds its finalizer to in the same second", sameSecond(mk("shop", nil, "eks-auto-mode", "kubectl-client-side-apply")), on(platform.EKS), "", false},
		{"a user's object a platform controller only added metadata to", timed(mk("shop", nil, "eks-auto-mode", "kubectl-client-side-apply"), "eks-auto-mode"), on(platform.EKS), "", false},
		{"eno and a user on GKE isnt AKS's", timed(mk("settings", nil, "eno", "kubectl-edit")), on(platform.GKE), "", false},
		{"operator and a user outside GKE's namespaces", timed(in(mk("settings", nil, "operator", "kubectl-edit"), "shop", "ConfigMap")), on(platform.GKE), "", false},
		{"a Cilium CRD on AKS, edited, stays AKS's by name", timed(in(mk("ciliumendpoints.cilium.io", nil, "eno", "kubectl-edit"), "", "CustomResourceDefinition")), on(platform.AKS), "aks", false},
		{"AKS's coredns-custom, EnsureExists, edited, says so once", timed(mk("coredns-custom", ensure, "eno-reconciler", "kubectl-edit")), on(platform.AKS), "", true},
		// an EnsureExists object goes by who wrote it after its creator, by write time, managedFields list a server-side apply first
		{"AKS's coredns-custom, edited with a server-side apply", withWrites(mk("coredns-custom", ensure),
			mfEntry("kubectl", applyOp, 60, contentFields), mfEntry("eno-reconciler", updateOp, 0, contentFields)), on(platform.AKS), "", true},
		{"AKS's coredns-custom, a controller added its finalizer", withWrites(mk("coredns-custom", ensure),
			mfEntry("eno-reconciler", updateOp, 0, contentFields), mfEntry("shop-controller", updateOp, 60, finalizerFields)), on(platform.AKS), "aks", false},
		{"AKS's coredns-custom, edited in the second AKS created it", withWrites(mk("coredns-custom", ensure),
			mfEntry("eno-reconciler", updateOp, 0, contentFields), mfEntry("kubectl-edit", updateOp, 0, contentFields)), on(platform.AKS), "", true},
		{"Dataplane V2's fast start config, as GKE wrote it in one second", withWrites(mk("dpv2-fast-start-config", ensure),
			mfEntry("fast-start-controller", applyOp, 0, contentFields), mfEntry("kube-addon-manager", updateOp, 0, contentFields)), on(platform.GKE), "gke", false},
	} {
		// invoking Classify, its defined in provenance.go
		p := LabelClassifier{Platform: tc.cluster}.Classify(tc.o)
		got := ""
		// checking if its the platform's, if so its manager is the result
		if p.Source == snapshotv1alpha1.Source_SOURCE_PLATFORM {
			got = p.Manager
		}
		// checking if the only finding says the platform's object was changed
		changed := len(tc.o.Findings) == 1 && tc.o.Findings[0].Code == "PLATFORM_OBJECT_CHANGED"
		// checking if the manager and the finding are as expected
		if got != tc.want || changed != tc.changed {
			t.Errorf("%s: platform %q, changed finding %v; want %q, %v", tc.name, got, changed, tc.want, tc.changed)
		}
	}
}

// kubeSystemConfigMap builds a kube-system ConfigMap with the given labels and field managers
func kubeSystemConfigMap(name string, labels map[string]string, managers ...string) *resource.Object {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap"}}
	u.SetName(name)
	u.SetNamespace("kube-system")
	u.SetLabels(labels)
	// listing one managedFields entry per manager
	var mf []metav1.ManagedFieldsEntry
	for _, m := range managers {
		mf = append(mf, metav1.ManagedFieldsEntry{Manager: m})
	}
	u.SetManagedFields(mf)
	return resource.New(u)
}

// confidentlyOn builds a platform stage confident the cluster is distribution d
func confidentlyOn(d platform.Distribution) *platform.Stage {
	return &platform.Stage{Result: &platform.Classification{Distribution: d, Confidence: platform.HighConfidence}}
}

// movedTo moves an object to another namespace and kind, for the cases that need them
func movedTo(o *resource.Object, ns, kind string) *resource.Object {
	o.SetNamespace(ns)
	o.SetKind(kind)
	return o
}

// withAPIVersion sets an object's API version, for the cases that need a group
func withAPIVersion(o *resource.Object, apiVersion string) *resource.Object {
	o.SetAPIVersion(apiVersion)
	return o
}

// timedWrites gives each managedFields entry a write time a minute after the one before, with content fields, or only metadata for the managers in metaOnly
func timedWrites(o *resource.Object, metaOnly ...string) *resource.Object {
	mf := o.GetManagedFields()
	base := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	for i := range mf {
		t := metav1.NewTime(base.Add(time.Duration(i) * time.Minute))
		mf[i].Time = &t
		mf[i].FieldsV1 = metav1.NewFieldsV1(`{"f:data":{}}`)
		// checking if the manager writes only metadata, like a controller adding its finalizer
		if slices.Contains(metaOnly, mf[i].Manager) {
			mf[i].FieldsV1 = metav1.NewFieldsV1(`{"f:metadata":{"f:finalizers":{}}}`)
		}
	}
	o.SetManagedFields(mf)
	return o
}

// sameSecondWrites gives every managedFields entry the same write time, with content fields
func sameSecondWrites(o *resource.Object) *resource.Object {
	mf := o.GetManagedFields()
	t := metav1.NewTime(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
	for i := range mf {
		mf[i].Time, mf[i].FieldsV1 = &t, metav1.NewFieldsV1(`{"f:data":{}}`)
	}
	o.SetManagedFields(mf)
	return o
}

// TestAKSFluxObjectChanged checks that an object of AKS's own Flux someone changed is the user's, applied by hand, not a Flux object whose Flux is missing
func TestAKSFluxObjectChanged(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "karpenter.sh/v1", "kind": "NodePool"}}
	u.SetName("default")
	u.SetLabels(map[string]string{fluxHelmName: "karpenter-nodepools", fluxHelmNS: "0123456789abcdef01234567"})
	u.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "helm-controller"}, {Manager: "karpenter"}, {Manager: "kubectl-patch"}})
	o := resource.New(u)
	aks := &platform.Stage{Result: &platform.Classification{Distribution: platform.AKS, Confidence: platform.HighConfidence}}
	// invoking Process, as an export does, with a Flux of the user's in the cluster so a missing manager would be flagged, its defined in provenance.go
	flux := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization"}}
	flux.SetName("apps")
	flux.SetNamespace("flux-system")
	out, _, err := LabelClassifier{Platform: aks}.Process(context.Background(), []*resource.Object{o, resource.New(flux)})
	if err != nil {
		t.Fatal(err)
	}
	// checking if its unmanaged with only the changed finding
	if p := out[0].Provenance; p.Source != snapshotv1alpha1.Source_SOURCE_UNMANAGED || len(out[0].Findings) != 1 || out[0].Findings[0].Code != "PLATFORM_OBJECT_CHANGED" {
		t.Errorf("got %v %q with findings %v, want unmanaged with PLATFORM_OBJECT_CHANGED", p.Source, p.Manager, out[0].Findings)
	}
}

// check that a writer whose managedFields entry owns nothing the object holds, like a kubectl label entry the API server keeps owning an empty labels map
// after another manager took the label and dropped it (seen on kind 1.37), doesnt make a platform's object the user's, and a label the user still owns does
func TestEmptyEntryNotAWriter(t *testing.T) {
	// mk builds a kube-system ConfigMap the platform manager wrote, with a kubectl label entry owning labels, and the labels the object holds
	mk := func(name, manager, labelFields string, labels map[string]string) *resource.Object {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "data": map[string]any{"kubelet": "x"}}}
		u.SetName(name)
		u.SetNamespace("kube-system")
		u.SetLabels(labels)
		created, labeled := metav1.NewTime(time.Unix(1000, 0)), metav1.NewTime(time.Unix(2000, 0))
		u.SetManagedFields([]metav1.ManagedFieldsEntry{
			{Manager: manager, Operation: metav1.ManagedFieldsOperationUpdate, Time: &created, FieldsV1: metav1.NewFieldsV1(`{"f:data":{".":{},"f:kubelet":{}}}`)},
			{Manager: "kubectl-label", Operation: metav1.ManagedFieldsOperationUpdate, Time: &labeled, FieldsV1: metav1.NewFieldsV1(`{"f:metadata":{"f:labels":` + labelFields + `}}`)},
		})
		return resource.New(u)
	}
	kind := &platform.Stage{Result: platform.Decide(platform.FromNodes([]platform.Node{{ProviderID: "kind://docker/x/x"}}))}
	team := map[string]string{"team": "shop"}
	// going over each object and what the classifier should say
	for _, tc := range []struct {
		name    string
		o       *resource.Object
		want    string // the platform manager, or "" for not the platform's
		changed bool   // a PLATFORM_OBJECT_CHANGED finding
	}{
		{"kubeadm's, with an empty labels entry", mk("kubelet-config", "kubeadm", `{}`, nil), "kubeadm", false},
		{"kubeadm's, labeled by you", mk("kubelet-config", "kubeadm", `{".":{},"f:team":{}}`, team), "", true},
		{"EKS's, with an empty labels entry", mk("eks-settings", "eks", `{}`, nil), "eks", false},
		{"EKS's, labeled by you", mk("eks-settings", "eks", `{".":{},"f:team":{}}`, team), "", true},
	} {
		// invoking Classify, its defined in provenance.go
		p := LabelClassifier{Platform: kind}.Classify(tc.o)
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

// check that a bare labels entry doesnt make a platform object the user's when the object carries the platform's own label, as platform objects nearly always do (seen on kind 1.37)
func TestEmptyEntryOnLabeledPlatformObject(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "data": map[string]any{"kubelet": "x"}}}
	u.SetName("kubelet-config")
	u.SetNamespace("kube-system")
	u.SetLabels(map[string]string{"k8s-app": "kubelet"})
	t1, t2 := metav1.NewTime(time.Unix(1000, 0)), metav1.NewTime(time.Unix(2000, 0))
	u.SetManagedFields([]metav1.ManagedFieldsEntry{
		{Manager: "kubeadm", Operation: metav1.ManagedFieldsOperationUpdate, Time: &t1, FieldsV1: metav1.NewFieldsV1(`{"f:data":{".":{},"f:kubelet":{}},"f:metadata":{"f:labels":{".":{},"f:k8s-app":{}}}}`)},
		{Manager: "kubectl-label", Operation: metav1.ManagedFieldsOperationUpdate, Time: &t2, FieldsV1: metav1.NewFieldsV1(`{"f:metadata":{"f:labels":{}}}`)},
	})
	o := resource.New(u)
	kind := &platform.Stage{Result: platform.Decide(platform.FromNodes([]platform.Node{{ProviderID: "kind://docker/x/x"}}))}
	// invoking Classify, its defined in provenance.go
	p := LabelClassifier{Platform: kind}.Classify(o)
	if p.Source != snapshotv1alpha1.Source_SOURCE_PLATFORM || p.Manager != "kubeadm" || len(o.Findings) != 0 {
		t.Errorf("source %v manager %q findings %v, want kubeadm's platform object with no finding", p.Source, p.Manager, o.Findings)
	}
}

// check that an EKS add-on object EKS leaves unmarked is still EKS's by name when its only writer is a bare labels entry, which counts as no writer, and not when someone really wrote it
func TestEmptyEntryEKSUnmarkedAddon(t *testing.T) {
	// mk builds the cloudwatch-agent ServiceAccount with one kubectl-label entry owning fields
	mk := func(fields string) *resource.Object {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ServiceAccount"}}
		u.SetName("cloudwatch-agent")
		u.SetNamespace("amazon-cloudwatch")
		u.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "kubectl-label", Operation: metav1.ManagedFieldsOperationUpdate, FieldsV1: metav1.NewFieldsV1(fields)}})
		return resource.New(u)
	}
	eks := confidentlyOn(platform.EKS)
	// invoking Classify, its defined in provenance.go
	if p := (LabelClassifier{Platform: eks}).Classify(mk(`{"f:metadata":{"f:labels":{}}}`)); p.Source != snapshotv1alpha1.Source_SOURCE_PLATFORM || p.Manager != "eks" {
		t.Errorf("bare labels entry: source %v manager %q, want EKS's", p.Source, p.Manager)
	}
	if p := (LabelClassifier{Platform: eks}).Classify(mk(`{"f:metadata":{"f:labels":{".":{},"f:team":{}}}}`)); p.Source == snapshotv1alpha1.Source_SOURCE_PLATFORM {
		t.Errorf("labeled by you: source %v manager %q, want not the platform's", p.Source, p.Manager)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

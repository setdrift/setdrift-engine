// tests the ownership stage and the rules for objects the cluster generates

package ownership

import (
	"context"
	"os"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// obj builds a core Object of the given kind, name and uid in namespace shop, with owner as its controller when given
func obj(kind, name, uid string, owner *metav1.OwnerReference) *resource.Object {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion("v1")
	u.SetKind(kind)
	u.SetNamespace("shop")
	u.SetName(name)
	u.SetUID(types.UID(uid))
	if owner != nil {
		yes := true
		owner.Controller = &yes
		u.SetOwnerReferences([]metav1.OwnerReference{*owner})
	}
	return resource.New(u)
}

// check that children of collected objects, garbage and generated objects are dropped, and an object whose owner wasnt collected is kept with a warning
func TestProcess(t *testing.T) {
	parent := obj("ConfigMap", "parent", "p", nil)
	child := obj("ConfigMap", "child", "c", &metav1.OwnerReference{Kind: "ConfigMap", Name: "parent", UID: "p"})
	garbage := obj("Pod", "garbage", "g", &metav1.OwnerReference{Kind: "Job", Name: "gone", UID: "x"})
	garbage.OwnerStatus = resource.OwnerDeleted
	notCollected := obj("Pod", "w", "w", &metav1.OwnerReference{Kind: "Widget", Name: "w", UID: "y"})
	notCollected.OwnerStatus = resource.OwnerNotCollected
	rootCA := obj("ConfigMap", "kube-root-ca.crt", "r", nil)

	out, findings, err := ControllerOwnerResolver{}.Process(context.Background(),
		[]*resource.Object{parent, child, garbage, notCollected, rootCA})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 || out[0] != parent || out[1] != notCollected {
		t.Fatalf("kept %d objects, want parent and the one with an uncollected owner", len(out))
	}
	if len(notCollected.Findings) != 1 || notCollected.Findings[0].Code != "OWNER_NOT_EXPORTED" {
		t.Errorf("findings %v", notCollected.Findings)
	}
	codes := map[string]bool{}
	for _, f := range findings {
		codes[f.Code] = true
	}
	if !codes["OWNER_DELETED_SKIPPED"] || !codes["GENERATED_SKIPPED"] {
		t.Errorf("capture findings %v", findings)
	}
}

// check that an export of a Calico cluster leaves out Calico's IPAM records, counted under Calico, and keeps the IPPools a person configures
func TestCalicoIPAMDropped(t *testing.T) {
	mk := func(kind, name string) *resource.Object {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "crd.projectcalico.org/v1", "kind": kind}}
		u.SetName(name)
		return resource.New(u)
	}
	pool := mk("IPPool", "default-ipv4-ippool")
	out, findings, err := ControllerOwnerResolver{}.Process(context.Background(), []*resource.Object{
		mk("IPAMBlock", "10-244-1-0-26"), mk("BlockAffinity", "aks-nodepool1-0-10-244-1-0-26"), mk("IPAMHandle", "k8s-pod-network.0f3c"), pool,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0] != pool {
		t.Fatalf("kept %d objects, want only the IPPool", len(out))
	}
	if len(findings) != 1 || findings[0].GetCode() != "GENERATED_SKIPPED" || findings[0].GetCount() != 3 || !strings.Contains(findings[0].GetMessage(), "Calico") {
		t.Fatalf("findings %v, want the 3 IPAM records counted under Calico", findings)
	}
}

// check that a default ServiceAccount counts as generated only until someone adds pull secrets to it
func TestUntouchedDefaultServiceAccount(t *testing.T) {
	sa := obj("ServiceAccount", "default", "s", nil)
	if generatedBy(sa, index{}) == "" {
		t.Error("untouched default ServiceAccount not recognised")
	}
	sa.Object["imagePullSecrets"] = []any{map[string]any{"name": "ecr"}}
	if generatedBy(sa, index{}) != "" {
		t.Error("default ServiceAccount with pull secrets is configuration")
	}
}

// check that only claims named after a claim template, the StatefulSet and a numeric ordinal count as generated
func TestStatefulSetClaims(t *testing.T) {
	idx := newIndex([]*resource.Object{resource.New(&unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1", "kind": "StatefulSet",
		"metadata": map[string]any{"name": "web-db", "namespace": "shop"},
		"spec":     map[string]any{"volumeClaimTemplates": []any{map[string]any{"metadata": map[string]any{"name": "data"}}}},
	}})})
	for name, want := range map[string]bool{"data-web-db-0": true, "data-web-db-12": true, "data-web-db-": false, "data-web-db-a": false, "data-web-0": false} {
		pvc := resource.New(&unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": map[string]any{"name": name, "namespace": "shop"}}})
		if got := generatedBy(pvc, idx) != ""; got != want {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
	}
}

// check that the controllers' ServiceAccounts and the API server's built-in objects count as generated, and look-alikes dont
func TestKubernetesGenerated(t *testing.T) {
	mk := func(apiVersion, kind, ns, name string, managed bool) *resource.Object {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind}}
		u.SetNamespace(ns)
		u.SetName(name)
		if managed {
			u.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "kubectl"}})
		}
		return resource.New(u)
	}
	for _, tc := range []struct {
		o    *resource.Object
		want bool
	}{
		{mk("v1", "ServiceAccount", "kube-system", "deployment-controller", false), true},
		{mk("v1", "ServiceAccount", "kube-system", "aws-cloud-provider", false), true},
		{mk("v1", "ServiceAccount", "kube-system", "podcertificaterequestcleaner", false), true},
		{mk("v1", "ServiceAccount", "kube-system", "deployment-controller", true), false},
		{mk("v1", "ServiceAccount", "kube-system", "my-app", false), false},
		{mk("v1", "ServiceAccount", "shop", "web-controller", false), false},
		{mk("networking.k8s.io/v1", "ServiceCIDR", "", "kubernetes", true), true},
		{mk("discovery.k8s.io/v1", "EndpointSlice", "default", "kubernetes", true), true},
		{mk("certificates.k8s.io/v1", "ClusterTrustBundle", "", "kubernetes.io:kube-apiserver-serving:abc", true), true},
		{mk("scheduling.k8s.io/v1", "PriorityClass", "", "system-node-critical", true), true},
		{mk("scheduling.k8s.io/v1", "PriorityClass", "", "high", true), false},
		{mk("v1", "ConfigMap", "kube-system", "kube-apiserver-legacy-service-account-token-tracking", true), true},
		{mk("cilium.io/v2", "CiliumEndpoint", "shop", "web-6d55c5b86-8wfsc", true), true},
		{mk("cilium.io/v2alpha1", "CiliumEndpointSlice", "", "ces-7bsnrybbw-72qrx", true), true},
		{mk("cilium.io/v2", "CiliumIdentity", "", "12345", true), true},
		{mk("cilium.io/v2", "CiliumNetworkPolicy", "shop", "web", true), false},
		{mk("crd.projectcalico.org/v1", "IPAMBlock", "", "10-244-1-0-26", true), true},
		{mk("crd.projectcalico.org/v1", "BlockAffinity", "", "node-1-10-244-1-0-26", true), true},
		{mk("crd.projectcalico.org/v1", "IPAMHandle", "", "k8s-pod-network.0f3c", true), true},
		{mk("crd.projectcalico.org/v1", "NetworkPolicy", "shop", "web", true), false},
		{mk("crd.projectcalico.org/v1", "IPPool", "", "default-ipv4-ippool", true), false},
	} {
		if got := generatedBy(tc.o, index{}) != ""; got != tc.want {
			t.Errorf("%s: generated %v, want %v", tc.o.Ref(), got, tc.want)
		}
	}
}

// check that the objects add-ons and controllers create for themselves count as generated, from the kept e2e snapshots, and the same kinds a person writes dont
func TestAddOnGenerated(t *testing.T) {
	// mk builds an object in namespace shop with the given labels, annotations and field managers, a manager ending in /status writes the status subresource
	mk := func(apiVersion, kind, name string, labels, ann map[string]string, managers ...string) *resource.Object {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind}}
		u.SetNamespace("shop")
		u.SetName(name)
		u.SetLabels(labels)
		u.SetAnnotations(ann)
		var mf []metav1.ManagedFieldsEntry
		// listing one managedFields entry per manager
		for _, m := range managers {
			e := metav1.ManagedFieldsEntry{Manager: m}
			// checking if its a status write
			if name, ok := strings.CutSuffix(m, "/status"); ok {
				e = metav1.ManagedFieldsEntry{Manager: name, Subresource: "status"}
			}
			mf = append(mf, e)
		}
		u.SetManagedFields(mf)
		return resource.New(u)
	}
	leader := map[string]string{leaderAnnotation: `{"holderIdentity":"web-0"}`}
	istio := map[string]string{"istio.io/config": "true"}
	kubelet := map[string]string{"app.kubernetes.io/managed-by": "prometheus-operator", "app.kubernetes.io/name": "kubelet", "k8s-app": "kubelet"}
	for _, tc := range []struct {
		name string
		o    *resource.Object
		want bool
	}{
		{"leader election lock", mk("v1", "ConfigMap", "web-leader", nil, leader, "web"), true},
		{"a ConfigMap without the lock annotation", mk("v1", "ConfigMap", "web-leader", nil, nil, "web"), false},
		{"istiod's root cert", mk("v1", "ConfigMap", "istio-ca-root-cert", istio, nil, "pilot-discovery"), true},
		{"istiod's CRL", mk("v1", "ConfigMap", "istio-ca-crl", istio, nil, "pilot-discovery"), true},
		{"a ConfigMap named like it without Istio's label", mk("v1", "ConfigMap", "istio-ca-root-cert", nil, nil, "kubectl-client-side-apply"), false},
		{"istiod's self-signed CA", mk("v1", "Secret", "istio-ca-secret", nil, nil, "pilot-discovery"), true},
		{"a CA you put in yourself", mk("v1", "Secret", "istio-ca-secret", nil, nil, "kubectl-create"), false},
		{"KEDA's certificates", mk("v1", "Secret", "kedaorg-certs", nil, nil, "keda"), true},
		{"KEDA's certificates, edited", mk("v1", "Secret", "kedaorg-certs", nil, nil, "keda", "kubectl-edit"), false},
		{"Gatekeeper's per-pod status", mk("status.gatekeeper.sh/v1beta1", "ConstraintPodStatus", "web-0-shop-labels", nil, nil, "gatekeeper"), true},
		{"a Gatekeeper constraint", mk("constraints.gatekeeper.sh/v1beta1", "K8sRequiredLabels", "shop-labels", nil, nil, "kubectl-client-side-apply"), false},
		{"istiod's GatewayClass", mk("gateway.networking.k8s.io/v1", "GatewayClass", "istio-remote", nil, nil, "pilot-discovery", "pilot-discovery/status"), true},
		{"a GatewayClass you apply", mk("gateway.networking.k8s.io/v1", "GatewayClass", "shop", nil, nil, "kubectl-client-side-apply", "pilot-discovery/status"), false},
		{"a GatewayClass from a file", mk("gateway.networking.k8s.io/v1", "GatewayClass", "istio", nil, nil), false},
		{"Eraser's cleanup job", mk("eraser.sh/v1", "ImageJob", "imagejob-abcde", map[string]string{"eraser.sh/job-owner": "imagecollector"}, nil, "eraser"), true},
		{"the Load Balancer Controller's binding for a Gateway", mk("elbv2.k8s.aws/v1beta1", "TargetGroupBinding", "k8s-shop-web-0123456789",
			map[string]string{"gateway.k8s.aws.alb/stack-name": "web", "gateway.k8s.aws.alb/stack-namespace": "shop"}, nil, "controller"), true},
		{"the Load Balancer Controller's binding for a Service", mk("elbv2.k8s.aws/v1beta1", "TargetGroupBinding", "k8s-shop-web-0123456789",
			map[string]string{"service.k8s.aws/stack-name": "web", "service.k8s.aws/stack-namespace": "shop"}, nil, "controller"), true},
		{"the Prometheus Operator's governing Service", mk("v1", "Service", "prometheus-operated", map[string]string{"operated-prometheus": "true"}, nil, "PrometheusOperator"), true},
		{"the Alertmanager governing Service", mk("v1", "Service", "alertmanager-operated", map[string]string{"operated-alertmanager": "true"}, nil), true},
		{"a Service named like it without the operator's label", mk("v1", "Service", "prometheus-operated", nil, nil, "kubectl-client-side-apply"), false},
		{"the operator's kubelet Service", mk("v1", "Service", "monitoring-kubelet", kubelet, nil, "PrometheusOperator"), true},
		{"the operator's kubelet Endpoints", mk("v1", "Endpoints", "monitoring-kubelet", kubelet, nil, "PrometheusOperator"), true},
		{"the operator's kubelet EndpointSlice", mk("discovery.k8s.io/v1", "EndpointSlice", "monitoring-kubelet-abcde", kubelet, nil, "PrometheusOperator"), true},
		{"a kubelet Service you create", mk("v1", "Service", "kubelet", map[string]string{"k8s-app": "kubelet"}, nil, "kubectl-client-side-apply"), false},
		{"a TargetGroupBinding you create", mk("elbv2.k8s.aws/v1beta1", "TargetGroupBinding", "web", nil, nil, "kubectl-client-side-apply"), false},
	} {
		if got := generatedBy(tc.o, index{}) != ""; got != tc.want {
			t.Errorf("%s: generated %v, want %v", tc.name, got, tc.want)
		}
	}
}

// check that a bare labels entry, which owns nothing, doesnt stop an object counting as written by one manager alone
func TestOnlyWriterSkipsEmptyEntry(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Secret"}}
	u.SetManagedFields([]metav1.ManagedFieldsEntry{
		{Manager: "pilot-discovery", FieldsV1: metav1.NewFieldsV1(`{"f:data":{".":{},"f:ca-cert.pem":{}}}`)},
		{Manager: "kubectl-label", FieldsV1: metav1.NewFieldsV1(`{"f:metadata":{"f:labels":{}}}`)},
	})
	// invoking onlyWriter, its defined in generated.go
	if !onlyWriter(resource.New(u), "pilot-discovery") {
		t.Error("bare labels entry counted as a second writer")
	}
}

// check default ServiceAccounts captured from kind v1.37.0, one untouched and the rest each changed one way, kubectl annotate, label, edit,
// client-side and server-side apply, merge and JSON patch and replace, and kube-public's annotated
// only the server-side apply left a managedFields entry, so the untouched one alone counts as generated and every changed one is kept
func TestKindDefaultServiceAccounts(t *testing.T) {
	b, err := os.ReadFile("testdata/kind-default-serviceaccounts.json")
	if err != nil {
		t.Fatal(err)
	}
	var list unstructured.UnstructuredList
	if err := list.UnmarshalJSON(b); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 10 {
		t.Fatalf("%d ServiceAccounts in the capture, want 10", len(list.Items))
	}
	// going over each captured ServiceAccount
	for i := range list.Items {
		o := resource.New(&list.Items[i])
		ns := o.GetNamespace()
		// checking the capture holds the gap, a managedFields entry only from the server-side apply
		if got, want := len(o.GetManagedFields()) > 0, ns == "shop-ssa"; got != want {
			t.Errorf("%s has managedFields %v, want %v", ns, got, want)
		}
		// invoking generatedBy, checking only the untouched one counts as generated, its defined in generated.go
		if got, want := generatedBy(o, index{}) != "", ns == "shop-none"; got != want {
			t.Errorf("%s generated %v, want %v", ns, got, want)
		}
	}
}

// check Crossplane's own package-manager objects, from a kind run of Crossplane 2.5.0 with provider-aws-s3, are generated, and the packages, their dependencies and the runtime configs you install arent
func TestCrossplaneGenerated(t *testing.T) {
	// mk builds a cluster-scoped Crossplane object with the given fields and field managers, a manager ending in /status writes the status subresource
	mk := func(kind, name string, fields map[string]any, managers ...string) *resource.Object {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "pkg.crossplane.io/v1", "kind": kind}}
		for k, v := range fields {
			u.Object[k] = v
		}
		u.SetName(name)
		var mf []metav1.ManagedFieldsEntry
		for _, m := range managers {
			e := metav1.ManagedFieldsEntry{Manager: m}
			if name, ok := strings.CutSuffix(m, "/status"); ok {
				e = metav1.ManagedFieldsEntry{Manager: name, Subresource: "status"}
			}
			mf = append(mf, e)
		}
		u.SetManagedFields(mf)
		return resource.New(u)
	}
	pkgSpec := func(ref string) map[string]any { return map[string]any{"spec": map[string]any{"package": ref}} }
	lock := mk("Lock", "lock", map[string]any{"packages": []any{
		map[string]any{"name": "provider-aws-s3-f63d1caed87f", "source": "xpkg.crossplane.io/crossplane-contrib/provider-aws-s3",
			"dependencies": []any{map[string]any{"package": "xpkg.crossplane.io/crossplane-contrib/provider-family-aws", "type": "Provider"}}},
	}})
	family := mk("Provider", "crossplane-contrib-provider-family-aws", pkgSpec("xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.11.0"), "crossplane", "crossplane/status")
	idx := newIndex([]*resource.Object{lock, family})
	for _, tc := range []struct {
		name string
		o    *resource.Object
		want bool
	}{
		{"the package manager's Lock", lock, true},
		// a dependency is exported with the rest, applied it keeps its version, and missing Crossplane would install the newest one its constraint allows, provenance makes it Crossplane's
		{"a dependency Provider", family, false},
		{"a Provider you apply", mk("Provider", "provider-aws-s3", pkgSpec("xpkg.crossplane.io/crossplane-contrib/provider-aws-s3:v2.11.0"),
			"kubectl-client-side-apply", "crossplane/status"), false},
		{"the default DeploymentRuntimeConfig", mk("DeploymentRuntimeConfig", "default", nil, "crossplane"), true},
		{"the default DeploymentRuntimeConfig, changed", mk("DeploymentRuntimeConfig", "default", nil, "crossplane", "kubectl-patch"), false},
		{"a DeploymentRuntimeConfig you apply", mk("DeploymentRuntimeConfig", "shop-runtime", nil, "kubectl-client-side-apply"), false},
	} {
		if got := generatedBy(tc.o, idx) != ""; got != tc.want {
			t.Errorf("%s: generated %v, want %v", tc.name, got, tc.want)
		}
	}
}

// check the default ManagedResourceActivationPolicy Crossplane's init creates is generated only as init writes it, its managedFields are from a kind run of Crossplane 2.5.0 (12-26)
func TestCrossplaneDefaultActivationPolicy(t *testing.T) {
	// mk builds a ManagedResourceActivationPolicy with one managedFields entry per manager and fields pair, a manager ending in /status writes the status subresource
	mk := func(name string, entries ...string) *resource.Object {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apiextensions.crossplane.io/v1alpha1", "kind": "ManagedResourceActivationPolicy",
			"spec": map[string]any{"activate": []any{"*"}}}}
		u.SetName(name)
		var mf []metav1.ManagedFieldsEntry
		for i := 0; i+1 < len(entries); i += 2 {
			e := metav1.ManagedFieldsEntry{Manager: entries[i], FieldsV1: metav1.NewFieldsV1(entries[i+1])}
			if m, ok := strings.CutSuffix(entries[i], "/status"); ok {
				e.Manager, e.Subresource = m, "status"
			}
			mf = append(mf, e)
		}
		u.SetManagedFields(mf)
		return resource.New(u)
	}
	const (
		initSpec = `{"f:spec":{".":{},"f:activate":{}}}`
		status   = `{"f:status":{".":{},"f:conditions":{}}}`
	)
	for _, tc := range []struct {
		name string
		o    *resource.Object
		want bool
	}{
		{"the default policy as init creates it", mk("default", "crossplane", initSpec, "crossplane/status", status), true},
		// kubectl patch leaves crossplane owning only spec itself and kubectl-patch owning spec.activate
		{"the default policy, patched", mk("default", "crossplane", `{"f:spec":{}}`, "crossplane/status", status, "kubectl-patch", `{"f:spec":{"f:activate":{}}}`), false},
		{"the default policy with a label written as crossplane", mk("default", "crossplane", `{"f:metadata":{"f:labels":{"f:team":{}}},"f:spec":{".":{},"f:activate":{}}}`), false},
		{"the default policy with no recorded fields", mk("default", "crossplane", ""), false},
		{"the default policy from a manifest", mk("default"), false},
		{"a policy you apply", mk("shop-aws", "kubectl-client-side-apply", initSpec), false},
		{"a policy named shop-aws written as crossplane", mk("shop-aws", "crossplane", initSpec), false},
	} {
		if got := generatedBy(tc.o, index{}) != ""; got != tc.want {
			t.Errorf("%s: generated %v, want %v", tc.name, got, tc.want)
		}
	}
}

// check a kept ManagedResourceActivationPolicy named default gets the warning that applying it activates MRDs for good, and another policy doesnt
func TestDefaultActivationPolicyWarning(t *testing.T) {
	mk := func(name string) *resource.Object {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apiextensions.crossplane.io/v1alpha1", "kind": "ManagedResourceActivationPolicy",
			"spec": map[string]any{"activate": []any{"*.s3.aws.m.crossplane.io"}}}}
		u.SetName(name)
		u.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "kubectl-patch", FieldsV1: metav1.NewFieldsV1(`{"f:spec":{"f:activate":{}}}`)}})
		return resource.New(u)
	}
	def, shop := mk("default"), mk("shop-aws")
	out, _, err := ControllerOwnerResolver{}.Process(context.Background(), []*resource.Object{def, shop})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 {
		t.Fatalf("kept %d objects, want 2", len(out))
	}
	if len(def.Findings) != 1 || def.Findings[0].Code != "DEFAULT_ACTIVATION_POLICY" || def.Findings[0].Severity != snapshotv1alpha1.Severity_SEVERITY_WARNING {
		t.Errorf("default policy findings %v, want one DEFAULT_ACTIVATION_POLICY warning", def.Findings)
	}
	if len(shop.Findings) != 0 {
		t.Errorf("shop-aws findings %v, want none", shop.Findings)
	}
}

// check that a generic ephemeral volume's claim, controlled by its Pod, is dropped with the Pod, and an unowned claim is kept
func TestEphemeralVolumeClaim(t *testing.T) {
	pod := obj("Pod", "web", "pod", nil)
	ephemeral := obj("PersistentVolumeClaim", "web-scratch", "eph", &metav1.OwnerReference{APIVersion: "v1", Kind: "Pod", Name: "web", UID: "pod"})
	unowned := obj("PersistentVolumeClaim", "uploads", "up", nil)

	out, findings, err := ControllerOwnerResolver{}.Process(context.Background(), []*resource.Object{pod, ephemeral, unowned})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 || out[0] != pod || out[1] != unowned {
		t.Fatalf("kept %d objects, want the Pod and the unowned claim", len(out))
	}
	if len(findings) != 0 || len(unowned.Findings) != 0 {
		t.Errorf("findings %v, claim findings %v", findings, unowned.Findings)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

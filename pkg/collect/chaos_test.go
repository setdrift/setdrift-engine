// tests the read for the chaos hunt's repros, CH-1, CH-2, CH-3 and CH-7, each one a type or an object the read used to lose without a word

package collect_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clienttesting "k8s.io/client-go/testing"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/pipeline"
)

// check that a ConfigMap whose label and annotation keys kustomize reads as a number or true is left out of a live read with a finding naming the keys, CH-1
// the API server takes "9", "true" and "0x10" as keys, kustomize writes them back unquoted and fails the whole build, so one object made every later command fail
func TestUnbuildableKeysSkipped(t *testing.T) {
	weird := owned("v1", "ConfigMap", "weird", "c1", nil)
	weird.SetLabels(map[string]string{"9": "x", "true": "y", "app": "shop"})
	weird.SetAnnotations(map[string]string{"0x10": "v", "note": "ok"})
	plain := owned("v1", "ConfigMap", "plain", "c2", nil)
	plain.SetLabels(map[string]string{"app": "shop", "app.kubernetes.io/version": "1.0"})
	disc, dyn := fakeCluster([]apiType{namespaceType, configMapType}, owned("v1", "Namespace", "shop", "n1", nil), weird, plain)
	grant(dyn, "admin", "")
	snap, err := pipeline.New(&collect.ClusterCollector{Discovery: disc, Dynamic: dyn, SkipUnbuildable: true}).Run(context.Background(), raceMeta())
	if err != nil {
		t.Fatal(err)
	}
	// checking the weird ConfigMap is left out and the plain one kept
	if got := strings.Join(names(snap), " "); got != "ConfigMap/plain Namespace/shop" {
		t.Errorf("exported %s, want the plain ConfigMap only", got)
	}
	// checking the finding names the object and the keys, never the values
	msg := codes(snap)[collect.UnbuildableKeys]
	for _, want := range []string{"ConfigMap shop/weird", `metadata.labels: "9", "true"`, `metadata.annotations: "0x10"`, "kubectl apply -f"} {
		if !strings.Contains(msg, want) {
			t.Errorf("finding %q lacks %q", msg, want)
		}
	}
	if strings.Contains(msg, `"x"`) || strings.Contains(msg, "note") {
		t.Errorf("finding names a value or a key that builds: %q", msg)
	}
	// checking a read for anything but export keeps the object, its the cluster's truth
	snap, err = pipeline.New(&collect.ClusterCollector{Discovery: disc, Dynamic: dyn}).Run(context.Background(), raceMeta())
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(names(snap), " "); !strings.Contains(got, "ConfigMap/weird") {
		t.Errorf("without SkipUnbuildable: %s", got)
	}
}

// rules answers SelfSubjectRulesReviews with a rule allowing list on resource in the namespaces given, and none elsewhere
func rules(dyn interface {
	PrependReactor(string, string, clienttesting.ReactionFunc)
}, resource string, namespaces ...string) {
	allowed := map[string]bool{}
	for _, ns := range namespaces {
		allowed[ns] = true
	}
	dyn.PrependReactor("create", "selfsubjectrulesreviews", func(a clienttesting.Action) (bool, runtime.Object, error) {
		u := a.(clienttesting.CreateAction).GetObject().(*unstructured.Unstructured)
		ns, _, _ := unstructured.NestedString(u.Object, "spec", "namespace")
		out := u.DeepCopy()
		var rs []any
		// checking if the namespace allows it, if so the rule is there
		if allowed[ns] {
			rs = append(rs, map[string]any{"verbs": []any{"get", "list"}, "apiGroups": []any{""}, "resources": []any{resource}})
		}
		_ = unstructured.SetNestedSlice(out.Object, rs, "status", "resourceRules")
		return true, out, nil
	})
}

// check that a type refused across the cluster, which a Role allows in one namespace, is read there, and the rest is denied per namespace, CH-2
// before, the type was LIST_FAILED for the whole cluster, though -n shop with the same credentials read it
func TestRefusedAcrossReadPerNamespace(t *testing.T) {
	disc, dyn := fakeCluster([]apiType{namespaceType, podType, configMapType},
		owned("v1", "Namespace", "shop", "n1", nil), owned("v1", "Namespace", "kube-system", "n2", nil),
		owned("v1", "ConfigMap", "extra", "c1", nil), inNamespace(owned("v1", "ConfigMap", "coredns", "c2", nil), "kube-system"))
	// the access reviews allow reading across the cluster, as the ClusterRole allows pods there, and lists in shop pass
	grant(dyn, "system:serviceaccount:default:partial", "", "shop")
	// ConfigMaps are refused across the cluster and in kube-system, a Role allows them in shop
	dyn.PrependReactor("list", "configmaps", func(a clienttesting.Action) (bool, runtime.Object, error) {
		if a.GetNamespace() == "shop" {
			return false, nil, nil
		}
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "", errors.New("no"))
	})
	rules(dyn, "configmaps", "shop")
	snap, err := pipeline.New(&collect.ClusterCollector{Discovery: disc, Dynamic: dyn}).Run(context.Background(), raceMeta())
	if err != nil {
		t.Fatal(err)
	}
	// checking shop's ConfigMap was read
	if got := strings.Join(names(snap), " "); !strings.Contains(got, "ConfigMap/extra") || strings.Contains(got, "coredns") {
		t.Errorf("exported %s, want shop's ConfigMap and not kube-system's", got)
	}
	c := codes(snap)
	// checking the type isnt failed across the cluster, and kube-system is named as denied
	if _, failed := c["LIST_FAILED"]; failed {
		t.Errorf("LIST_FAILED = %q, want the type read per namespace", c["LIST_FAILED"])
	}
	if !strings.Contains(c[collect.ListDenied], "in namespace kube-system") {
		t.Errorf("LIST_DENIED = %q, want kube-system named", c[collect.ListDenied])
	}
	// checking the scope records kube-system's ConfigMaps as unread
	found := false
	for _, u := range snap.GetScope().GetUnread() {
		found = found || (u.GetNamespace() == "kube-system" && u.GetKind() == "ConfigMap")
	}
	if !found {
		t.Errorf("unread = %v, want kube-system's ConfigMaps", snap.GetScope().GetUnread())
	}
}

// gizmoV1 and gizmoV1alpha1 are a custom resource served at two versions, v1 preferred and v1alpha1 stored
var (
	gizmoV1       = apiType{"acme.io/v1", "gizmos", "Gizmo", true}
	gizmoV1alpha1 = apiType{"acme.io/v1alpha1", "gizmos", "Gizmo", true}
	crdType       = apiType{"apiextensions.k8s.io/v1", "customresourcedefinitions", "CustomResourceDefinition", false}
)

// check that a custom resource whose preferred version fails, as when its conversion webhook is down, is read at its CRD's storage version, with a finding saying so, CH-3
func TestStorageVersionOnConversionFailure(t *testing.T) {
	crd := owned("apiextensions.k8s.io/v1", "CustomResourceDefinition", "gizmos.acme.io", "d1", nil)
	crd.SetNamespace("")
	_ = unstructured.SetNestedField(crd.Object, map[string]any{
		"group": "acme.io", "scope": "Namespaced", "names": map[string]any{"plural": "gizmos", "kind": "Gizmo"},
		"versions": []any{
			map[string]any{"name": "v1alpha1", "served": true, "storage": true},
			map[string]any{"name": "v1", "served": true, "storage": false},
		},
	}, "spec")
	g1 := owned("acme.io/v1alpha1", "Gizmo", "g1", "g1", nil)
	// discovery lists v1 first, the preferred version, and serves v1alpha1 too
	disc, dyn := fakeCluster([]apiType{namespaceType, crdType, gizmoV1, gizmoV1alpha1}, owned("v1", "Namespace", "shop", "n1", nil), crd, g1)
	grant(dyn, "admin", "")
	// the conversion webhook is down, so a list at v1 fails, as the API server answers it
	dyn.PrependReactor("list", "gizmos", func(a clienttesting.Action) (bool, runtime.Object, error) {
		if a.GetResource().Version == "v1" {
			return true, nil, apierrors.NewInternalError(errors.New(`conversion webhook for acme.io/v1alpha1, Kind=Gizmo failed: Post "https://gizmo-webhook.shop.svc:443/convert": service "gizmo-webhook" not found`))
		}
		return false, nil, nil
	})
	snap, err := pipeline.New(&collect.ClusterCollector{Discovery: disc, Dynamic: dyn}).Run(context.Background(), raceMeta())
	if err != nil {
		t.Fatal(err)
	}
	// checking g1 was read, at v1alpha1
	var version string
	for _, r := range snap.GetResources() {
		if r.GetKind() == "Gizmo" && r.GetName() == "g1" {
			version = r.GetApiVersion()
		}
	}
	if version != "acme.io/v1alpha1" {
		t.Errorf("g1 read at %q, want acme.io/v1alpha1; resources %v", version, names(snap))
	}
	c := codes(snap)
	// checking the read says it used the storage version, and didnt fail the type
	if msg := c[collect.StorageVersionRead]; !strings.Contains(msg, "read at v1alpha1") || !strings.Contains(msg, "conversion webhook") {
		t.Errorf("%s = %q", collect.StorageVersionRead, msg)
	}
	if _, failed := c["LIST_FAILED"]; failed {
		t.Errorf("LIST_FAILED = %q", c["LIST_FAILED"])
	}
}

// check that --from-dir takes metadata.namespace off a cluster-scoped object, as a Helm chart setting .Release.Namespace everywhere writes, and says so, CH-7
// before, a ClusterRole shop/partial-reader didnt match the live ClusterRole partial-reader in a diff, and export filed it under namespaces/shop/
func TestClusterScopedNamespaceCleared(t *testing.T) {
	dir := t.TempDir()
	in := "apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata: {name: partial-reader, namespace: shop}\nrules: []\n" +
		"---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: settings, namespace: shop}\n"
	if err := os.WriteFile(filepath.Join(dir, "a.yaml"), []byte(in), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := collect.FileSource{Dir: dir}.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ns := map[string]string{}
	for _, o := range res.Objects {
		ns[o.GetKind()] = o.GetNamespace()
	}
	// checking the ClusterRole lost its namespace and the ConfigMap kept its own
	if ns["ClusterRole"] != "" || ns["ConfigMap"] != "shop" {
		t.Errorf("namespaces %v", ns)
	}
	var msg string
	for _, f := range res.Findings {
		if f.GetCode() == collect.NamespaceCleared {
			msg = f.GetMessage()
		}
	}
	if !strings.Contains(msg, "rbac.authorization.k8s.io/ClusterRole shop/partial-reader") {
		t.Errorf("%s = %q", collect.NamespaceCleared, msg)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

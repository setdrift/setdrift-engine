// tests the read for the chaos hunt's repros, CH-1, CH-2, CH-3 and CH-7, and a view-only role's refused Secrets, each one a type or an object the read used to lose without a word

package collect_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/finding"
	"setdrift.io/setdrift-engine/pkg/pipeline"
)

// check BadKeys names the label and annotation keys kustomize reads as a number or true, quoted, and none that build, CH-1
// the API server takes "9", "true" and "0x10" as keys, kustomize writes them back unquoted and fails the whole build
func TestBadKeys(t *testing.T) {
	weird := owned("v1", "ConfigMap", "weird", "c1", nil)
	weird.SetLabels(map[string]string{"9": "x", "true": "y", "app": "shop"})
	weird.SetAnnotations(map[string]string{"0x10": "v", "note": "ok"})
	got := strings.Join(collect.BadKeys(weird), "; ")
	if want := `metadata.labels: "9", "true"; metadata.annotations: "0x10"`; got != want {
		t.Errorf("BadKeys = %q, want %q", got, want)
	}
	plain := owned("v1", "ConfigMap", "plain", "c2", nil)
	plain.SetLabels(map[string]string{"app": "shop", "app.kubernetes.io/version": "1.0"})
	if got := collect.BadKeys(plain); len(got) != 0 {
		t.Errorf("plain keys: %v", got)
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
	if msg := c[collect.StorageVersionRead]; !strings.Contains(msg, "read at v1alpha1") || !strings.HasSuffix(msg, "failed: conversion failed (HTTP 500 InternalError)") || strings.Contains(msg, "gizmo-webhook") {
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

// viewOnly takes the types and objects of a fake cluster and gives it back with every type readable but core Secrets, refused in every namespace, as EKS's AmazonEKSViewPolicy does
func viewOnly(types []apiType, objs ...*unstructured.Unstructured) (*fakediscovery.FakeDiscovery, *dynamicfake.FakeDynamicClient) {
	disc, dyn := fakeCluster(types, objs...)
	grant(dyn, "viewer", "")
	dyn.PrependReactor("list", "secrets", func(a clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "", errors.New("view-only"))
	})
	return disc, dyn
}

// check that a view-only role that refuses only Secrets leaves the read complete, with SecretsNotListed and Secrets still unread in the scope
// the owner's call, a refused Secrets list is expected of such a role, so its necessary and complete still
func TestSecretsOnlyRefused(t *testing.T) {
	pod := owned("v1", "Pod", "web", "p1", nil)
	pod.Object["spec"] = map[string]any{"containers": []any{map[string]any{"name": "web", "image": "shop/web:1",
		"env":     []any{map[string]any{"name": "DB_PASSWORD", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "db", "key": "password"}}}},
		"envFrom": []any{map[string]any{"secretRef": map[string]any{"name": "api-keys"}}}}}}
	disc, dyn := viewOnly([]apiType{namespaceType, configMapType, secretType, podType}, owned("v1", "Namespace", "shop", "n1", nil), owned("v1", "ConfigMap", "settings", "c1", nil), pod)
	snap, err := pipeline.New(&collect.ClusterCollector{Discovery: disc, Dynamic: dyn}).Run(context.Background(), raceMeta())
	if err != nil {
		t.Fatal(err)
	}
	c := codes(snap)
	// checking theres no incomplete finding, and the note
	for code := range c {
		if finding.Of(code).Class == finding.Incomplete {
			t.Errorf("%s: %s, want none incomplete", code, c[code])
		}
	}
	if !strings.HasPrefix(c[collect.SecretsNotListed], "Secrets weren't listed (the cluster's role refuses it, as view-only roles like AmazonEKSViewPolicy do)") {
		t.Errorf("SECRETS_NOT_LISTED = %q", c[collect.SecretsNotListed])
	}
	// checking the scope records Secrets as unread
	found := false
	for _, u := range snap.GetScope().GetUnread() {
		found = found || (u.GetGroup() == "" && u.GetKind() == "Secret")
	}
	if !found {
		t.Errorf("unread = %v, want Secrets", snap.GetScope().GetUnread())
	}
	// checking the inventory names the Secrets the Pod reads, by name and key, for RESTORE.md
	var refs []string
	for _, r := range snap.GetInventory().GetSecretReferences() {
		refs = append(refs, fmt.Sprintf("%s/%s%v%v", r.GetNamespace(), r.GetName(), r.GetKeys(), r.GetAllKeys()))
	}
	if got := strings.Join(refs, " "); got != "shop/api-keys[]true shop/db[password]false" {
		t.Errorf("secret references %s", got)
	}
	// checking another type refused with Secrets is still incomplete
	disc, dyn = viewOnly([]apiType{namespaceType, configMapType, secretType}, owned("v1", "Namespace", "shop", "n1", nil))
	dyn.PrependReactor("list", "configmaps", func(a clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "", errors.New("no"))
	})
	snap, err = pipeline.New(&collect.ClusterCollector{Discovery: disc, Dynamic: dyn}).Run(context.Background(), raceMeta())
	if err != nil {
		t.Fatal(err)
	}
	if c := codes(snap); finding.Of("LIST_FAILED").Class != finding.Incomplete || !strings.Contains(c["LIST_FAILED"], "configmaps") {
		t.Errorf("codes %v, want LIST_FAILED on ConfigMaps", c)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

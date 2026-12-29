// tests the shared Kubernetes helpers

package kube

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// check that ManifestAnnotation reads one annotation from a snapshot manifest's JSON, and gives back empty when theres none to read
func TestManifestAnnotation(t *testing.T) {
	const irsa = "eks.amazonaws.com/role-arn"
	// each case is a manifest, the key asked for and the value it should give
	for _, c := range []struct {
		name, manifest, key, want string
	}{
		{"set", `{"kind":"ServiceAccount","metadata":{"name":"shop","annotations":{"eks.amazonaws.com/role-arn":"arn:aws:iam::111122223333:role/shop"}}}`, irsa, "arn:aws:iam::111122223333:role/shop"},
		{"another key", `{"metadata":{"annotations":{"azure.workload.identity/client-id":"c1"}}}`, irsa, ""},
		{"no annotations", `{"metadata":{"name":"shop"}}`, irsa, ""},
		{"no metadata", `{"kind":"ServiceAccount"}`, irsa, ""},
		{"empty value", `{"metadata":{"annotations":{"eks.amazonaws.com/role-arn":""}}}`, irsa, ""},
		{"not JSON", `kind: ServiceAccount`, irsa, ""},
		{"empty manifest", ``, irsa, ""},
	} {
		if got := ManifestAnnotation(c.manifest, c.key); got != c.want {
			t.Errorf("%s: ManifestAnnotation(%q) = %q, want %q", c.name, c.key, got, c.want)
		}
	}
}

// check that KustomizeRemote matches what kustomize would fetch, a key=url files entry, a url scheme further in and an http scheme with no slashes, and not a url inside an inline document
func TestKustomizeRemote(t *testing.T) {
	// each value and whether kustomize would fetch it
	for ref, want := range map[string]bool{
		"deployment.yaml":                    false,
		"config=settings.env":                false,
		"https://github.com/acme/shop//base": true,
		"k=https://example.com/acme/a.env":   true,
		"k= HTTP://example.com/acme/a.env":   true,
		"http:example.com/acme/patch.yaml":   true,
		"../x/https://example.com/acme":      true,
		"git::https://gitlab.com/acme/shop":  true,
		// a dotted İ (U+0130) and a Kelvin K (U+212A) lowercase to ASCII i and k, which kustomize's strings.ToLower github.com check sees
		"g\u0130thub.com/acme/shop":        true,
		"G\u0130THUB.COM:acme/shop":        true,
		"g\u0130thub.com/acme/shop//c":     true,
		"git::g\u0130thub.com/acme/shop":   true,
		"k=g\u0130thub.com/acme/shop":      true,
		"\u212Aacme@example.com:acme/shop": true,
		"\u0130stanbul/deployment.yaml":    false,
		"apiVersion: builtin\nkind: ConfigMapGenerator\nliterals:\n- url=https://example.com/acme\n": false,
	} {
		// invoking KustomizeRemote, its defined in kube.go
		if got := KustomizeRemote(ref); got != want {
			t.Errorf("KustomizeRemote(%q) = %v, want %v", ref, got, want)
		}
	}
}

// check that KustomizeRemoteFile matches a files entry kustomize would fetch after its first =, on one line or several, and not a local key=path
func TestKustomizeRemoteFile(t *testing.T) {
	for ref, want := range map[string]bool{
		"settings.env":                     false,
		"config=settings.env":              false,
		"k\nx=settings.env":                false,
		"k=https://example.com/acme/a.env": true,
		"k\n=https://example.com/acme/a":   true,
		"k\n=http:example.com/acme/a":      true,
		"k\n=git@example.com:acme/shop":    true,
		"k\n=g\u0130thub.com/acme/shop":    true,
		"k\n=G\u0130THUB.COM:acme/shop":    true,
		"k\n=\u212Aacme@example.com:a/b":   true,
	} {
		// invoking KustomizeRemoteFile, its defined in kube.go
		if got := KustomizeRemoteFile(ref); got != want {
			t.Errorf("KustomizeRemoteFile(%q) = %v, want %v", ref, got, want)
		}
	}
	// a files entry on several lines is found under a files field, any case, and a literal on several lines isnt
	if ref, ok := KustomizeRemoteValue(map[string]any{"configMapGenerator": []any{map[string]any{"name": "db", "Files": []any{"k\n=https://example.com/acme/a"}}}}); !ok || ref != "k\n=https://example.com/acme/a" {
		t.Errorf("KustomizeRemoteValue missed a files entry on several lines, got %q", ref)
	}
	if ref, ok := KustomizeRemoteValue(map[string]any{"configMapGenerator": []any{map[string]any{"name": "db", "literals": []any{"k\n=https://example.com/acme/a"}}}}); ok {
		t.Errorf("KustomizeRemoteValue took a literal for a fetch, %q", ref)
	}
}

// check that KustomizeRemoteToken gives back only the url, never what follows it in the value
func TestKustomizeRemoteToken(t *testing.T) {
	for ref, want := range map[string]string{
		"https://github.com/acme/shop//base":                        "https://github.com/acme/shop//base",
		"k=https://example.com/acme/a.env":                          "https://example.com/acme/a.env",
		"k\n=https://example.com/acme/a":                            "https://example.com/acme/a",
		"{files: [k=https://vault.example/x], literals: [db=pw]}":   "https://vault.example/x",
		`{"files":["k=https://vault.example/x"],"literals":["pw"]}`: "https://vault.example/x",
		"{envs: [https://vault.example/x pw]}":                      "https://vault.example/x",
		"git@github.com:acme/shop, pw":                              "git@github.com:acme/shop",
		"g\u0130thub.com/acme/shop, pw":                             "g\u0130thub.com/acme/shop",
		"k=G\u0130THUB.COM:acme/shop":                               "G\u0130THUB.COM:acme/shop",
		"deployment.yaml":                                           "",
	} {
		// invoking KustomizeRemoteToken, its defined in kube.go
		if got := KustomizeRemoteToken(ref); got != want {
			t.Errorf("KustomizeRemoteToken(%q) = %q, want %q", ref, got, want)
		}
	}
}

// check a url in a generator's annotations isnt a remote, and of two remotes the same one is named every run
func TestKustomizeRemoteValue(t *testing.T) {
	notRemote := map[string]any{
		"resources":        []any{"deployment.yaml"},
		"generatorOptions": map[string]any{"annotations": map[string]any{"link.argocd.argoproj.io/external-link": "https://example.com/runbook"}},
	}
	// invoking KustomizeRemoteValue, its defined in kube.go
	if ref, ok := KustomizeRemoteValue(notRemote); ok {
		t.Errorf("generatorOptions annotation counted as remote: %q", ref)
	}
	two := map[string]any{
		"resources":  []any{"https://github.com/acme/shop//base"},
		"components": []any{"https://github.com/acme/shop//extra"},
	}
	for range 20 {
		if ref, _ := KustomizeRemoteValue(two); ref != "https://github.com/acme/shop//extra" {
			t.Fatalf("got %q, want the components entry, first in key order", ref)
		}
	}
}

// check that OwnsNothing tells an entry left owning only bare metadata maps from one that owns a value, or whose fields arent known
// and that a bare finalizers or owner references list owns nothing only on an object holding none or where another entry names an item, an API server with a deduced schema records owning a whole list that way
func TestOwnsNothing(t *testing.T) {
	// held is an object holding a finalizer and an owner reference
	held := &unstructured.Unstructured{}
	held.SetFinalizers([]string{"acme.io/cleanup"})
	held.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "acme.io/v1", Kind: "Shop", Name: "shop", UID: "1"}})
	// named holds the same, with a typed entry naming the finalizer and the owner reference, a bare entry beside it is a leftover "."
	named := held.DeepCopy()
	named.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "kube-controller-manager",
		FieldsV1: metav1.NewFieldsV1(`{"f:metadata":{"f:finalizers":{".":{},"v:\"acme.io/cleanup\"":{}},"f:ownerReferences":{"k:{\"uid\":\"1\"}":{}}}}`)}})
	// each case is an entry's fieldsV1, nil for none, whether its object holds finalizers and owner references, whether a typed entry names them, and whether it owns nothing
	for _, c := range []struct {
		name   string
		fields *string
		held   bool
		named  bool
		want   bool
	}{
		{"no fields recorded", nil, false, false, false},
		{"empty fields", ptr(`{}`), false, false, true},
		{"bare labels map", ptr(`{"f:metadata":{"f:labels":{}}}`), false, false, true},
		{"bare labels map it created", ptr(`{"f:metadata":{"f:labels":{".":{}}}}`), false, false, true},
		{"bare labels map on an object holding lists", ptr(`{"f:metadata":{"f:labels":{}}}`), true, false, true},
		{"bare annotations, finalizers and owner references", ptr(`{"f:metadata":{"f:annotations":{},"f:finalizers":{},"f:ownerReferences":{}}}`), false, false, true},
		{"bare finalizers on an object holding one", ptr(`{"f:metadata":{"f:finalizers":{}}}`), true, false, false},
		{"bare owner references on an object holding one", ptr(`{"f:metadata":{"f:ownerReferences":{}}}`), true, false, false},
		{"bare finalizers beside a typed entry naming one", ptr(`{"f:metadata":{"f:finalizers":{}}}`), true, true, true},
		{"bare owner references beside a typed entry naming one", ptr(`{"f:metadata":{"f:ownerReferences":{}}}`), true, true, true},
		{"a label key", ptr(`{"f:metadata":{"f:labels":{".":{},"f:team":{}}}}`), false, false, false},
		{"an annotation key the redactor may have removed", ptr(`{"f:metadata":{"f:annotations":{"f:kubectl.kubernetes.io/last-applied-configuration":{}}}}`), false, false, false},
		{"a finalizer", ptr(`{"f:metadata":{"f:finalizers":{"v:\"acme.io/cleanup\"":{}}}}`), true, false, false},
		{"an owner reference", ptr(`{"f:metadata":{"f:ownerReferences":{"k:{\"uid\":\"1\"}":{}}}}`), true, false, false},
		{"another metadata field", ptr(`{"f:metadata":{"f:generateName":{}}}`), false, false, false},
		{"a data map", ptr(`{"f:data":{}}`), false, false, false},
		{"bare labels and data", ptr(`{"f:metadata":{"f:labels":{}},"f:data":{"f:k":{}}}`), false, false, false},
		{"unreadable fields", ptr(`[1]`), false, false, false},
	} {
		e := metav1.ManagedFieldsEntry{Manager: "kubectl-label"}
		// checking if the case records fields, if so theyre set
		if c.fields != nil {
			e.FieldsV1 = metav1.NewFieldsV1(*c.fields)
		}
		o := &unstructured.Unstructured{}
		// checking if the object holds lists, if so its the one above
		if c.held {
			o = held
		}
		// checking if a typed entry names the items, if so its that one
		if c.named {
			o = named
		}
		// invoking OwnsNothing, its defined in kube.go
		if got := OwnsNothing(e, o); got != c.want {
			t.Errorf("%s: OwnsNothing = %v, want %v", c.name, got, c.want)
		}
	}
}

// ptr gives back a pointer to v
func ptr[T any](v T) *T { return &v }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

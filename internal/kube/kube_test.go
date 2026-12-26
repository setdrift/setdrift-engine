// tests the shared Kubernetes helpers

package kube

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
func TestOwnsNothing(t *testing.T) {
	// each case is an entry's fieldsV1, nil for none, and whether it owns nothing
	for _, c := range []struct {
		name   string
		fields *string
		want   bool
	}{
		{"no fields recorded", nil, false},
		{"empty fields", ptr(`{}`), true},
		{"bare labels map", ptr(`{"f:metadata":{"f:labels":{}}}`), true},
		{"bare labels map it created", ptr(`{"f:metadata":{"f:labels":{".":{}}}}`), true},
		{"bare annotations, finalizers and owner references", ptr(`{"f:metadata":{"f:annotations":{},"f:finalizers":{},"f:ownerReferences":{}}}`), true},
		{"a label key", ptr(`{"f:metadata":{"f:labels":{".":{},"f:team":{}}}}`), false},
		{"an annotation key the redactor may have removed", ptr(`{"f:metadata":{"f:annotations":{"f:kubectl.kubernetes.io/last-applied-configuration":{}}}}`), false},
		{"a finalizer", ptr(`{"f:metadata":{"f:finalizers":{"v:\"acme.io/cleanup\"":{}}}}`), false},
		{"another metadata field", ptr(`{"f:metadata":{"f:generateName":{}}}`), false},
		{"a data map", ptr(`{"f:data":{}}`), false},
		{"bare labels and data", ptr(`{"f:metadata":{"f:labels":{}},"f:data":{"f:k":{}}}`), false},
		{"unreadable fields", ptr(`[1]`), false},
	} {
		e := metav1.ManagedFieldsEntry{Manager: "kubectl-label"}
		// checking if the case records fields, if so theyre set
		if c.fields != nil {
			e.FieldsV1 = metav1.NewFieldsV1(*c.fields)
		}
		// invoking OwnsNothing, its defined in kube.go
		if got := OwnsNothing(e); got != c.want {
			t.Errorf("%s: OwnsNothing = %v, want %v", c.name, got, c.want)
		}
	}
}

// ptr gives back a pointer to v
func ptr[T any](v T) *T { return &v }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

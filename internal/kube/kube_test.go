// tests the shared Kubernetes helpers

package kube

import "testing"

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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

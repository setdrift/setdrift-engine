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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

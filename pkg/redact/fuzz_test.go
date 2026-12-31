// fuzzes the redaction of values and the decoding of Helm release records, which come from data anyone with namespace write access can create

package redact

import (
	"encoding/base64"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// check that a value the patterns match never survives Values, wherever it is
func FuzzValues(f *testing.F) {
	// seeding the corpus with values the patterns match and one they dont
	for _, s := range []string{"AKIA" + "SHOPDEMO7KEY2345", "ghp_0123456789abcdefghijklmnopqrstuvwxyz", "plain", "-----BEGIN RSA PRIVATE KEY-----\nx", "postgres://u:p@h/db"} {
		f.Add(s, "key")
	}
	f.Fuzz(func(t *testing.T, s, key string) {
		// placing the value at the top, in a nested map and in a list
		in := map[string]any{key: s, "nested": map[string]any{"list": []any{s, map[string]any{key: s}}}}
		out, _ := Values(in)
		// invoking matchValue and holds and checking if a matching value is still in the output, theyre defined in embedded.go and below
		if what := matchValue(s); what != "" && holds(out, s) {
			t.Fatalf("%q matches %s and survived Values: %v", s, what, out)
		}
	})
}

// holds takes a value and a string and tells if the string is anywhere in it, nested maps and lists included, so FuzzValues can find a survivor
func holds(v any, s string) bool {
	// checking what kind of value it is, a string is compared, maps and lists are searched
	switch v := v.(type) {
	case string:
		return v == s
	case map[string]any:
		// searching each entry
		for _, e := range v {
			// checking if the entry holds the string
			if holds(e, s) {
				return true
			}
		}
	case []any:
		// searching each item
		for _, e := range v {
			// checking if the item holds the string
			if holds(e, s) {
				return true
			}
		}
	}
	return false
}

// check that helmRelease, decoding base64, gzip and JSON from a Secret anyone with write access to a namespace can create, may give up but never panics
func FuzzHelmRelease(f *testing.F) {
	// seeding the corpus with empty, bare gzip and minimal release records
	for _, s := range []string{"", "{}", "\x1f\x8b\x08\x00", "{\"name\":\"x\",\"chart\":{\"metadata\":{\"name\":\"c\"}}}"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(_ *testing.T, raw []byte) {
		// encoding twice, as the Secret and Helm each do
		enc := base64.StdEncoding.EncodeToString([]byte(base64.StdEncoding.EncodeToString(raw)))
		helmRelease(resource.New(&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Secret", "type": "helm.sh/release.v1",
			"metadata": map[string]any{"name": "sh.helm.release.v1.x.v1", "namespace": "ns"},
			"data":     map[string]any{"release": enc},
		}}))
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

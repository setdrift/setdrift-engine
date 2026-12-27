// tests that every scalar of an object is searched, kind, apiVersion, metadata and status included, and that an object with a kind thats not a string is searched as a document

package redact_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// scalarCases are objects with a credential in a field the redactor used to skip, each with the path it must report
var scalarCases = []struct {
	name, manifest, path string
}{
	{"kind not a string", `{"apiVersion":"v1","kind":{"password":"Hunter2Hunter2"},"metadata":{"name":"shop"}}`, "kind.password"},
	{"apiVersion", `{"apiVersion":"AKIAIOSFODNN7EXAMPLE","kind":"ConfigMap","metadata":{"name":"shop","namespace":"acme"}}`, "apiVersion"},
	{"label", `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop","namespace":"acme","labels":{"k":"AKIAIOSFODNN7EXAMPLE"}}}`, "metadata.labels.k"},
	{"annotation beside one thats not a string", `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop","namespace":"acme","annotations":{"a":"AKIAIOSFODNN7EXAMPLE","b":{"c":1}}}}`, "metadata.annotations.a"},
	{"status", `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"shop","namespace":"acme"},"status":{"k":"AKIAIOSFODNN7EXAMPLE"}}`, "status.k"},
	{"list item with no apiVersion", `{"password":"Hunter2Hunter2"}`, "password"},
	{"list item with a kind only", `{"kind":"ConfigMap","password":"Hunter2Hunter2"}`, "password"},
	{"top-level field a kind doesnt have", `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop","namespace":"acme"},"password":"Hunter2Hunter2"}`, "password"},
}

// check that Scan finds each value, by its path
func TestScanEveryScalar(t *testing.T) {
	for _, c := range scalarCases {
		t.Run(c.name, func(t *testing.T) {
			var m map[string]any
			if err := json.Unmarshal([]byte(c.manifest), &m); err != nil {
				t.Fatal(err)
			}
			var got []string
			// collecting the path of each hit
			for _, h := range redact.Scan(m) {
				got = append(got, h.Path)
			}
			if !slices.Contains(got, c.path) {
				t.Errorf("hits = %v, want %s", got, c.path)
			}
		})
	}
}

// check that the redactor an export runs replaces each value and records it, so the object is kept out of the applied set
func TestRedactEveryScalar(t *testing.T) {
	for _, c := range scalarCases {
		t.Run(c.name, func(t *testing.T) {
			// invoking process to run the redactor, its defined in embedded_test.go
			o := process(t, c.manifest)
			b, err := json.Marshal(o.Object)
			if err != nil {
				t.Fatal(err)
			}
			// checking if the value is gone and its path recorded
			if strings.Contains(string(b), "Hunter2") || strings.Contains(string(b), "AKIAIOSFODNN7EXAMPLE") {
				t.Errorf("value kept: %s", b)
			}
			if !slices.Contains(paths(o), c.path) {
				t.Errorf("redactions = %v, want %s", paths(o), c.path)
			}
		})
	}
}

// check that names, labels and status values that only look odd stay, a name never makes a value a secret in metadata or status
func TestEveryScalarKeepsPlainValues(t *testing.T) {
	o := process(t, `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"shop","namespace":"acme","labels":{"password":"Hunter2Hunter2","pod-template-hash":"5d8f9c7b6d"},"uid":"0b6f3a52-6c1e-4e5f-9a3b-2f6c1d7e8a90"},"status":{"token":"Hunter2Hunter2","observedGeneration":3}}`)
	// checking if nothing was redacted
	if len(o.Redactions) != 0 {
		t.Errorf("redactions = %v, want none", paths(o))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

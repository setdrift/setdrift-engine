// tests that Write refuses an added object whose name would write a file outside the overlay

package translate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// check that an added object whose name isnt a bare file name, as an export read from disk can hold, is refused instead of written outside the overlay
func TestWriteRefusesPathNames(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "kustomization.yaml"), []byte("resources: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// an equivalent named to climb out of the overlay
	bad := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "storage.cnrm.cloud.google.com/v1beta1", "kind": "StorageBucket",
		"metadata": map[string]any{"name": "../../escaped", "namespace": "shop"}}}
	r := &Result{Dir: "translations/te2g", Code: "te2g", Added: []*unstructured.Unstructured{bad}}
	// invoking Write, its defined in write.go
	err := Write(root, r, nil, "test", RestoreInfo{Cluster: "prod"})
	// checking if the name was refused
	if err == nil || !strings.Contains(err.Error(), "isn't a valid Kubernetes name") {
		t.Fatalf("got %v, want the name refused", err)
	}
	// checking if a file was written outside the overlay
	if _, err := os.Stat(filepath.Join(root, "escaped.yaml")); err == nil {
		t.Fatal("a file was written outside the overlay")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

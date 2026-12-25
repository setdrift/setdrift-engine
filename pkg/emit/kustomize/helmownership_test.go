// tests that the objects of a Helm release are written with the metadata Helm needs to adopt them

package kustomize

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that a Helm release's objects get the managed-by label and release annotations, other labels and numbers stay as they were, and a low-confidence guess or another tool gets none
func TestHelmOwnership(t *testing.T) {
	web := resource("ConfigMap", "shop", "web", false)
	web.ManifestJson = `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"web","namespace":"shop","labels":{"app":"web"},"annotations":{"team":"payments"}},"data":{"page":"<b>a & b</b>"},"spec":{"big":9007199254740993}}`
	web.Provenance = &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_HELM, Manager: "apps/web-release"}
	guessed := resource("ConfigMap", "shop", "guessed", false)
	guessed.Provenance = &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_HELM, Evidence: map[string]string{"confidence": "low"}}
	argo := resource("ConfigMap", "shop", "argo", false)
	argo.Provenance = &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_ARGO_CD, Manager: "argocd/shop"}
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "c"}, Resources: []*snapshotv1alpha1.Resource{web, guessed, argo}}
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	// read gives back the metadata and the whole manifest of the ConfigMap written for name
	read := func(name string) (map[string]any, map[string]any) {
		b, err := os.ReadFile(filepath.Join(dir, "clusters", "c", "namespaces", "shop", "configmap", name+".yaml"))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := yaml.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		meta, _ := m["metadata"].(map[string]any)
		return meta, m
	}
	meta, m := read("web")
	labels, _ := meta["labels"].(map[string]any)
	ann, _ := meta["annotations"].(map[string]any)
	// checking if the ownership metadata names the release, and the object's own labels and annotations stay
	if labels[helmManagedBy] != "Helm" || labels["app"] != "web" {
		t.Errorf("labels = %v", labels)
	}
	if ann[helmReleaseName] != "web-release" || ann[helmReleaseNamespace] != "apps" || ann["team"] != "payments" {
		t.Errorf("annotations = %v", ann)
	}
	// checking if the data and a number past float64's precision came through unchanged
	if data, _ := m["data"].(map[string]any); data["page"] != "<b>a & b</b>" {
		t.Errorf("data = %v", m["data"])
	}
	b, _ := os.ReadFile(filepath.Join(dir, "clusters", "c", "namespaces", "shop", "configmap", "web.yaml"))
	if !slices.Contains(strings.Split(string(b), "\n"), "  big: 9007199254740993") {
		t.Errorf("number changed:\n%s", b)
	}
	// checking if the low-confidence guess and the Argo CD object got no Helm metadata
	for _, name := range []string{"guessed", "argo"} {
		meta, _ := read(name)
		if meta["labels"] != nil || meta["annotations"] != nil {
			t.Errorf("%s got metadata %v", name, meta)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

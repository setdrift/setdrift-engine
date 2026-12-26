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

// check that what a Flux HelmRelease installs gets the Helm release its annotations named, or else the one worked out from the HelmRelease, and what a Kustomization applies gets none
func TestFluxHelmOwnership(t *testing.T) {
	// hr gives back a HelmRelease in flux-system with the given spec
	hr := func(name, spec string) *snapshotv1alpha1.Resource {
		return &snapshotv1alpha1.Resource{ApiVersion: "helm.toolkit.fluxcd.io/v2", Kind: "HelmRelease", Namespace: "flux-system", Name: name,
			ManifestJson: `{"apiVersion":"helm.toolkit.fluxcd.io/v2","kind":"HelmRelease","metadata":{"name":"` + name + `","namespace":"flux-system"},"spec":` + spec + `}`}
	}
	// flux gives back a ConfigMap in shop that the HelmRelease flux-system/release installed, with evidence on top of the HelmRelease label
	flux := func(name, release string, evidence map[string]string) *snapshotv1alpha1.Resource {
		r := resource("ConfigMap", "shop", name, false)
		ev := map[string]string{fluxHelmName: release}
		for k, v := range evidence {
			ev[k] = v
		}
		r.Provenance = &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_FLUX, Manager: "flux-system/" + release, Evidence: ev}
		return r
	}
	long := "observability-kube-prometheus-stack-with-a-long-release-name"
	kustomization := resource("ConfigMap", "shop", "kustomized", false)
	kustomization.Provenance = &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_FLUX, Manager: "flux-system/apps",
		Evidence: map[string]string{"kustomize.toolkit.fluxcd.io/name": "apps"}}
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "c"}, Resources: []*snapshotv1alpha1.Resource{
		hr("web", `{"targetNamespace":"shop"}`),
		hr("api", `{"releaseName":"shop-api","targetNamespace":"shop","storageNamespace":"flux-system"}`),
		hr("cache", `{}`),
		hr(long, `{}`),
		// the annotations win over the HelmRelease, they are what Helm checks
		flux("annotated", "web", map[string]string{helmReleaseName: "from-annotation", helmReleaseNamespace: "elsewhere"}),
		flux("web", "web", nil),
		flux("api", "api", nil),
		flux("cache", "cache", nil),
		flux("long", long, nil),
		// its HelmRelease isnt in the snapshot, so its release isnt known
		flux("orphan", "gone", nil),
		kustomization,
	}}
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	// want is the release namespace and name each ConfigMap should name, "" for none
	want := map[string][2]string{
		"annotated":  {"elsewhere", "from-annotation"},
		"web":        {"shop", "shop-web"},
		"api":        {"shop", "shop-api"},
		"cache":      {"flux-system", "cache"},
		"long":       {"flux-system", "observability-kube-prometheus-stack-with-df84aef569a4"},
		"orphan":     {},
		"kustomized": {},
	}
	// going through the ConfigMaps
	for name, w := range want {
		b, err := os.ReadFile(filepath.Join(dir, "clusters", "c", "namespaces", "shop", "configmap", name+".yaml"))
		if err != nil {
			t.Fatal(err)
		}
		var m struct {
			Metadata struct {
				Labels      map[string]string `json:"labels"`
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
		}
		if err := yaml.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		got := [2]string{m.Metadata.Annotations[helmReleaseNamespace], m.Metadata.Annotations[helmReleaseName]}
		// checking if the release annotations are the expected ones, and the managed-by label comes with them
		if got != w {
			t.Errorf("%s release = %v, want %v", name, got, w)
		}
		if (m.Metadata.Labels[helmManagedBy] == "Helm") != (w[1] != "") {
			t.Errorf("%s labels = %v", name, m.Metadata.Labels)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests that an export read back gives the same Helm objects as the capture it came from

package pipeline_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/collect/kbuild"
	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/pipeline"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that the Helm ownership metadata the export writes back is removed again when the export is read, so diff and drift checks dont show it, and the objects still belong to their release, a Flux HelmRelease's too
func TestHelmOwnershipRoundTrip(t *testing.T) {
	// capture takes a directory of manifests and gives back its snapshot
	capture := func(dir string) *snapshotv1alpha1.Snapshot {
		snap, err := pipeline.New(collect.FileSource{Dir: dir, Build: kbuild.Build}).Run(context.Background(), snapshot.Meta{
			ID:         "golden",
			CapturedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
			Cluster:    &snapshotv1alpha1.Cluster{Name: "golden", KubernetesVersion: "v1.35.0"},
		})
		if err != nil {
			t.Fatal(err)
		}
		return snap
	}
	src := capture(filepath.Join(corpusDir, "provenance", "input"))
	out := t.TempDir()
	if err := (kustomize.Emitter{}).Emit(src, out); err != nil {
		t.Fatal(err)
	}
	back := capture(filepath.Join(out, "clusters", "golden", "namespaces"))
	// indexing the read-back resources by kind, namespace and name
	byRef := map[string]*snapshotv1alpha1.Resource{}
	for _, r := range back.Resources {
		byRef[r.Kind+"/"+r.Namespace+"/"+r.Name] = r
	}
	helm, flux := 0, 0
	// going through the source's Helm objects, installed by hand or by a Flux HelmRelease
	for _, r := range src.Resources {
		p := r.GetProvenance()
		release := p.GetManager()
		// checking if a Flux HelmRelease installed it, if so its read back as its Helm release's, since the export drops Flux's labels and keeps Helm's
		if ev := p.GetEvidence(); p.GetSource() == snapshotv1alpha1.Source_SOURCE_FLUX && ev["helm.toolkit.fluxcd.io/name"] != "" {
			flux++
			release = ev["meta.helm.sh/release-namespace"] + "/" + ev["meta.helm.sh/release-name"]
		} else if p.GetSource() != snapshotv1alpha1.Source_SOURCE_HELM || p.GetEvidence()["confidence"] == "low" {
			// a Helm release didnt install it, so its skipped
			continue
		} else {
			helm++
		}
		ref := r.Kind + "/" + r.Namespace + "/" + r.Name
		got := byRef[ref]
		// checking if it was read back with the same manifest and the same release
		if got == nil {
			t.Errorf("%s not read back", ref)
			continue
		}
		if got.ManifestJson != r.ManifestJson {
			t.Errorf("%s manifest differs\nsource %s\nexport %s", ref, r.ManifestJson, got.ManifestJson)
		}
		if got.GetProvenance().GetSource() != snapshotv1alpha1.Source_SOURCE_HELM || got.GetProvenance().GetManager() != release {
			t.Errorf("%s release = %v %q, want %q", ref, got.GetProvenance().GetSource(), got.GetProvenance().GetManager(), release)
		}
	}
	// checking if the corpus has Helm objects of both kinds at all
	if helm == 0 || flux == 0 {
		t.Fatalf("%d Helm and %d Flux HelmRelease objects in the provenance corpus, want some of each", helm, flux)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

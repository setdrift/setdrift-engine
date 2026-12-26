// tests that ownership replayed from a stored snapshot gives the same owners as the run that took it

package pipeline_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/collect/kbuild"
	"setdrift.io/setdrift-engine/pkg/pipeline"
	"setdrift.io/setdrift-engine/pkg/provenance"
	"setdrift.io/setdrift-engine/pkg/resource"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that a snapshot of the provenance corpus, stored and read back, gives every object the same source and manager when its classified again, Helm, Flux and Argo CD ones included
// normalize removes the tool markers from each manifest, so the replay reads them from the evidence the snapshot kept, see provenance.RestoreMarkers
func TestOwnershipReplay(t *testing.T) {
	live, err := pipeline.New(collect.FileSource{Dir: filepath.Join(corpusDir, "provenance", "input"), Build: kbuild.Build}).Run(context.Background(), snapshot.Meta{
		ID:         "golden",
		CapturedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Cluster:    &snapshotv1alpha1.Cluster{Name: "golden", KubernetesVersion: "v1.35.0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// storing the snapshot and reading it back, as a kept snapshot is
	b, err := snapshot.Marshal(live)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := snapshot.Unmarshal(b)
	if err != nil {
		t.Fatal(err)
	}
	// replay classifies the stored objects again, with their markers put back when restore is true
	replay := func(restore bool) map[string]*snapshotv1alpha1.Provenance {
		c := provenance.LabelClassifier{}
		objs := make([]*resource.Object, 0, len(stored.Resources))
		// going through the stored resources to rebuild each object from its manifest
		for _, r := range stored.Resources {
			u := &unstructured.Unstructured{}
			if err := json.Unmarshal([]byte(r.GetManifestJson()), &u.Object); err != nil {
				t.Fatal(err)
			}
			o := resource.New(u)
			// checking if the markers are put back
			if restore {
				c.RestoreMarkers(o, r.GetProvenance())
			}
			objs = append(objs, o)
		}
		out, _, err := c.Process(context.Background(), objs)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]*snapshotv1alpha1.Provenance{}
		// indexing the replayed owners by the object's API version, kind, namespace and name
		for _, o := range out {
			got[o.GetAPIVersion()+" "+o.GetKind()+" "+o.GetNamespace()+"/"+o.GetName()] = o.Provenance
		}
		return got
	}
	got, without := replay(true), replay(false)
	tools, lost := 0, 0
	// going through the live run's resources to compare each owner
	for _, r := range live.Resources {
		ref := r.ApiVersion + " " + r.Kind + " " + r.Namespace + "/" + r.Name
		want, p := r.GetProvenance(), got[ref]
		if p == nil {
			t.Errorf("%s not replayed", ref)
			continue
		}
		if p.GetSource() != want.GetSource() || p.GetManager() != want.GetManager() {
			t.Errorf("%s replayed as %v %q, live %v %q", ref, p.GetSource(), p.GetManager(), want.GetSource(), want.GetManager())
		}
		// checking if a tool owns it, if so its counted, and whether the replay without markers loses it
		switch want.GetSource() {
		case snapshotv1alpha1.Source_SOURCE_HELM, snapshotv1alpha1.Source_SOURCE_FLUX, snapshotv1alpha1.Source_SOURCE_ARGO_CD:
			tools++
			if v := without[ref]; v.GetSource() != want.GetSource() || v.GetManager() != want.GetManager() {
				lost++
			}
		}
	}
	// checking if the corpus has tool-owned objects at all and the markers are what keeps them
	if tools == 0 || lost != tools {
		t.Fatalf("%d Helm, Flux and Argo CD objects, %d lost without the kept markers, want some and all", tools, lost)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

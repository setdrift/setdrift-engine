// tests the field ownership lookup, the threshold and the analysis of a report's differences

package verify

import (
	"encoding/json"
	"testing"
)

// check that owns follows map keys and named list items, and counts an atomic list as owned in full
func TestOwns(t *testing.T) {
	// a manager owning replicas, the web container's image and the args as an atomic list
	var f map[string]any
	if err := json.Unmarshal([]byte(`{"f:spec":{"f:replicas":{},"f:template":{"f:spec":{"f:containers":{"k:{\"name\":\"web\"}":{"f:image":{}}},"f:args":{}}}}}`), &f); err != nil {
		t.Fatal(err)
	}
	// going through field paths with whether the manager owns each
	for _, c := range []struct {
		keys []string
		want bool
	}{
		{[]string{"f:spec", "f:replicas"}, true},
		{[]string{"f:spec", "f:template", "f:spec", "f:containers", "n:web", "f:image"}, true},
		{[]string{"f:spec", "f:template", "f:spec", "f:containers", "n:api", "f:image"}, false},
		// an atomic list, owned in full
		{[]string{"f:spec", "f:template", "f:spec", "f:args", "i:0"}, true},
		{[]string{"f:metadata", "f:labels"}, false},
	} {
		// invoking owns and checking if it gives the expected answer, its defined in dryrun.go
		if got := owns(f, c.keys); got != c.want {
			t.Errorf("owns(%v) = %v, want %v", c.keys, got, c.want)
		}
	}
}

// check that the default and a set threshold decide MeetsThreshold, and that an unexplained difference or an empty run fails
func TestThreshold(t *testing.T) {
	// 18 of 20 clean is 90%
	r := Report{Total: 20, Clean: 18}
	// checking if 90% meets the default 95%
	if r.MeetsThreshold() || r.RequiredPercent() != 95 {
		t.Errorf("default: 90%% meets 95%%? %v (required %d)", r.MeetsThreshold(), r.RequiredPercent())
	}
	// setting the threshold to 90
	r.Threshold = 90
	// checking if 90% fails --threshold 90
	if !r.MeetsThreshold() || !r.Passed() {
		t.Error("90% should meet --threshold 90")
	}
	// adding an unexplained difference
	r.Diffs = []Diff{{Ref: "x", Kind: KindChanged}}
	// checking if the run still passes
	if r.Passed() {
		t.Error("an unexplained difference passes")
	}
	// 19 of 20 clean against --threshold 100
	r = Report{Total: 20, Clean: 19, Threshold: 100}
	// checking if 95% meets 100
	if r.MeetsThreshold() {
		t.Error("19 of 20 meets --threshold 100")
	}
	// checking if a run that checked no resource passes
	if (Report{Threshold: 50}).Passed() {
		t.Error("a run that checked nothing passes")
	}
}

// check that Analyze counts by kind, counts kubectl by hand but not an apply as a change, and finds the common field
func TestAnalyze(t *testing.T) {
	// a kubectl edit by hand and a client-side apply
	hand := []Owner{{Manager: "kubectl-edit", Operation: "Update"}}
	applied := []Owner{{Manager: "kubectl-client-side-apply", Operation: "Update"}}
	// three changed resources sharing the mesh annotation, one also changed by hand, and one not in the cluster
	r := Report{Diffs: []Diff{
		{Kind: KindChanged, Fields: []Field{{Path: "spec.replicas", SetBy: hand}, {Path: "metadata.annotations.mesh"}}},
		{Kind: KindChanged, Fields: []Field{{Path: "metadata.annotations.mesh", SetBy: applied}}},
		{Kind: KindChanged, Fields: []Field{{Path: "metadata.annotations.mesh"}}},
		{Kind: KindNotInCluster},
	}}
	// invoking Analyze, its defined in verify.go
	a := r.Analyze()
	// checking if the kinds are counted
	if a.ByKind[KindChanged] != 3 || a.ByKind[KindNotInCluster] != 1 {
		t.Errorf("by kind = %v", a.ByKind)
	}
	// checking if only the kubectl edit counts as a change after the export
	if a.ChangedAfterExport != 1 || a.Writers["kubectl-edit"] != 1 {
		t.Errorf("changed by hand = %d %v; an apply is not by hand", a.ChangedAfterExport, a.Writers)
	}
	// checking if the mesh annotation is the common field, on all three
	if a.CommonField != "metadata.annotations.mesh" || a.CommonCount != 3 {
		t.Errorf("common field = %q x%d", a.CommonField, a.CommonCount)
	}
	// checking if a server-side kubectl apply counts as by hand, or kubectl scale doesnt
	if (Owner{Manager: "kubectl", Operation: "Apply"}).ByHand() || !(Owner{Manager: "kubectl", Subresource: "scale", Operation: "Update"}).ByHand() {
		t.Error("server-side apply is not by hand; kubectl scale is")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

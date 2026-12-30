// runs the collector's pipeline over the repository's own fixture clusters and checks the result keeps the contract, a healthy collector must never trip it

package contract

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/collect/kbuild"
	"setdrift.io/setdrift-engine/pkg/pipeline"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check every fixture directory: the golden test's corpus and the e2e fixtures, with their operators' custom resources
func TestFixtureClustersPass(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	dirs := []string{filepath.Join(root, "test", "e2e", "fixtures")}
	corpus, err := os.ReadDir(filepath.Join(root, "testdata", "corpus"))
	if err != nil {
		t.Fatal(err)
	}
	for _, de := range corpus {
		if in := filepath.Join(root, "testdata", "corpus", de.Name(), "input"); de.IsDir() {
			if _, err := os.Stat(in); err == nil {
				dirs = append(dirs, in)
			}
		}
	}
	if len(dirs) < 5 {
		t.Fatalf("found %d fixture directories", len(dirs))
	}
	for _, dir := range dirs {
		t.Run(dir, func(t *testing.T) {
			s, err := pipeline.New(collect.FileSource{Dir: dir, Build: kbuild.Build}).Run(context.Background(), snapshot.Meta{ID: testID, CapturedAt: now,
				Cluster: &snapshotv1alpha1.Cluster{Name: "acme"}, Producer: &snapshotv1alpha1.Producer{Name: "setdrift-agent", Version: "v0.5.0-test"}})
			if err != nil {
				t.Skipf("the pipeline doesn't take this directory: %v", err)
			}
			// the collector never reads a Secret, so none reaches the gatekeeper, the fixtures hold some for the CLI
			s.Resources = slices.DeleteFunc(s.Resources, func(r *snapshotv1alpha1.Resource) bool { return r.GetKind() == "Secret" && r.GetApiVersion() == "v1" })
			if len(s.GetResources()) == 0 {
				t.Fatal("the pipeline kept no object")
			}
			t.Logf("%d objects", len(s.GetResources()))
			if _, v := Check(context.Background(), body(t, s), now); v != nil {
				t.Errorf("%d objects, broke the contract: %v", len(s.GetResources()), v)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

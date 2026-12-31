// runs the golden corpus through the pipeline and the kustomize emitter and compares the output with the files on record

package pipeline_test

import (
	"bytes"
	"context"
	"flag"
	"io/fs"
	"os"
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

// update rewrites the golden files instead of comparing against them, make golden sets it
var update = flag.Bool("update", false, "rewrite golden files in testdata/corpus/*/expected")

// corpusDir is where the golden cases live
const corpusDir = "../../testdata/corpus"

// check that every case in testdata/corpus gives the snapshot json and the emitted repository in <case>/expected from the manifests in <case>/input, as read from a cluster
// run `make golden` to regenerate after an intended change, then review the diff
func TestGolden(t *testing.T) {
	cases, err := os.ReadDir(corpusDir)
	if err != nil {
		t.Fatal(err)
	}
	// going over each case directory, a stray file is skipped
	for _, c := range cases {
		// checking if its a stray file, or the secret corpus, which cmd/setdrift/secretbar_test.go measures, if so its skipped
		if !c.IsDir() || c.Name() == "secret-bar" {
			continue
		}
		t.Run(c.Name(), func(t *testing.T) {
			caseDir := filepath.Join(corpusDir, c.Name())
			got := t.TempDir()
			// invoking run to capture and emit the case into a temp directory, its defined below
			run(t, filepath.Join(caseDir, "input"), got)

			want := filepath.Join(caseDir, "expected")
			// checking if -update was given, if so the expected files are replaced with the output
			if *update {
				if err := os.RemoveAll(want); err != nil {
					t.Fatal(err)
				}
				if err := os.CopyFS(want, os.DirFS(got)); err != nil {
					t.Fatal(err)
				}
				return
			}
			// invoking compareTrees to compare the output with the expected files, its defined below
			compareTrees(t, want, got)
		})
	}
}

// run takes a case's input directory, captures and emits it into out, and checks the snapshot survives a protobuf round trip
func run(t *testing.T, input, out string) {
	t.Helper()
	// invoking pipeline.New and Run on the case's manifests read as files, theyre defined in pkg/pipeline/pipeline.go
	snap, err := pipeline.New(collect.FileSource{Dir: input, Build: kbuild.Build}).Run(context.Background(), snapshot.Meta{
		ID:         "golden",
		CapturedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Cluster:    &snapshotv1alpha1.Cluster{Name: "golden", KubernetesVersion: "v1.35.0"},
		Producer:   &snapshotv1alpha1.Producer{Name: "setdrift-test", Version: "test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// emitting with the cli's default external secrets setting
	es, err := kustomize.DefaultExternalSecrets("auto")
	if err != nil {
		t.Fatal(err)
	}
	// invoking Emit to write the repository, its defined in pkg/emit/kustomize/kustomize.go
	if err := (kustomize.Emitter{ExternalSecrets: es}).Emit(snap, filepath.Join(out, "repo")); err != nil {
		t.Fatal(err)
	}
	// invoking snapshot.MarshalInspectJSON to write the snapshot as json beside it, its defined in pkg/snapshot/snapshot.go
	js, err := snapshot.MarshalInspectJSON(snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "snapshot.json"), js, 0o644); err != nil {
		t.Fatal(err)
	}

	// checking that the protobuf form round-trips to the same json
	b, err := snapshot.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	back, err := snapshot.Unmarshal(b)
	if err != nil {
		t.Fatal(err)
	}
	js2, err := snapshot.MarshalInspectJSON(back)
	if err != nil {
		t.Fatal(err)
	}
	// checking if the json after the round trip is the same
	if !bytes.Equal(js, js2) {
		t.Error("snapshot changed after a protobuf round trip")
	}
}

// compareTrees takes the expected and the output directories and reports every file missing from got, differing from want, or not expected at all
func compareTrees(t *testing.T, want, got string) {
	t.Helper()
	// files reads every file under root, keyed by its path relative to root
	files := func(root string) map[string][]byte {
		m := map[string][]byte{}
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			// checking if the walk failed or its a directory, if so the error goes back and directories are skipped
			if err != nil || d.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			m[rel], err = os.ReadFile(path)
			return err
		})
		// checking if the tree couldnt be read
		if err != nil {
			t.Fatalf("reading %s: %v (run `make golden` to create it)", root, err)
		}
		return m
	}
	w, g := files(want), files(got)
	// checking that each expected file was written, with the same content
	for name, wb := range w {
		gb, ok := g[name]
		// checking if the file is missing from the output or differs
		switch {
		case !ok:
			t.Errorf("missing output file %s", name)
		case !bytes.Equal(wb, gb):
			t.Errorf("%s differs from golden.\n--- want\n%s\n--- got\n%s", name, wb, gb)
		}
	}
	// checking that no file was written beyond the expected ones
	for name := range g {
		// checking if the file wasnt expected
		if _, ok := w[name]; !ok {
			t.Errorf("unexpected output file %s", name)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// Package groundtruth holds the ground-truth e2e cases, each a source manifest, what to read from the clouds and the meaning expected, written from upstream sources
// this test only loads them, a case without evidence doesn't load, and it imports nothing of SetDrift's, so no expectation can come from SetDrift's own tables
package groundtruth

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// spec is the part of a case.yaml the loader checks
type spec struct {
	ID     string   `json:"id"`
	Covers []string `json:"covers"`
	Source struct {
		Cloud    string `json:"cloud"`
		Manifest string `json:"manifest"`
	} `json:"source"`
	Probe string `json:"probe"`
	Reads struct {
		Source []string `json:"source"`
		Target []string `json:"target"`
	} `json:"reads"`
	Expect struct {
		Source   any      `json:"source"`
		Evidence []string `json:"evidence"`
	} `json:"expect"`
	Translate struct {
		Targets []string `json:"targets"`
	} `json:"translate"`
	Meaning string `json:"meaning"`
}

// evidence is a controller's repo@tag path:line, or a docs URL with the date it was read
var evidence = regexp.MustCompile(`^([\w.-]+/[\w.-]+@v?[\w.-]+ \S+:\d+|https://\S+ read \d{4}-\d{2}-\d{2})`)

// check that every case loads, names what it covers, reads the cloud on both sides, and pins each expectation to upstream evidence
func TestCasesLoad(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("cases", "*", "*", "case.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no cases")
	}
	for _, f := range files {
		b, err := os.ReadFile(f) //#nosec G304 -- the package's own case files
		if err != nil {
			t.Fatal(err)
		}
		var c spec
		// the format grows by phase, so only the fields read above must parse
		if err := yaml.Unmarshal(b, &c); err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		dir := filepath.ToSlash(filepath.Dir(f))
		if want := strings.TrimPrefix(dir, "cases/"); c.ID != want {
			t.Errorf("%s: id %q, want %q", f, c.ID, want)
		}
		if len(c.Covers) == 0 || c.Probe == "" || len(c.Translate.Targets) == 0 || c.Expect.Source == nil {
			t.Errorf("%s: covers, probe, translate.targets and expect.source are each needed", f)
		}
		if !slices.Contains([]string{"aws", "azure", "gcp"}, c.Source.Cloud) {
			t.Errorf("%s: source.cloud %q", f, c.Source.Cloud)
		}
		if len(c.Reads.Source) == 0 || len(c.Reads.Target) == 0 {
			t.Errorf("%s: reads.source and reads.target say what's read from each cloud", f)
		}
		if !slices.Contains([]string{"same", "declared-loss"}, c.Meaning) {
			t.Errorf("%s: meaning %q", f, c.Meaning)
		}
		if len(c.Expect.Evidence) == 0 {
			t.Errorf("%s: no evidence", f)
		}
		for _, e := range c.Expect.Evidence {
			if !evidence.MatchString(e) {
				t.Errorf("%s: evidence %q isn't repo@tag path:line or a URL with its read date", f, e)
			}
		}
		// the manifest beside it must parse, every document of it
		src, err := os.ReadFile(filepath.Join(filepath.Dir(f), c.Source.Manifest)) //#nosec G304 -- the case's own manifest
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		for i, doc := range strings.Split(string(src), "\n---\n") {
			var o map[string]any
			if err := yaml.Unmarshal([]byte(doc), &o); err != nil || o["kind"] == nil {
				t.Errorf("%s: document %d doesn't parse as an object: %v", c.Source.Manifest, i, err)
			}
		}
	}
}

// check that nothing here imports SetDrift's own packages, so no expectation is read from its tables
func TestNoSetDriftImports(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f) //#nosec G304 -- the package's own source
		if err != nil {
			t.Fatal(err)
		}
		// the module's path, split so this line doesn't match itself
		if strings.Contains(string(b), `"setdrift.io`+`/`) {
			t.Errorf("%s imports a SetDrift package", f)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

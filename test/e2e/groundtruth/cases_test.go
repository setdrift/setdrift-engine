// Package groundtruth holds the ground-truth e2e cases, each a source manifest, what to read from the clouds and the meaning expected, written from upstream sources
// this test only loads them, a case without evidence doesn't load, and it imports nothing of SetDrift's, so no expectation can come from SetDrift's own tables
package groundtruth_test

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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
	Meaning  string           `json:"meaning"`
	Variants []map[string]any `json:"variants"`
}

// meanings are what a case or variant may mean on the target, the four compare.Case judges
// expected is a target fact the case writes out, for a target that builds something else on purpose, and source-only reads the source alone, with no target
var meanings = []string{"same", "declared-loss", "expected", "source-only"}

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
		// a source-only case reads the source alone, so it translates for no target
		if len(c.Covers) == 0 || c.Probe == "" || (len(c.Translate.Targets) == 0) != (c.Meaning == "source-only") || c.Expect.Source == nil {
			t.Errorf("%s: covers, probe, translate.targets and expect.source are each needed, and a source-only case has no targets", f)
		}
		if !slices.Contains([]string{"aws", "azure", "gcp"}, c.Source.Cloud) {
			t.Errorf("%s: source.cloud %q", f, c.Source.Cloud)
		}
		if len(c.Reads.Source) == 0 || (len(c.Reads.Target) == 0) != (c.Meaning == "source-only") {
			t.Errorf("%s: reads.source and reads.target say what's read from each cloud, a source-only case reads no target", f)
		}
		if !slices.Contains(meanings, c.Meaning) {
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
		// invoking checkVariants for each variant's reads, meaning and evidence, its defined below
		for _, e := range checkVariants(f, c.Variants) {
			t.Error(e)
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

// checkVariants takes a case file and its variants, and checks each one as the case is checked, giving back what's wrong
// reads, when given, is lists of what's read from each cloud, never the older read, its meaning one of the case's, each evidence pinned to upstream, and a variant run on its own cloud or manifest says what it reads from the source
func checkVariants(f string, variants []map[string]any) []string {
	var out []string
	errorf := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	for i, v := range variants {
		id, _ := v["id"].(string)
		where := f + " variant " + id
		if id == "" {
			errorf("%s: variant %d has no id", f, i)
		}
		if _, ok := v["read"]; ok {
			errorf("%s: read is reads, lists of what's read from each cloud", where)
		}
		reads, _ := v["reads"].(map[string]any)
		if r, ok := v["reads"]; ok && reads == nil {
			errorf("%s: reads %v isn't source and target lists", where, r)
		}
		for side, list := range reads {
			items, ok := list.([]any)
			if !slices.Contains([]string{"source", "target"}, side) || !ok || len(items) == 0 || slices.ContainsFunc(items, func(x any) bool { _, s := x.(string); return !s }) {
				errorf("%s: reads.%s isn't a list of what's read", where, side)
			}
		}
		if m, ok := v["meaning"]; ok {
			if ms, isString := m.(string); !isString || !slices.Contains(meanings, ms) {
				errorf("%s: meaning %v isn't one of %v", where, m, meanings)
			}
		}
		var ev []any
		if e, ok := v["evidence"].([]any); ok {
			ev = append(ev, e...)
		}
		if ex, ok := v["expect"].(map[string]any); ok {
			if e, ok := ex["evidence"].([]any); ok {
				ev = append(ev, e...)
			}
		}
		for _, e := range ev {
			if s, ok := e.(string); !ok || !evidence.MatchString(s) {
				errorf("%s: evidence %v isn't repo@tag path:line or a URL with its read date", where, e)
			}
		}
		src, _ := v["source"].(map[string]any)
		_, cloud := v["cloud"]
		_, manifest := v["manifest"]
		if cloud || manifest || src["cloud"] != nil {
			if items, _ := reads["source"].([]any); len(items) == 0 {
				errorf("%s: runs on its own cloud or manifest, so reads.source says what's read from it", where)
			}
		}
		if m, ok := v["manifest"].(string); ok {
			if _, err := os.Stat(filepath.Join(filepath.Dir(f), m)); err != nil {
				errorf("%s: %v", where, err)
			}
		}
	}
	return out
}

// check that a variant with the older read, a meaning of neither kind, evidence that isn't pinned or its own cloud with no source read is refused
func TestCheckVariantsRefuses(t *testing.T) {
	for _, c := range []struct {
		name, v, want string
	}{
		{"read", `{id: a, read: {source: [x]}}`, "read is reads"},
		{"reads not lists", `{id: a, reads: {target: {gke: x}}}`, "reads.target"},
		{"meaning", `{id: a, meaning: as-decided}`, "meaning"},
		{"meaning not a string", `{id: a, meaning: [same]}`, "meaning"},
		{"evidence", `{id: a, evidence: [the docs]}`, "evidence"},
		{"expect evidence", `{id: a, expect: {evidence: [the docs]}}`, "evidence"},
		{"own cloud", `{id: a, cloud: aws-auto-mode}`, "reads.source"},
		{"own source cloud", `{id: a, source: {cloud: aws}}`, "reads.source"},
		{"own manifest", `{id: a, manifest: case.yaml}`, "reads.source"},
	} {
		var v map[string]any
		if err := yaml.Unmarshal([]byte(c.v), &v); err != nil {
			t.Fatal(err)
		}
		errs := checkVariants("cases/x/y/case.yaml", []map[string]any{v})
		if !slices.ContainsFunc(errs, func(e string) bool { return strings.Contains(e, c.want) }) {
			t.Errorf("%s: not refused: %v", c.name, errs)
		}
	}
	var ok map[string]any
	_ = yaml.Unmarshal([]byte(`{id: a, source: {cloud: aws}, reads: {source: [x], target: ["gke: y"]}, meaning: declared-loss, evidence: ["a/b@v1 c.go:1"]}`), &ok)
	if errs := checkVariants("cases/x/y/case.yaml", []map[string]any{ok}); len(errs) != 0 {
		t.Errorf("good variant refused: %v", errs)
	}
}

// importAllowlist names, by file, each SetDrift package that file may import, every other import of every file is refused
// each file is a test file at the suite's root that only lists what needs a case, never an answer, oracle_guard_test.go imports none so it has no entry
var importAllowlist = map[string][]string{
	// to list the rule families that need a case, never what their answer is
	"completeness_test.go": {capabilityPackage},
}

// suitePath is the suite's own import path, the oracle may import its own packages, like compare
const suitePath = "setdrift.io" + "/setdrift-engine/test/e2e/groundtruth"

// setDriftImports takes the suite's directory and gives back each Go file under it, compare and lib included, that imports a SetDrift package outside the suite
// an import of importAllowlist is let through only in its file at the root, so a file of that name deeper down, or any non-test file, never is
func setDriftImports(dir string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, im := range f.Imports {
			path, err := strconv.Unquote(im.Path.Value)
			if err != nil {
				return err
			}
			if slices.Contains(importAllowlist[filepath.ToSlash(rel)], path) {
				continue
			}
			// the module's path, split so this line doesn't match itself
			if strings.HasPrefix(path, "setdrift.io"+"/") && path != suitePath && !strings.HasPrefix(path, suitePath+"/") {
				out = append(out, fmt.Sprintf("%s imports %s", filepath.ToSlash(rel), path))
			}
		}
		return nil
	})
	return out, err
}

// check that nothing here imports SetDrift's own packages, so no expectation is read from its tables, but the allowlisted test files
func TestNoSetDriftImports(t *testing.T) {
	got, err := setDriftImports(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range got {
		t.Error(v)
	}
	for f, imports := range importAllowlist {
		if !strings.HasSuffix(f, "_test.go") || strings.Contains(f, "/") || len(imports) == 0 {
			t.Errorf("allowlist entry %s must be a test file at the root naming its imports", f)
		}
	}
}

// check that the guard still fails a non-test file that imports a SetDrift package, and an allowlisted name deeper down, and lets the suite's own packages through
func TestNoSetDriftImportsRefuses(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, imp string) {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("package x\n\nimport _ \""+imp+"\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	engine := "setdrift.io" + "/setdrift-engine/pkg/translate"
	write("compare/probe.go", engine)
	write("lib.go", engine)
	write("compare/completeness_test.go", engine)
	write("completeness_test.go", engine)
	write("oracle_guard_test.go", engine)
	write("compare/cmd/gt/main.go", suitePath+"/compare")
	got, err := setDriftImports(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"compare/completeness_test.go imports " + engine, "compare/probe.go imports " + engine, "completeness_test.go imports " + engine, "lib.go imports " + engine, "oracle_guard_test.go imports " + engine}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("violations %v, want %v", got, want)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

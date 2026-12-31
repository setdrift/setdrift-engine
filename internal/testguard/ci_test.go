// tests that every test skipped under race runs in CI's heavy job, without race, so no test is left out of every CI job

package testguard

import (
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// the module, this package, and the go list template that picks every package whose tests import this one, ci.yaml's heavy job runs it as written
const (
	module    = "setdrift.io/setdrift-engine"
	self      = module + "/internal/testguard"
	heavyList = `{{range .TestImports}}{{if eq . "` + self + `"}}{{$.ImportPath}}{{"\n"}}{{end}}{{end}}{{range .XTestImports}}{{if eq . "` + self + `"}}{{$.ImportPath}}{{"\n"}}{{end}}{{end}}`
)

// heavyRun is the whole script of the heavy step, pinned as written, so no hand list, flag, variable or extra command changes what it runs
const heavyRun = "packages=$(go list -f '" + heavyList + "' ./... | sort -u)\n" +
	"echo \"$packages\"\n" +
	"go test -shuffle=on -timeout 20m $packages\n"

// the parts of ci.yaml the check reads, jobs and steps as plain maps so a key the check doesn't expect is seen
type workflow struct {
	Env      map[string]any            `json:"env"`
	Defaults any                       `json:"defaults"`
	Jobs     map[string]map[string]any `json:"jobs"`
}

// check that CI's heavy job runs, without race, every package whose tests import testguard, and that no other file switches on race
// Heavy is then the only way a test skips under race, and the job picks its packages by that import, so a newly skipped test is never left out
func TestHeavyJobRunsEverySkip(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	// invoking checkHeavyJob to check the job runs the pinned script and nothing changes it, its defined below
	checkHeavyJob(t, filepath.Join(root, ".github", "workflows", "ci.yaml"))
	// invoking marked to find the packages by their source, its defined below
	want := marked(t, root)
	if len(want) == 0 {
		t.Fatal("no package's tests import testguard, the scan is broken")
	}
	got := listed(t, root)
	if !slices.Equal(got, want) {
		t.Errorf("the heavy step's go list picks %q, the tests importing testguard are in %q", got, want)
	}
}

// checkHeavyJob takes ci.yaml's path and fails t unless the heavy job always runs, is required, and runs heavyRun as written
// every key of the job and its step is listed, so an env, a shell, defaults, an if or continue-on-error can't change or drop what it runs
func checkHeavyJob(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var w workflow
	if err := yaml.Unmarshal(b, &w); err != nil {
		t.Fatal(err)
	}
	// checking if the workflow sets a Go variable, like GOFLAGS, or defaults, every job takes both
	for k := range w.Env {
		if strings.HasPrefix(k, "GO") {
			t.Errorf("ci.yaml sets %s for every job, so the heavy tests might not run", k)
		}
	}
	if w.Defaults != nil {
		t.Errorf("ci.yaml sets defaults for every job, got %v", w.Defaults)
	}
	job, ok := w.Jobs["heavy"]
	if !ok {
		t.Fatal("ci.yaml has no heavy job")
	}
	for k := range job {
		if !slices.Contains([]string{"needs", "if", "runs-on", "timeout-minutes", "steps"}, k) {
			t.Errorf("the heavy job sets %s, which can skip it or change what it runs", k)
		}
	}
	// checking if it runs whatever the other jobs did once door passed, as a paths filter would skip it
	// ci-result fails when door didn't pass, so a heavy job skipped for it fails CI too
	if job["needs"] != "door" {
		t.Errorf("the heavy job needs %v, want door only", job["needs"])
	}
	if job["if"] != "${{ !cancelled() && needs.door.result == 'success' }}" {
		t.Errorf("the heavy job can be skipped, if %q", job["if"])
	}
	needs, _ := w.Jobs["ci-result"]["needs"].([]any)
	if !slices.Contains(needs, any("heavy")) {
		t.Error("ci-result doesn't need the heavy job, so a failed heavy test wouldn't fail CI")
	}
	if !slices.Contains(needs, any("door")) {
		t.Error("ci-result doesn't need door, so a heavy job door skipped wouldn't fail CI")
	}
	steps, _ := job["steps"].([]any)
	found := false
	for _, v := range steps {
		s, _ := v.(map[string]any)
		if s["name"] != "Heavy tests without race" {
			// another script could set GOFLAGS for the steps after it
			if s["run"] != nil {
				t.Errorf("the heavy job runs another script, got\n%s", s["run"])
			}
			continue
		}
		found = true
		for k := range s {
			if k != "name" && k != "run" {
				t.Errorf("the heavy step sets %s, which can skip it or change what it runs", k)
			}
		}
		if s["run"] != heavyRun {
			t.Errorf("the heavy step's script changed, want\n%sgot\n%s", heavyRun, s["run"])
		}
	}
	if !found {
		t.Fatal(`the heavy job has no step "Heavy tests without race"`)
	}
}

// marked takes the module's root and gives back, sorted, every package with a test file importing testguard
// failing t for any file outside testguard with a race build constraint, a test only in one mode would be another way to skip under race
// and for any non-test file outside testguard importing it, a helper wrapping Heavy would skip tests in packages the heavy job doesn't pick
func marked(t *testing.T, root string) []string {
	t.Helper()
	var pkgs []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// checking if its a directory with no package to import, if so its skipped
			if n := d.Name(); p != root && (strings.HasPrefix(n, ".") || n == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		rel, _ := filepath.Rel(root, filepath.Dir(p))
		pkg := module + "/" + filepath.ToSlash(rel)
		// ./... leaves these directories out, so their tests never run, but a package in one can still be imported
		unlisted := slices.ContainsFunc(strings.Split(filepath.ToSlash(rel), "/"), func(n string) bool {
			return strings.HasPrefix(n, "_") || n == "testdata" || n == "vendor"
		})
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly|parser.ParseComments)
		if err != nil {
			// a test's input can be Go that doesn't parse, nothing can import that
			if unlisted {
				return nil
			}
			return err
		}
		// checking if a build constraint names race, if so its refused outside testguard
		for _, g := range f.Comments {
			if g.Pos() > f.Package {
				break
			}
			for _, c := range g.List {
				if !constraint.IsGoBuild(c.Text) && !constraint.IsPlusBuild(c.Text) {
					continue
				}
				expr, err := constraint.Parse(c.Text)
				if err != nil {
					return err
				}
				if namesRace(expr) && pkg != self {
					t.Errorf("%s switches on race with %q, use testguard.Heavy so CI's heavy job runs it", p, c.Text)
				}
			}
		}
		for _, imp := range f.Imports {
			if path, _ := strconv.Unquote(imp.Path.Value); path != self {
				continue
			}
			if !strings.HasSuffix(p, "_test.go") {
				if pkg != self {
					t.Errorf("%s imports testguard outside a test, only _test.go files may", p)
				}
				continue
			}
			if !unlisted && !slices.Contains(pkgs, pkg) {
				pkgs = append(pkgs, pkg)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(pkgs)
	return pkgs
}

// namesRace takes a build constraint and gives back whether it names the race tag anywhere in it
func namesRace(e constraint.Expr) bool {
	switch e := e.(type) {
	case *constraint.TagExpr:
		return e.Tag == "race"
	case *constraint.NotExpr:
		return namesRace(e.X)
	case *constraint.AndExpr:
		return namesRace(e.X) || namesRace(e.Y)
	case *constraint.OrExpr:
		return namesRace(e.X) || namesRace(e.Y)
	}
	return false
}

// listed takes the module's root and gives back, sorted, the packages the heavy step's go list picks
func listed(t *testing.T, root string) []string {
	t.Helper()
	cmd := exec.Command("go", "list", "-f", heavyList, "./...")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	var pkgs []string
	for _, l := range strings.Fields(string(out)) {
		if !slices.Contains(pkgs, l) {
			pkgs = append(pkgs, l)
		}
	}
	slices.Sort(pkgs)
	return pkgs
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

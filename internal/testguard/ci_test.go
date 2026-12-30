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

// the parts of ci.yaml the check reads
type workflow struct {
	Jobs map[string]struct {
		If    string `json:"if"`
		Needs any    `json:"needs"`
		Steps []struct {
			Name string `json:"name"`
			Run  string `json:"run"`
		} `json:"steps"`
	} `json:"jobs"`
}

// check that CI's heavy job runs, without race, every package whose tests import testguard, and that no other file switches on race
// Heavy is then the only way a test skips under race, and the job picks its packages by that import, so a newly skipped test is never left out
func TestHeavyJobRunsEverySkip(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	// invoking heavyStep to read the job's test step, its defined below
	run := heavyStep(t, filepath.Join(root, ".github", "workflows", "ci.yaml"))
	if !strings.Contains(run, "go list -f '"+heavyList+"' ./...") {
		t.Errorf("the heavy step doesn't pick its packages with go list -f '%s' ./..., got\n%s", heavyList, run)
	}
	if !strings.Contains(run, "go test ") {
		t.Errorf("the heavy step runs no go test, got\n%s", run)
	}
	for _, flag := range []string{"-race", "-short", "-run", "-skip"} {
		if strings.Contains(run, flag) {
			t.Errorf("the heavy step runs with %s, so a test skipped under race might not run, got\n%s", flag, run)
		}
	}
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

// heavyStep takes ci.yaml's path and gives back the heavy job's "Heavy tests without race" run, failing t if the job can be skipped or isnt required
func heavyStep(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var w workflow
	if err := yaml.Unmarshal(b, &w); err != nil {
		t.Fatal(err)
	}
	job, ok := w.Jobs["heavy"]
	if !ok {
		t.Fatal("ci.yaml has no heavy job")
	}
	// checking if it runs whatever the other jobs did, as a paths filter or a needs would skip it
	if job.If != "${{ !cancelled() }}" || job.Needs != nil {
		t.Errorf("the heavy job can be skipped, if %q needs %q", job.If, job.Needs)
	}
	if needs, _ := w.Jobs["ci-result"].Needs.([]any); !slices.Contains(needs, any("heavy")) {
		t.Error("ci-result doesn't need the heavy job, so a failed heavy test wouldn't fail CI")
	}
	for _, s := range job.Steps {
		if s.Name == "Heavy tests without race" {
			return s.Run
		}
	}
	t.Fatal(`the heavy job has no step "Heavy tests without race"`)
	return ""
}

// marked takes the module's root and gives back, sorted, every package with a test file importing testguard
// failing t for any file outside testguard with a race build constraint, a test only in one mode would be another way to skip under race
func marked(t *testing.T, root string) []string {
	t.Helper()
	var pkgs []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// checking if its a directory go doesn't build, if so its skipped
			if n := d.Name(); p != root && (strings.HasPrefix(n, ".") || strings.HasPrefix(n, "_") || n == "testdata" || n == "vendor" || n == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly|parser.ParseComments)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, filepath.Dir(p))
		pkg := module + "/" + filepath.ToSlash(rel)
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
		if !strings.HasSuffix(p, "_test.go") {
			return nil
		}
		for _, imp := range f.Imports {
			if path, _ := strconv.Unquote(imp.Path.Value); path == self && !slices.Contains(pkgs, pkg) {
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

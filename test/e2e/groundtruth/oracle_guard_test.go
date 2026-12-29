// holds the suite to its first rule, the oracle never asks setdrift what the right answer is
// no file under test/e2e/groundtruth imports anything of setdrift-engine but the suite's own packages, except completeness_test.go, which imports pkg/capability to list families
// it covers Go only, the shell probes call setdrift export and translate, which are what's under test, and review holds them to nothing else

package groundtruth_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// module is setdrift-engine's module path, and suite the suite's own packages under it
const (
	module = "setdrift.io/setdrift-engine/"
	suite  = module + "test/e2e/groundtruth"
)

// gateFile is the one file that may import pkg/capability and name it, and only for listing families
const gateFile = "completeness_test.go"

// TestOracleImportsNothingOfSetDrift parses every Go file of the suite and fails on any import of setdrift-engine outside the suite, but the gate's pkg/capability
func TestOracleImportsNothingOfSetDrift(t *testing.T) {
	for _, v := range importViolations(t, ".") {
		t.Error(v)
	}
}

// TestGuardCatchesAnImport plants a file importing pkg/translate and one naming pkg/capability, and checks the guard finds both
func TestGuardCatchesAnImport(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "probe.go"), []byte("package x\n\nimport _ \""+module+"pkg/translate\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, gateFile), []byte("package x\n\nimport _ \""+module+"pkg/capability\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "probe.sh"), []byte("cat pkg/capability/platforms/eks.yaml\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v := importViolations(t, dir); len(v) != 1 || !strings.Contains(v[0], "pkg/translate") {
		t.Errorf("import violations %v, want the one of probe.go", v)
	}
	if v := nameViolations(t, dir); len(v) != 1 || !strings.Contains(v[0], "probe.sh") {
		t.Errorf("name violations %v, want the one of probe.sh", v)
	}
}

// importViolations takes a directory and gives back each import of setdrift-engine outside the suite, but the gate's pkg/capability
func importViolations(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, im := range f.Imports {
			path := strings.Trim(im.Path.Value, `"`)
			if !strings.HasPrefix(path, module) || strings.HasPrefix(path, suite) {
				continue
			}
			// checking if its the gate importing pkg/capability, the one exception, if not its the oracle asking setdrift
			if filepath.Base(p) == gateFile && path == module+"pkg/capability" {
				continue
			}
			out = append(out, p+" imports "+path+", the oracle must not ask setdrift what the answer is")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestOracleDependsOnNothingOfSetDrift lists the comparer's dependencies with go list -deps and fails on any setdrift-engine package outside the suite
// this catches an import through another package too, which the parse above cant see
func TestOracleDependsOnNothingOfSetDrift(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go isnt on PATH")
	}
	out, err := exec.Command("go", "list", "-deps", "-test", "./compare/...").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	for _, dep := range strings.Fields(string(out)) {
		if strings.HasPrefix(dep, module) && !strings.HasPrefix(dep, suite) {
			t.Errorf("the comparer depends on %s, the oracle must not ask setdrift what the answer is", dep)
		}
	}
}

// TestOracleReadsNoCapability fails when a file of the suite other than the gate names pkg/capability, so no probe, case or script reads its yaml
func TestOracleReadsNoCapability(t *testing.T) {
	for _, v := range nameViolations(t, ".") {
		t.Error(v)
	}
}

// nameViolations takes a directory and gives back each file but the gate and this guard that names pkg/capability
func nameViolations(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		base := filepath.Base(p)
		if base == gateFile || base == "oracle_guard_test.go" {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "pkg/capability") || strings.Contains(string(b), "capability/platforms") {
			out = append(out, p+" names pkg/capability, only "+gateFile+" may, to list families")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

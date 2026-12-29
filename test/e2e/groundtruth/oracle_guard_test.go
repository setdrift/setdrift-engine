// holds the suite to its first rule, the oracle never asks setdrift what the right answer is
// no file under test/e2e/groundtruth imports anything of setdrift-engine but the suite's own packages, except the root's completeness_test.go, which imports pkg/capability to list families
// it covers Go only, the shell probes call setdrift export and translate, which are what's under test, and review holds them to nothing else

package groundtruth_test

import (
	"go/ast"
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
	suite  = module + "test/e2e/groundtruth/"
)

// inSuite says whether an import path is the suite's own, the root package or one under it, never a sibling like groundtruthx
func inSuite(path string) bool { return strings.HasPrefix(path+"/", suite) }

// isRootFile takes the walk's root and a path and says whether the path is the named file at the root, never one of that name deeper down
func isRootFile(root, p, name string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel == name
}

// gateFile is the one file, at the suite's root, that may import pkg/capability and name it, and only for listing families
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
	// a file named like the gate but deeper down gets no exemption, and a comment naming the package isnt a read
	deep := filepath.Join(dir, "compare")
	if err := os.MkdirAll(deep, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deep, gateFile), []byte("package x\n\nimport _ \""+module+"pkg/capability\"\n\nvar p = \"pkg/capability/platforms\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deep, "note.go"), []byte("package x\n\n// unlike pkg/capability this reads the cloud\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deep, "sibling.go"), []byte("package x\n\nimport _ \""+module+"test/e2e/groundtruthx\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	v := importViolations(t, dir)
	if len(v) != 3 || !strings.Contains(strings.Join(v, " "), "pkg/translate") || !strings.Contains(strings.Join(v, " "), "groundtruthx") {
		t.Errorf("import violations %v, want probe.go, the deep gate file and the sibling package", v)
	}
	v = nameViolations(t, dir)
	if len(v) != 2 || !strings.Contains(strings.Join(v, " "), "probe.sh") || strings.Contains(strings.Join(v, " "), "note.go") {
		t.Errorf("name violations %v, want probe.sh and the deep gate file, never the comment", v)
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
			if !strings.HasPrefix(path, module) || inSuite(path) {
				continue
			}
			// checking if its the gate importing pkg/capability, the one exception, if not its the oracle asking setdrift
			if isRootFile(root, p, gateFile) && path == module+"pkg/capability" {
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
		if strings.HasPrefix(dep, module) && !inSuite(dep) {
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

// nameViolations takes a directory and gives back each file but the root's gate and guard that names pkg/capability
// a Go file names it in an import or a string, read from its syntax tree, so a comment about the package isnt a read, any other file by its text
func nameViolations(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if isRootFile(root, p, gateFile) || isRootFile(root, p, "oracle_guard_test.go") {
			return nil
		}
		names, err := namesCapability(p)
		if err != nil {
			return err
		}
		if names {
			out = append(out, p+" names pkg/capability, only "+gateFile+" may, to list families")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// namesCapability takes a file and says whether it names pkg/capability or its platform files
func namesCapability(p string) (bool, error) {
	named := func(s string) bool {
		return strings.Contains(s, "pkg/capability") || strings.Contains(s, "capability/platforms")
	}
	if !strings.HasSuffix(p, ".go") {
		b, err := os.ReadFile(p) //#nosec G304 -- a file of the suite
		return err == nil && named(string(b)), err
	}
	f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
	if err != nil {
		return false, err
	}
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && named(lit.Value) {
			found = true
		}
		return !found
	})
	return found, nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// holds the suite to its first rule, the oracle never asks setdrift what the right answer is
// no file under test/e2e/groundtruth imports anything of setdrift-engine but the suite's own packages, except the root's completeness_test.go, which imports pkg/capability to list families
// and go list checks no suite package reaches one through another package
// it covers Go only, the shell probes call setdrift export and translate, which are what's under test, and review holds them to nothing else

package groundtruth_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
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

// capabilityPackage is the one SetDrift package the gate may import
const capabilityPackage = module + "pkg/capability"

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
	if err := os.WriteFile(filepath.Join(deep, "raw.go"), []byte("package x\n\nimport _ `"+module+"pkg/platform`\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, src := range map[string]string{
		"sum.go":  `var p = "pkg/" + "capability"`,
		"join.go": `var p = filepath.Join("..", "pkg", "capability", name)`,
		"mix.go":  `var p = path.Join(root, "pkg/"+("capa"+"bility"))`,
		"ok.go":   `var p = filepath.Join("pkg", name, "capability")`,
	} {
		if err := os.WriteFile(filepath.Join(deep, name), []byte("package x\n\n"+src+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	v := importViolations(t, dir)
	if len(v) != 4 || !strings.Contains(strings.Join(v, " "), "raw.go") || !strings.Contains(strings.Join(v, " "), "pkg/translate") || !strings.Contains(strings.Join(v, " "), "groundtruthx") {
		t.Errorf("import violations %v, want probe.go, the deep gate file, the raw string and the sibling package", v)
	}
	v = nameViolations(t, dir)
	joined := strings.Join(v, " ")
	if len(v) != 5 || !strings.Contains(joined, "probe.sh") || !strings.Contains(joined, "sum.go") || !strings.Contains(joined, "join.go") || !strings.Contains(joined, "mix.go") || strings.Contains(joined, "note.go") {
		t.Errorf("name violations %v, want probe.sh, the deep gate file, the sum and both joins, never the comment", v)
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
			// unquoting, since an import path may be a raw string too
			path, err := strconv.Unquote(im.Path.Value)
			if err != nil {
				return err
			}
			if !strings.HasPrefix(path, module) || inSuite(path) {
				continue
			}
			// checking if its the gate importing pkg/capability, the one exception, if not its the oracle asking setdrift
			if isRootFile(root, p, gateFile) && path == capabilityPackage {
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

// TestOracleDependsOnNothingOfSetDrift lists every suite package's dependencies, tests included, with go list and fails on any that reaches a setdrift-engine package outside the suite
// this catches an import through another package too, which the parse above cant see
func TestOracleDependsOnNothingOfSetDrift(t *testing.T) {
	cmd := exec.Command("go", "list", "-test", "-deps", "-f", `{{.ImportPath}}{{range .Imports}}{{"\t"}}{{.}}{{end}}`, "./...")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, stderr.String())
	}
	graph := map[string][]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(line, "\t")
		graph[f[0]] = f[1:]
	}
	// checking the list holds the suite, an empty one would pass anything
	if _, ok := graph[suite+"compare"]; !ok {
		t.Fatalf("go list gave no %scompare", suite)
	}
	for _, v := range depViolations(graph) {
		t.Error(v)
	}
}

// depViolations takes each package's imports, as go list -test names them, and gives back each setdrift-engine package outside the suite a suite package reaches
// the one edge not followed is the root's test package importing pkg/capability, which is completeness_test.go's, the parse above holds every other file to that
func depViolations(graph map[string][]string) []string {
	// a test variant is named like pkg [other.test]
	plain := func(p string) string {
		p, _, _ = strings.Cut(p, " ")
		return p
	}
	rootTest := strings.TrimSuffix(suite, "/") + "_test"
	var queue []string
	// from says which package first reached each one, empty for a suite package
	from := map[string]string{}
	for p := range graph {
		if inSuite(plain(p)) || plain(p) == rootTest {
			queue = append(queue, p)
			from[p] = ""
		}
	}
	slices.Sort(queue)
	var out []string
	for i := 0; i < len(queue); i++ {
		p := queue[i]
		for _, dep := range graph[p] {
			if plain(p) == rootTest && plain(dep) == capabilityPackage {
				continue
			}
			if _, seen := from[dep]; seen {
				continue
			}
			from[dep] = p
			if d := plain(dep); strings.HasPrefix(d, module) && !inSuite(d) && d != rootTest {
				out = append(out, plain(p)+" depends on "+d+", the oracle must not ask setdrift what the answer is")
				continue
			}
			queue = append(queue, dep)
		}
	}
	return out
}

// check that the dependency guard lets through only the gate's own edge to pkg/capability
func TestDepViolations(t *testing.T) {
	root := strings.TrimSuffix(suite, "/")
	rootTest := root + "_test [" + root + ".test]"
	capability := []string{module + "internal/kube"}
	ok := map[string][]string{
		root + ".test":    {rootTest},
		rootTest:          {capabilityPackage, suite + "compare"},
		capabilityPackage: capability,
		suite + "compare": {"fmt"},
	}
	if v := depViolations(ok); len(v) != 0 {
		t.Errorf("the gate's own import was refused: %v", v)
	}
	for name, c := range map[string]struct{ from, dep string }{
		"the comparer on pkg/capability": {suite + "compare", capabilityPackage},
		"the gate on pkg/translate":      {rootTest, module + "pkg/translate"},
		"a test variant on internal":     {suite + "compare [" + suite + "compare.test]", module + "internal/kube"},
		"through another package":        {suite + "compare", "acme.com/shop"},
	} {
		graph := maps.Clone(ok)
		graph["acme.com/shop"] = []string{module + "pkg/platform"}
		graph[c.from] = append(slices.Clone(graph[c.from]), c.dep)
		if v := depViolations(graph); len(v) == 0 {
			t.Errorf("%s was let through", name)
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
		if e, ok := n.(ast.Expr); ok && named(builtString(e)) {
			found = true
		}
		return !found
	})
	return found, nil
}

// builtString takes an expression and gives back the string it builds from its literals, a sum or a filepath.Join, with a NUL for each part it cant read
func builtString(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.BasicLit:
		if s, err := strconv.Unquote(e.Value); e.Kind == token.STRING && err == nil {
			return s
		}
	case *ast.ParenExpr:
		return builtString(e.X)
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			return builtString(e.X) + builtString(e.Y)
		}
	case *ast.CallExpr:
		if sel, ok := e.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Join" {
			if x, ok := sel.X.(*ast.Ident); ok && (x.Name == "filepath" || x.Name == "path") {
				parts := make([]string, len(e.Args))
				for i, a := range e.Args {
					parts[i] = builtString(a)
				}
				return strings.Join(parts, "/")
			}
		}
	}
	return "\x00"
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

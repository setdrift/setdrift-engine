// checks that every test's random input comes from a fixed seed, so two runs of a test read the same input and give the same result

package testguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// unseededAllowed are the test files that may read input no seed fixes, each with who owns it, why, and until when, it fails here once its date has passed
// an entry naming a pull request is that pull request's to take out, so it isnt failed for reading only seeded input once that pull request lands
var unseededAllowed = map[string]struct{ owner, why, until string }{
	"internal/gatekeeper/contract/budget_test.go": {"#598", "#598 seeds this file's runs, it's in a fix round, so it isnt changed here", "2027-01-15"},
	"pkg/redact/inflate_test.go":                  {"#598", "#598 seeds this file's runs, it's in a fix round, so it isnt changed here", "2027-01-15"},
	// the gatekeeper's tests leave TLS connections writing after they end, so a later test's cryptotest.SetGlobalRandom races them under -race
	// their keys only sign and carry the test's traffic, no judged input is random, the cluster key is fixed in auth_test.go
	"cmd/gatekeeper/stop_test.go":         {"dhselman", "a transport key only, and its TLS connections run past the test, which SetGlobalRandom races", "2027-03-31"},
	"internal/gatekeeper/auth_test.go":    {"dhselman", "transport keys only, and the package's tests leave TLS connections running, which SetGlobalRandom races", "2027-03-31"},
	"internal/gatekeeper/gate_test.go":    {"dhselman", "transport keys only, and its tests leave TLS connections running, which SetGlobalRandom races", "2027-03-31"},
	"internal/gatekeeper/request_test.go": {"dhselman", "transport keys only, and the package's tests leave TLS connections running, which SetGlobalRandom races", "2027-03-31"},
}

// globalRand are math/rand's and math/rand/v2's functions that draw from the package's own source, which the runtime seeds at random
var globalRand = map[string]bool{
	"Int": true, "IntN": true, "Intn": true, "Int31": true, "Int31n": true, "Int32": true, "Int32N": true, "Int63": true, "Int63n": true, "Int64": true, "Int64N": true,
	"Uint32": true, "Uint32N": true, "Uint64": true, "Uint64N": true, "UintN": true, "N": true, "Float32": true, "Float64": true, "ExpFloat64": true, "NormFloat64": true,
	"Perm": true, "Shuffle": true, "Read": true, "Seed": true,
}

// check that no test seeds math/rand from the clock or draws from its global source, and that every test reaching crypto/rand or a key generator fixes it with cryptotest.SetGlobalRandom
// a random input that changes every run makes a test that passes today and fails tomorrow on the same code, the v0.7.0 lesson of random bytes hitting the gzip header
func TestRandomIsSeeded(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("no go.mod at %s: %v", root, err)
	}
	byDir := map[string][]string{}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); path != root && (name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, "_test.go") {
			byDir[filepath.Dir(path)] = append(byDir[filepath.Dir(path)], path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	used := map[string]bool{}
	dirs := make([]string, 0, len(byDir))
	for dir := range byDir {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	for _, dir := range dirs {
		for _, f := range unseeded(t, root, byDir[dir]) {
			if _, ok := unseededAllowed[f.file]; ok {
				used[f.file] = true
				continue
			}
			found = append(found, f.file+":"+f.line+" in "+f.fn+", "+f.what)
		}
	}
	sort.Strings(found)
	for _, f := range found {
		t.Errorf("%s, seed it with a constant, rand.New(rand.NewPCG(1, n)), or call cryptotest.SetGlobalRandom(t, 1) first in the test", f)
	}
	today := todayUTC()
	allowed := make([]string, 0, len(unseededAllowed))
	for file := range unseededAllowed {
		allowed = append(allowed, file)
	}
	sort.Strings(allowed)
	for _, file := range allowed {
		a := unseededAllowed[file]
		if a.until < today {
			t.Errorf("%s is allowed unseeded input until %s, past now, %s owns seeding it or taking the entry out (%s)", file, a.until, a.owner, a.why)
		}
		if !used[file] && !strings.HasPrefix(a.owner, "#") {
			t.Errorf("%s is in unseededAllowed but reads only seeded input, take it out", file)
		}
	}
}

// check that the walk gives the same findings every time on helpers that call each other, each test reaching crypto randomness through a loop of them
// a cache of helpers still being walked, taken as clean, and walks in map order gave one finding in some runs and two in others
func TestRandomIsSeededRecursiveHelpers(t *testing.T) {
	dir := t.TempDir()
	src := `package loop

import (
	"crypto/rand"
	"testing"
)

func ping(n int) { if n > 0 { pong(n - 1) } }

func pong(n int) { if n > 0 { ping(n - 1) }; key() }

func key() { b := make([]byte, 8); _, _ = rand.Read(b) }

func TestPing(t *testing.T) { ping(3) }

func TestPong(t *testing.T) { pong(3) }

func TestPlain(t *testing.T) { _ = 1 }
`
	path := filepath.Join(dir, "loop_test.go")
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	var first string
	for run := range 200 {
		var got []string
		for _, f := range unseeded(t, dir, []string{path}) {
			got = append(got, f.fn+": "+f.what)
		}
		sort.Strings(got)
		joined := strings.Join(got, "\n")
		if run == 0 {
			first = joined
			if len(got) != 2 {
				t.Fatalf("want TestPing and TestPong found, got %q", got)
			}
			continue
		}
		if joined != first {
			t.Fatalf("run %d found %q, run 0 found %q", run, joined, first)
		}
	}
}

// unseededRead is a read of input no seed fixes, by its file, line, function and what it is
type unseededRead struct{ file, line, fn, what string }

// unseeded parses one package's test files and gives back each clock seed, global math/rand draw, and test reaching crypto randomness without cryptotest.SetGlobalRandom
func unseeded(t *testing.T, root string, paths []string) []unseededRead {
	t.Helper()
	fset := token.NewFileSet()
	var reads []unseededRead
	// the package's functions, by name, with what they call and whether they use crypto randomness themselves, for the tests that reach it through a helper
	type fnInfo struct {
		file, line string
		calls      map[string]bool
		crypto     string
		fixes      bool
	}
	fns := map[string]*fnInfo{}
	for _, path := range paths {
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		names := importNames(file)
		at := func(n ast.Node) string { return strconv.Itoa(fset.Position(n.Pos()).Line) }
		for _, decl := range file.Decls {
			name := "package var"
			var body ast.Node = decl
			if fn, ok := decl.(*ast.FuncDecl); ok {
				if fn.Body == nil {
					continue
				}
				name, body = fn.Name.Name, fn.Body
				if fn.Recv != nil && len(fn.Recv.List) == 1 {
					name = recvName(fn.Recv.List[0].Type) + "." + name
				}
			}
			info := &fnInfo{file: rel, line: at(decl), calls: map[string]bool{}}
			ast.Inspect(body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					if id, ok := n.Fun.(*ast.Ident); ok {
						info.calls[id.Name] = true
					}
					if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
						info.calls["."+sel.Sel.Name] = true
						if pkg, ok := sel.X.(*ast.Ident); ok {
							path := names[pkg.Name]
							switch {
							case isMathRand(path) && strings.HasPrefix(sel.Sel.Name, "New") && holdsClock(n.Args, names):
								reads = append(reads, unseededRead{rel, at(n), name, "a random source seeded from the clock"})
							case isMathRand(path) && globalRand[sel.Sel.Name]:
								reads = append(reads, unseededRead{rel, at(n), name, "a draw from " + path + "'s global source"})
							case path == "testing/cryptotest" && sel.Sel.Name == "SetGlobalRandom":
								info.fixes = true
							case strings.HasPrefix(path, "crypto/") && path != "crypto/rand" && strings.HasPrefix(sel.Sel.Name, "GenerateKey"):
								info.crypto = path + "." + sel.Sel.Name
							}
						}
					}
				case *ast.SelectorExpr:
					if pkg, ok := n.X.(*ast.Ident); ok && names[pkg.Name] == "crypto/rand" && info.crypto == "" {
						info.crypto = "crypto/rand." + n.Sel.Name
					}
				case *ast.AssignStmt:
					for i, l := range n.Lhs {
						if id, ok := l.(*ast.Ident); ok && i < len(n.Rhs) && strings.Contains(strings.ToLower(id.Name), "seed") && holdsClock(n.Rhs[i:i+1], names) {
							reads = append(reads, unseededRead{rel, at(n), name, "a seed taken from the clock"})
						}
					}
				}
				return true
			})
			if name == "package var" {
				if info.crypto != "" {
					reads = append(reads, unseededRead{rel, info.line, name, "crypto randomness, " + info.crypto + ", outside any test"})
				}
				continue
			}
			fns[name] = info
		}
	}
	// the package's functions by name, sorted, so every walk below goes in one order and gives the same findings every run
	names := make([]string, 0, len(fns))
	for name := range fns {
		names = append(names, name)
	}
	sort.Strings(names)
	// callees gives back the package's functions a function calls, sorted, a method called as .name matched to every method of that name, a helper by its plain name
	callees := func(info *fnInfo) []string {
		var out []string
		for _, fn := range names {
			for called := range info.calls {
				if fn == called || strings.HasPrefix(called, ".") && strings.HasSuffix(fn, called) {
					out = append(out, fn)
					break
				}
			}
		}
		return out
	}
	// reaches walks from one test through the functions it calls, breadth first, each visited once, and gives back the first crypto randomness it finds
	// each test gets its own visited set, so a helper still being walked from one test is never taken as clean for another
	reaches := func(test string) string {
		visited := map[string]bool{test: true}
		queue := []string{test}
		for len(queue) > 0 {
			info := fns[queue[0]]
			queue = queue[1:]
			if info.crypto != "" {
				return info.crypto
			}
			for _, fn := range callees(info) {
				if !visited[fn] {
					visited[fn] = true
					queue = append(queue, fn)
				}
			}
		}
		return ""
	}
	for _, name := range names {
		info := fns[name]
		if !isTestFunc(name) || info.fixes {
			continue
		}
		if r := reaches(name); r != "" {
			reads = append(reads, unseededRead{info.file, info.line, name, "crypto randomness, " + r + ", with no cryptotest.SetGlobalRandom"})
		}
	}
	return reads
}

// importNames gives back each import's name in the file, by the name it's used as, its last path element when it isnt renamed and isnt a /vN path
func importNames(file *ast.File) map[string]string {
	names := map[string]string{}
	for _, imp := range file.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		name := path[strings.LastIndex(path, "/")+1:]
		if strings.HasPrefix(name, "v") && len(name) > 1 && strings.Trim(name[1:], "0123456789") == "" {
			trimmed := path[:strings.LastIndex(path, "/")]
			name = trimmed[strings.LastIndex(trimmed, "/")+1:]
		}
		if imp.Name != nil {
			name = imp.Name.Name
		}
		names[name] = path
	}
	return names
}

// isMathRand tells if an import path is math/rand or math/rand/v2
func isMathRand(path string) bool { return path == "math/rand" || path == "math/rand/v2" }

// holdsClock tells if any of the expressions calls time.Now, the clock as a seed
func holdsClock(exprs []ast.Expr, names map[string]string) bool {
	found := false
	for _, e := range exprs {
		ast.Inspect(e, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
					if pkg, ok := sel.X.(*ast.Ident); ok && names[pkg.Name] == "time" && sel.Sel.Name == "Now" {
						found = true
					}
				}
			}
			return !found
		})
	}
	return found
}

// recvName gives back a method receiver's type name, past a pointer
func recvName(e ast.Expr) string {
	if s, ok := e.(*ast.StarExpr); ok {
		e = s.X
	}
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// todayUTC gives back today's date in UTC as 2006-01-02, the date an allowed entry is checked against
func todayUTC() string { return time.Now().UTC().Format("2006-01-02") }

// isTestFunc tells if a name is a test's, fuzz test's or benchmark's, the entry points go test runs
func isTestFunc(name string) bool {
	for _, p := range []string{"Test", "Fuzz", "Benchmark"} {
		if strings.HasPrefix(name, p) && name != "TestMain" {
			return true
		}
	}
	return false
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

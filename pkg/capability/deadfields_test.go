// tests that every field the capability yaml sets is read by the code, so a setting nothing prints or acts on fails here instead of passing every review

package capability

import (
	"encoding/json"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
)

// yamlFields gives back every field of the capability map's types the yaml can set, as Type.Field, walking the types from Map down
func yamlFields() map[string]bool {
	out := map[string]bool{}
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type)
	walk = func(t reflect.Type) {
		for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
			if t.Kind() == reflect.Map {
				walk(t.Key())
			}
			t = t.Elem()
		}
		if t.Kind() != reflect.Struct || seen[t] || t.PkgPath() != reflect.TypeFor[Map]().PkgPath() {
			return
		}
		seen[t] = true
		for f := range t.Fields() {
			tag := strings.Split(f.Tag.Get("json"), ",")[0]
			// checking if the yaml can set the field, an unexported or json:"-" one it can't
			if !f.IsExported() || tag == "-" {
				continue
			}
			if !f.Anonymous {
				out[t.Name()+"."+f.Name] = true
			}
			walk(f.Type)
		}
	}
	walk(reflect.TypeFor[Map]())
	return out
}

// listed is one package of go list's output
type listed struct {
	ImportPath string
	Dir        string
	Export     string
	GoFiles    []string
	ImportMap  map[string]string
	Module     *struct{ Main bool }
}

// fieldReads type-checks every package of the module, its tests left out, and gives back each field of this package's types read somewhere, as Type.Field
// a field only written, like the left side of an assignment, or only read in a check* function of this package, which validates the yaml, isn't read
func fieldReads(t *testing.T) map[string]bool {
	t.Helper()
	cmd := exec.Command("go", "list", "-e", "-export", "-deps", "-json=ImportPath,Dir,Export,GoFiles,ImportMap,Module", "./...")
	cmd.Dir = moduleRoot(t)
	b, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	exports := map[string]string{}
	var mine []listed
	for dec := json.NewDecoder(strings.NewReader(string(b))); dec.More(); {
		var p listed
		if err := dec.Decode(&p); err != nil {
			t.Fatal(err)
		}
		exports[p.ImportPath] = p.Export
		if p.Module != nil && p.Module.Main {
			mine = append(mine, p)
		}
	}
	self := reflect.TypeFor[Map]().PkgPath()
	reads := map[string]bool{}
	fset := token.NewFileSet()
	for _, p := range mine {
		var files []*ast.File
		for _, name := range p.GoFiles {
			f, err := parser.ParseFile(fset, filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, f)
		}
		imp := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
			if v, ok := p.ImportMap[path]; ok {
				path = v
			}
			return os.Open(exports[path])
		})
		info := &types.Info{Selections: map[*ast.SelectorExpr]*types.Selection{}}
		if _, err := (&types.Config{Importer: imp, Error: func(error) {}}).Check(p.ImportPath, fset, files, info); err != nil {
			t.Fatalf("%s: %v", p.ImportPath, err)
		}
		for _, f := range files {
			written := map[*ast.SelectorExpr]bool{}
			validating := map[*ast.SelectorExpr]bool{}
			ast.Inspect(f, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.AssignStmt:
					// checking if the assignment sets a field, if so the field isn't read by it
					if n.Tok == token.ASSIGN || n.Tok == token.DEFINE {
						for _, l := range n.Lhs {
							if s, ok := l.(*ast.SelectorExpr); ok {
								written[s] = true
							}
						}
					}
				case *ast.FuncDecl:
					if p.ImportPath == self && strings.HasPrefix(n.Name.Name, "check") {
						ast.Inspect(n, func(m ast.Node) bool {
							if s, ok := m.(*ast.SelectorExpr); ok {
								validating[s] = true
							}
							return true
						})
					}
				}
				return true
			})
			for s, sel := range info.Selections {
				if sel.Kind() != types.FieldVal || written[s] || validating[s] || fset.File(s.Pos()) != fset.File(f.Pos()) {
					continue
				}
				// walking the selection's path, a promoted field reads each embedded field on its way
				typ := sel.Recv()
				for _, i := range sel.Index() {
					for {
						if ptr, ok := typ.(*types.Pointer); ok {
							typ = ptr.Elem()
							continue
						}
						break
					}
					named, ok := typ.(*types.Named)
					if !ok {
						break
					}
					st, ok := named.Underlying().(*types.Struct)
					if !ok || i >= st.NumFields() {
						break
					}
					if obj := named.Obj(); obj.Pkg() != nil && obj.Pkg().Path() == self {
						reads[obj.Name()+"."+st.Field(i).Name()] = true
					}
					typ = st.Field(i).Type()
				}
			}
		}
	}
	return reads
}

// moduleRoot gives back the directory of the module's go.mod
func moduleRoot(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Dir(strings.TrimSpace(string(out)))
}

// docsOnly are fields no code acts on that the docs read, each with where, so the docs tests keep them true
var docsOnly = map[string]string{
	"Feature.Category": "groups docs/cloud-features, which cmd/setdrift's cloudfeatures_docs_test.go checks against it",
}

// check that every field the capability yaml sets is read by code outside the yaml's own checks, so a setting nothing acts on, like Premium SSD v2's attach note before it was printed, fails here
func TestNoDeadYAMLFields(t *testing.T) {
	if testing.Short() {
		t.Skip("type-checks the whole module")
	}
	reads := fieldReads(t)
	fields := yamlFields()
	var dead []string
	for f := range fields {
		_, docs := docsOnly[f]
		switch {
		case docs && reads[f]:
			t.Errorf("%s is read by code now, so take it out of docsOnly", f)
		case !docs && !reads[f]:
			dead = append(dead, f)
		}
	}
	sort.Strings(dead)
	if len(dead) > 0 {
		t.Errorf("fields the capability yaml sets that no code reads, outside the yaml's checks. Read each where it acts, or take it out of the struct and the yaml:\n%s", strings.Join(dead, "\n"))
	}
	// checking the walk itself, a field known read is found and a known yaml field is listed
	if !reads["StorageTier.Attach"] || !fields["StorageTier.Needs"] {
		t.Errorf("the walk missed StorageTier.Attach or StorageTier.Needs")
	}
}

// check that MaxIOPSAt holds the baseline at any size, like Premium SSD v2's 3,000, or held to MaxIOPSPerGi below it where BaseIOPSByGi says, like Hyperdisk Balanced's 2,000 and 2,500 at 4 and 5 GiB
func TestMaxIOPSAtBaseline(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	perf := func(d, value string) *Performance {
		for _, p := range m.Platforms {
			for _, st := range p.Translate.Storage {
				if string(p.Distribution) == d && slices.Contains(st.Values, value) {
					return st.Performance
				}
			}
		}
		t.Fatalf("no %s %s", d, value)
		return nil
	}
	for _, c := range []struct {
		pf   *Performance
		gi   int
		want int
	}{
		{perf("gke", "hyperdisk-balanced"), 4, 2000}, {perf("gke", "hyperdisk-balanced"), 5, 2500}, {perf("gke", "hyperdisk-balanced"), 6, 3000}, {perf("gke", "hyperdisk-balanced"), 400, 160000},
		{perf("aks", "PremiumV2_LRS"), 1, 3000}, {perf("eks", "gp3"), 1, 3000}, {perf("eks", "gp3"), 100, 50000},
	} {
		if got := c.pf.MaxIOPSAt(c.gi); got != c.want {
			t.Errorf("%+v at %d GiB: %d, want %d", c.pf, c.gi, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

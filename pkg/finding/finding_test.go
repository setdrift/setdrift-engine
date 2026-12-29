// checks every finding code the code can write has a class here, so a new code can't stay in the snapshot unseen by default
// the codes are read from the source with go/ast, the way they're passed to resource.NewFinding, AddFinding, Result.warn and Finding literals

package finding

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// builders are the functions that take a finding code, by name, and the place of the code among their arguments
var builders = map[string]int{"NewFinding": 1, "AddFinding": 1, "warn": 0}

// sourceCodes reads every non-test Go file under the module and gives back each finding code it writes, with where
// a code given as a parameter of the function around it is followed to every call of that function, one level at a time
func sourceCodes(t *testing.T) map[string]string {
	t.Helper()
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	type file struct {
		pkg string
		f   *ast.File
	}
	var files []file
	// walking the module for its non-test Go files, generated protobuf and test data aside
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// checking if its a folder to skip, test data and hidden folders are
		if d.IsDir() {
			if n := d.Name(); n == "testdata" || (strings.HasPrefix(n, ".") && n != "." && n != "..") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || strings.HasSuffix(p, ".pb.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return err
		}
		files = append(files, file{pkg: filepath.Dir(p), f: f})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// the string constants of each package by name, and of all packages by package name and name for pkg.Name
	consts := map[string]map[string]string{}
	byPkgName := map[string]string{}
	for _, fl := range files {
		if consts[fl.pkg] == nil {
			consts[fl.pkg] = map[string]string{}
		}
		// going through the file's const declarations for the ones with a string value
		for _, d := range fl.f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, s := range g.Specs {
				vs := s.(*ast.ValueSpec)
				for i, n := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						v, _ := strconv.Unquote(lit.Value)
						consts[fl.pkg][n.Name] = v
						byPkgName[fl.f.Name.Name+"."+n.Name] = v
					}
				}
			}
		}
	}
	codes := map[string]string{}
	// want is each function that takes a code, by name, and the place of the code among its arguments
	want := map[string]int{}
	for k, v := range builders {
		want[k] = v
	}
	var unresolved []string
	// resolve gives back the code an argument names, or follows a parameter of the function around it
	resolve := func(pkg string, fn *ast.FuncDecl, e ast.Expr, where string) {
		switch x := e.(type) {
		case *ast.BasicLit:
			v, _ := strconv.Unquote(x.Value)
			codes[v] = where
			return
		case *ast.Ident:
			if v, ok := consts[pkg][x.Name]; ok {
				codes[v] = where
				return
			}
			// checking if its a parameter of the function around it, if so every call of that function is read for it
			if fn != nil && fn.Type.Params != nil {
				i := 0
				for _, f := range fn.Type.Params.List {
					for _, n := range f.Names {
						if n.Name == x.Name {
							if _, seen := want[fn.Name.Name]; !seen {
								want[fn.Name.Name] = i
							}
							return
						}
						i++
					}
				}
			}
		case *ast.SelectorExpr:
			if p, ok := x.X.(*ast.Ident); ok {
				if v, ok := byPkgName[p.Name+"."+x.Sel.Name]; ok {
					codes[v] = where
					return
				}
			}
		}
		unresolved = append(unresolved, where)
	}
	// reading the calls and Finding literals until no new function that takes a code turns up
	for {
		before := len(want)
		for _, fl := range files {
			for _, d := range fl.f.Decls {
				fn, _ := d.(*ast.FuncDecl)
				ast.Inspect(d, func(n ast.Node) bool {
					where := ""
					switch x := n.(type) {
					case *ast.CallExpr:
						name := ""
						switch f := x.Fun.(type) {
						case *ast.Ident:
							name = f.Name
						case *ast.SelectorExpr:
							name = f.Sel.Name
						}
						i, ok := want[name]
						if !ok || i >= len(x.Args) {
							return true
						}
						where = fset.Position(x.Pos()).String()
						resolve(fl.pkg, fn, x.Args[i], where)
					case *ast.CompositeLit:
						sel, ok := x.Type.(*ast.SelectorExpr)
						if !ok || sel.Sel.Name != "Finding" {
							return true
						}
						for _, el := range x.Elts {
							kv, ok := el.(*ast.KeyValueExpr)
							if k, _ := kv.Key.(*ast.Ident); ok && k != nil && k.Name == "Code" {
								resolve(fl.pkg, fn, kv.Value, fset.Position(kv.Pos()).String())
							}
						}
					}
					return true
				})
			}
		}
		if len(want) == before {
			break
		}
	}
	// checking if some code couldnt be read, a variable that isnt a parameter, if so the test cant vouch for it
	slices.Sort(unresolved)
	if unresolved = slices.Compact(unresolved); len(unresolved) > 0 {
		t.Errorf("a finding code that isn't a constant, a string or a parameter, so this test can't read it; name it with a constant:\n%s", strings.Join(unresolved, "\n"))
	}
	return codes
}

// TestEveryCodeHasAClass fails on a finding code the code writes that has no class here, and on a class for a code nothing writes
func TestEveryCodeHasAClass(t *testing.T) {
	found := sourceCodes(t)
	// checking the test found the codes at all, a broken walk would pass everything
	if len(found) < 40 {
		t.Fatalf("found only %d finding codes in the source, the walk is likely broken", len(found))
	}
	// going through each code in the source, each must have a class
	for code, where := range found {
		if _, ok := kinds[code]; !ok {
			t.Errorf("%s (%s) has no class in kinds: add it as Incomplete, Warning, Elsewhere with where it shows, or Quiet with why", code, where)
		}
	}
	// going through each class, each must be for a code the source writes
	for code := range kinds {
		if _, ok := found[code]; !ok {
			t.Errorf("kinds has %s, which nothing writes: remove it", code)
		}
	}
}

// TestQuietAndElsewhereSayWhy fails on a Quiet code without a reason, or an Elsewhere code that doesn't say where it shows
func TestQuietAndElsewhereSayWhy(t *testing.T) {
	for code, k := range kinds {
		switch k.Class {
		case Quiet, Elsewhere:
			if strings.TrimSpace(k.Why) == "" {
				t.Errorf("%s is %v with no reason", code, k.Class)
			}
		case Incomplete, Warning:
		default:
			t.Errorf("%s has no class", code)
		}
	}
}

// TestUnknownIsShown checks a code with no class is shown as a warning, so one added without a class still reaches the terminal
func TestUnknownIsShown(t *testing.T) {
	if got := Of("SOMETHING_NEW").Class; got != Warning {
		t.Fatalf("Of(unknown) = %v, want Warning", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

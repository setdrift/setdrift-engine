// checks export calls SkipUnbuildable on a cluster's snapshot before it writes the export, the chaos hunt's CH-1
// without the call an object with a key like "9" reaches a kustomization and the whole kustomize build fails, and no test reading a directory would see it, --from-dir refuses such keys itself

package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// check that exportOptions.run calls emitter.SkipUnbuildable(snap), and before emitter.Emit
func TestExportSkipsUnbuildable(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "export.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var skip, emit token.Pos
	// going through export.go's functions for run on exportOptions
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "run" || fn.Recv == nil || len(fn.Recv.List) != 1 {
			continue
		}
		if star, ok := fn.Recv.List[0].Type.(*ast.StarExpr); !ok || star.X.(*ast.Ident).Name != "exportOptions" {
			continue
		}
		// noting where emitter.SkipUnbuildable(snap) and emitter.Emit are called
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "emitter" {
				return true
			}
			switch sel.Sel.Name {
			case "SkipUnbuildable":
				if len(call.Args) == 1 {
					if a, ok := call.Args[0].(*ast.Ident); ok && a.Name == "snap" {
						skip = call.Pos()
					}
				}
			case "Emit":
				emit = call.Pos()
			}
			return true
		})
	}
	if !skip.IsValid() {
		t.Fatal("exportOptions.run doesn't call emitter.SkipUnbuildable(snap), so a cluster's object with a key kustomize reads as a number would fail the build")
	}
	if !emit.IsValid() || skip > emit {
		t.Errorf("emitter.SkipUnbuildable at %s isn't before emitter.Emit at %s", fset.Position(skip), fset.Position(emit))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// Package rawerr finds where a Go file prints or logs an error as it is, err or err.Error(), for the tests of the binaries' main packages
// an error there can hold what an API server, a webhook or the network sent, so a main prints it through redact.Scrub or errclass.Replace, and a test keeps it that way
package rawerr

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
)

// printers are the calls that print or log what theyre given, a logger's levels, fmt's prints and a file write
var printers = map[string]bool{"Error": true, "Warn": true, "Info": true, "Debug": true, "Println": true, "Printf": true, "Print": true,
	"Fprintln": true, "Fprintf": true, "Fprint": true, "WriteFile": true}

// Find takes a Go file and gives back each place it passes an error as it is to one of the printers, as file:line and the argument
// an error is an identifier named err or ending in Err, or a .err or .Err field, given alone, as its Error() or converted to bytes
func Find(path string) ([]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return nil, err
	}
	var out []string
	// going through every call in the file for a printer given an error
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || !printers[sel.Sel.Name] {
			return true
		}
		for _, a := range call.Args {
			// invoking raw to tell, its defined below
			if raw(a) {
				out = append(out, fmt.Sprintf("%s: %s(... %s ...)", fset.Position(a.Pos()), sel.Sel.Name, expr(a)))
			}
		}
		return true
	})
	return out, nil
}

// raw tells if an argument is an error as it is, the error, its Error() or []byte of either
func raw(e ast.Expr) bool {
	switch v := e.(type) {
	case *ast.Ident:
		return errName(v.Name)
	case *ast.SelectorExpr:
		return errName(v.Sel.Name)
	case *ast.CallExpr:
		// checking if its x.Error(), or a conversion like []byte(x)
		if sel, ok := v.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Error" && len(v.Args) == 0 {
			return raw(sel.X)
		}
		if _, ok := v.Fun.(*ast.ArrayType); ok && len(v.Args) == 1 {
			return raw(v.Args[0])
		}
	}
	return false
}

// errName tells if a name reads as an error's, err, firstErr, e.Err
func errName(n string) bool {
	return n == "err" || n == "Err" || strings.HasSuffix(n, "Err")
}

// expr gives back a short form of an argument for the message
func expr(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.SelectorExpr:
		return expr(v.X) + "." + v.Sel.Name
	case *ast.CallExpr:
		return expr(v.Fun) + "(...)"
	}
	return "an error"
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

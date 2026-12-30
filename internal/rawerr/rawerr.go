// Package rawerr finds where Go code turns an error into text as it is, for a test that keeps the binaries and the in-cluster agent's packages from printing, logging or writing one
// an error there can hold what an API server, a webhook or the network sent, so the code puts it through redact.Scrub, redact.ErrorText or errclass.Replace, which take an error, and a test keeps it that way
// it reads the code with go/types, so an error is told by its type, any type with an Error() string method, at any depth of an expression, never by its name
package rawerr

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// Finding is one place code turns an error into text as it is
type Finding struct {
	// the file, from the module's root, and the line
	File string
	Line int
	// the function its in, Type.Method for a method, empty at a file's top level
	Func string
	// what was found, like "err.Error()" or "an error given to fmt.Println as any"
	What string
}

// String gives the finding as file:line (func): what
func (f Finding) String() string {
	return fmt.Sprintf("%s:%d (%s): %s", f.File, f.Line, f.Func, f.What)
}

// sinkPkgs are the logging packages whose functions take an error to print it, a parameter of type error there is a print, not a wrap
// anywhere else an error given as an error is the callee's to handle, and its code is checked in turn when its in what Check reads
var sinkPkgs = map[string]bool{"log": true, "log/slog": true, "k8s.io/klog/v2": true, "github.com/go-logr/logr": true}

// listed is what go list says of a package
type listed struct {
	ImportPath, Dir, Export string
	GoFiles                 []string
	DepOnly                 bool
}

// Check takes the module's root and go list patterns, like ./cmd/..., and gives back each place the packages' non-test files turn an error into text as it is
// an error is turned into text when its Error() is called outside an Error method, or its given where a non-error type is wanted, any in fmt.Println, slog.Any or panic, an element of a []any, or a value assigned to an any
// and when its given to a logging package's function or method, like klog.ErrorS or logr's Error, even as an error
// fmt.Errorf is the one call it may be given to as any, with %w alone, since it gives back an error that wraps it, %v or %s would put its text in the new error's own
func Check(root string, patterns ...string) ([]Finding, error) {
	args := append([]string{"list", "-export", "-deps", "-json=ImportPath,Dir,Export,GoFiles,DepOnly"}, patterns...)
	cmd := exec.Command("go", args...)
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w: %s", err, stderr.String())
	}
	exports := map[string]string{}
	var targets []listed
	dec := json.NewDecoder(bytes.NewReader(out))
	// going through each package go list gave, a dependency's export data is kept for the importer and each package the patterns name is checked
	for {
		var p listed
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		exports[p.ImportPath] = p.Export
		if !p.DepOnly {
			targets = append(targets, p)
		}
	}
	fset := token.NewFileSet()
	imp := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		f, ok := exports[path]
		if !ok || f == "" {
			return nil, fmt.Errorf("no export data for %s", path)
		}
		return os.Open(f)
	})
	var found []Finding
	// going through each package, type checking its non-test files and walking them
	for _, p := range targets {
		var files []*ast.File
		for _, name := range p.GoFiles {
			f, err := parser.ParseFile(fset, filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
			if err != nil {
				return nil, err
			}
			files = append(files, f)
		}
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
		conf := types.Config{Importer: imp}
		if _, err := conf.Check(p.ImportPath, fset, files, info); err != nil {
			return nil, fmt.Errorf("type checking %s: %w", p.ImportPath, err)
		}
		for _, f := range files {
			c := &checker{fset: fset, info: info, root: root}
			c.file(f)
			found = append(found, c.found...)
		}
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].File != found[j].File {
			return found[i].File < found[j].File
		}
		return found[i].Line < found[j].Line
	})
	return found, nil
}

// errIface is the error interface
var errIface = types.Universe.Lookup("error").Type().Underlying().(*types.Interface)

// isErr tells if a type is an error, has an Error() string method
func isErr(t types.Type) bool {
	if t == nil {
		return false
	}
	if b, ok := t.(*types.Basic); ok && b.Kind() == types.UntypedNil {
		return false
	}
	return types.Implements(t, errIface)
}

// checker walks one file
type checker struct {
	fset  *token.FileSet
	info  *types.Info
	root  string
	fn    string
	inErr bool
	found []Finding
}

// file walks each declaration, naming the function each finding is in
func (c *checker) file(f *ast.File) {
	for _, d := range f.Decls {
		c.fn, c.inErr = "", false
		if fd, ok := d.(*ast.FuncDecl); ok {
			c.fn = fd.Name.Name
			// checking if its a method, if so its Type.Method, and an Error method is the error's own text, so its skipped
			if fd.Recv != nil && len(fd.Recv.List) == 1 {
				c.fn = recvName(fd.Recv.List[0].Type) + "." + c.fn
				c.inErr = fd.Name.Name == "Error"
			}
		}
		if c.inErr {
			continue
		}
		ast.Inspect(d, c.node)
	}
}

// recvName gives a method's receiver type's name
func recvName(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.StarExpr:
		return recvName(v.X)
	case *ast.IndexExpr:
		return recvName(v.X)
	case *ast.IndexListExpr:
		return recvName(v.X)
	case *ast.Ident:
		return v.Name
	}
	return "?"
}

// add records a finding at pos
func (c *checker) add(pos token.Pos, what string) {
	p := c.fset.Position(pos)
	rel, err := filepath.Rel(c.root, p.Filename)
	if err != nil {
		rel = p.Filename
	}
	c.found = append(c.found, Finding{File: filepath.ToSlash(rel), Line: p.Line, Func: c.fn, What: what})
}

// node checks one node, a call, a composite literal or an assignment
func (c *checker) node(n ast.Node) bool {
	switch v := n.(type) {
	case *ast.CallExpr:
		c.call(v)
	case *ast.CompositeLit:
		c.composite(v)
	case *ast.AssignStmt:
		// checking each value assigned to a non-error interface, like var x any = err
		if len(v.Lhs) == len(v.Rhs) {
			for i, r := range v.Rhs {
				c.into(c.info.TypeOf(v.Lhs[i]), r, "assigned")
			}
		}
	case *ast.ValueSpec:
		if v.Type != nil {
			for _, r := range v.Values {
				c.into(c.info.TypeOf(v.Type), r, "assigned")
			}
		}
	}
	return true
}

// into records e when its an error put where a non-error interface is wanted, so its text is what the value later prints
func (c *checker) into(want types.Type, e ast.Expr, how string) {
	if want == nil || isErr(want) || !types.IsInterface(want) {
		return
	}
	if isErr(c.info.TypeOf(e)) {
		c.add(e.Pos(), "an error "+how+" as "+want.String())
	}
}

// call checks a call, one to Error() on an error, and each argument given where its callee wants a non-error type
func (c *checker) call(call *ast.CallExpr) {
	tv := c.info.Types[call.Fun]
	// checking if its a conversion, like any(err), if so its the same as an assignment
	if tv.IsType() {
		if len(call.Args) == 1 {
			c.into(tv.Type, call.Args[0], "converted")
		}
		return
	}
	// checking if its a builtin, panic or print, if so an error given to it prints its text
	if tv.IsBuiltin() {
		if id, ok := ast.Unparen(call.Fun).(*ast.Ident); ok && (id.Name == "panic" || id.Name == "print" || id.Name == "println") {
			for _, a := range call.Args {
				if isErr(c.info.TypeOf(a)) {
					c.add(a.Pos(), "an error given to "+id.Name)
				}
			}
		}
		return
	}
	var callee types.Object
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.SelectorExpr:
		callee = c.info.Uses[f.Sel]
		// checking if its x.Error() on an error, the call that turns one into text
		if f.Sel.Name == "Error" && len(call.Args) == 0 && isErr(c.info.TypeOf(f.X)) {
			c.add(call.Pos(), "Error() of an error")
			return
		}
	case *ast.Ident:
		callee = c.info.Uses[f]
	}
	sig, ok := tv.Type.Underlying().(*types.Signature)
	if !ok {
		return
	}
	name := "a function"
	sink := false
	if fn, ok := callee.(*types.Func); ok && fn.Pkg() != nil {
		name = fn.Pkg().Path() + "." + fn.Name()
		sink = sinkPkgs[fn.Pkg().Path()]
		// checking if its fmt.Errorf, if so an error given to it stays an error only with %w, invoking errorfVerbs, its defined below
		if name == "fmt.Errorf" {
			verbs := c.errorfVerbs(call)
			for i, a := range call.Args[1:] {
				if isErr(c.info.TypeOf(a)) && (i >= len(verbs) || verbs[i] != 'w') {
					c.add(a.Pos(), "an error put in fmt.Errorf's text, not wrapped with %w")
				}
			}
			return
		}
	}
	params := sig.Params()
	// going through each argument with the parameter it fills
	for i, a := range call.Args {
		var pt types.Type
		switch {
		case sig.Variadic() && i >= params.Len()-1:
			pt = params.At(params.Len() - 1).Type()
			// checking if its spread with ..., if not the argument fills one element
			if !call.Ellipsis.IsValid() {
				pt = pt.(*types.Slice).Elem()
			}
		case i < params.Len():
			pt = params.At(i).Type()
		default:
			continue
		}
		if !isErr(c.info.TypeOf(a)) {
			continue
		}
		// checking if a logging package takes it, even as an error, or a non-error type takes it, like any
		if sink {
			c.add(a.Pos(), "an error given to "+name)
		} else if !isErr(pt) {
			c.add(a.Pos(), "an error given to "+name+" as "+pt.String())
		}
	}
}

// errorfVerbs gives the verb each argument after the format fills in a call of fmt.Errorf, nil when the format isnt a constant or picks arguments by index, so every error given is found
func (c *checker) errorfVerbs(call *ast.CallExpr) []rune {
	if len(call.Args) == 0 {
		return nil
	}
	tv := c.info.Types[call.Args[0]]
	if tv.Value == nil || tv.Value.Kind() != constant.String {
		return nil
	}
	f := []rune(constant.StringVal(tv.Value))
	var verbs []rune
	// going through the format, each % then its flags, width and precision, then the verb
	for i := 0; i < len(f); i++ {
		if f[i] != '%' {
			continue
		}
		i++
		for i < len(f) && strings.ContainsRune("+-# 0123456789.*[]", f[i]) {
			switch f[i] {
			case '[':
				return nil
			case '*':
				verbs = append(verbs, '*')
			}
			i++
		}
		if i < len(f) && f[i] != '%' {
			verbs = append(verbs, f[i])
		}
	}
	return verbs
}

// composite checks each element of a composite literal put where a non-error interface is wanted, like map[string]any{"error": err}
func (c *checker) composite(lit *ast.CompositeLit) {
	t := c.info.TypeOf(lit)
	if t == nil {
		return
	}
	switch u := t.Underlying().(type) {
	case *types.Map:
		for _, e := range lit.Elts {
			if kv, ok := e.(*ast.KeyValueExpr); ok {
				c.into(u.Key(), kv.Key, "put in a map")
				c.into(u.Elem(), kv.Value, "put in a map")
			}
		}
	case *types.Slice, *types.Array:
		elem := u.(interface{ Elem() types.Type }).Elem()
		for _, e := range lit.Elts {
			if kv, ok := e.(*ast.KeyValueExpr); ok {
				e = kv.Value
			}
			c.into(elem, e, "put in a list")
		}
	case *types.Struct:
		for i, e := range lit.Elts {
			if kv, ok := e.(*ast.KeyValueExpr); ok {
				if id, ok := kv.Key.(*ast.Ident); ok {
					if obj := c.info.Uses[id]; obj != nil {
						c.into(obj.Type(), kv.Value, "put in a field")
					}
				}
			} else if i < u.NumFields() {
				c.into(u.Field(i).Type(), e, "put in a field")
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

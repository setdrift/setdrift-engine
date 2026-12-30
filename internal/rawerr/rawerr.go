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
// an error is turned into text when its Error method is called or taken as a value outside an error type's own Error method, or when it, or a value holding one, like a struct, a slice, a map or a pointer, goes where a non-error interface is wanted
// that is an argument, a type parameter's included, as in fmt.Println, slog.Any, panic or a generic func[T any], an element of a composite literal, an assignment, a tuple's included, a return into an any result, or a send on a chan any
// and when its given to a logging package's function or method, like klog.ErrorS or logr's Error, even as an error, or such a function is taken as a value
// fmt.Errorf is the one call it may be given to as any, with %w alone, since it gives back an error that wraps it, %v or %s would put its text in the new error's own, and the errors package only reads what its given
// a value holding an error is found at every one of those places too, fmt.Errorf and the logging packages included, as fmt prints what it holds, even for %w, and in an interface with methods when fmt would print the error's text
// a variable errors.As fills is taken to hold an error, whatever its interface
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
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Uses: map[*ast.Ident]types.Object{}, Defs: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
		conf := types.Config{Importer: imp}
		if _, err := conf.Check(p.ImportPath, fset, files, info); err != nil {
			return nil, fmt.Errorf("type checking %s: %w", p.ImportPath, err)
		}
		for _, f := range files {
			c := &checker{fset: fset, info: info, root: root, funs: map[ast.Expr]bool{}, asTargets: map[types.Object]bool{}}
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

// holds tells if a type is an error or holds one, in a field, an element, a key or behind a pointer, so printing it prints the error's text
func holds(t types.Type, seen map[types.Type]bool) bool {
	if t == nil || seen[t] {
		return false
	}
	if isErr(t) {
		return true
	}
	seen[t] = true
	switch u := t.Underlying().(type) {
	case *types.Pointer:
		return holds(u.Elem(), seen)
	case *types.Slice:
		return holds(u.Elem(), seen)
	case *types.Array:
		return holds(u.Elem(), seen)
	case *types.Chan:
		return holds(u.Elem(), seen)
	case *types.Map:
		return holds(u.Key(), seen) || holds(u.Elem(), seen)
	case *types.Struct:
		for i := range u.NumFields() {
			if holds(u.Field(i).Type(), seen) {
				return true
			}
		}
	}
	return false
}

// checker walks one file
type checker struct {
	fset *token.FileSet
	info *types.Info
	root string
	fn   string
	// the funcs being walked, the innermost last, for a return's result types
	sigs []*types.Signature
	// the exprs that are a call's func, so a method or a logging function taken as a value is told from one called
	funs map[ast.Expr]bool
	// the variables errors.As fills, which hold an error whatever their type
	asTargets map[types.Object]bool
	found     []Finding
}

// file walks each declaration, naming the function each finding is in
func (c *checker) file(f *ast.File) {
	for _, d := range f.Decls {
		c.fn, c.sigs = "", nil
		if fd, ok := d.(*ast.FuncDecl); ok {
			c.fn = fd.Name.Name
			if fd.Recv != nil && len(fd.Recv.List) == 1 {
				c.fn = recvName(fd.Recv.List[0].Type) + "." + c.fn
			}
			// invoking ownError, an error type's own Error method is its text, so its skipped, its defined below
			if c.ownError(fd) {
				continue
			}
		}
		var stack []ast.Node
		ast.Inspect(d, func(n ast.Node) bool {
			// checking if a node ended, if so its taken off, with its func's signature when its a func
			if n == nil {
				top := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				switch top.(type) {
				case *ast.FuncDecl, *ast.FuncLit:
					c.sigs = c.sigs[:len(c.sigs)-1]
				}
				return true
			}
			stack = append(stack, n)
			// checking if its a func, a declaration or a literal, if so its signature is the one a return inside fills, invoking funcSig, its defined below
			switch n.(type) {
			case *ast.FuncDecl, *ast.FuncLit:
				c.sigs = append(c.sigs, c.funcSig(n))
			}
			return c.node(n)
		})
	}
}

// funcSig gives the signature of a func, from its declaration's name or its literal's type, nil when theres none
func (c *checker) funcSig(n ast.Node) *types.Signature {
	var t types.Type
	switch f := n.(type) {
	case *ast.FuncDecl:
		if obj := c.info.Defs[f.Name]; obj != nil {
			t = obj.Type()
		}
	case *ast.FuncLit:
		t = c.info.TypeOf(f)
	}
	sig, _ := t.(*types.Signature)
	return sig
}

// ownError tells if a declaration is an error type's own Error() string method, whose body is the error's text, a method of that name with another signature, like a logger's Error(msg, err), isnt one
func (c *checker) ownError(fd *ast.FuncDecl) bool {
	if fd.Recv == nil || fd.Name.Name != "Error" {
		return false
	}
	fn, ok := c.info.Defs[fd.Name].(*types.Func)
	if !ok {
		return false
	}
	sig := fn.Type().(*types.Signature)
	return sig.Params().Len() == 0 && sig.Results().Len() == 1 && types.Identical(sig.Results().At(0).Type(), types.Typ[types.String])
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

// errLike tells if an expression is an error, by its type or as a variable errors.As fills
func (c *checker) errLike(e ast.Expr) bool {
	if id, ok := ast.Unparen(e).(*ast.Ident); ok && c.asTargets[c.info.Uses[id]] {
		return true
	}
	return isErr(c.info.TypeOf(e))
}

// lands tells if e, put where want is wanted, could end up printed as an error's text, invoking landsType, its defined below
func (c *checker) lands(want types.Type, e ast.Expr) bool {
	return c.errLike(e) && wantsText(want) || c.landsType(want, c.info.TypeOf(e))
}

// wantsText tells if want is an interface but error, where a value put in keeps its dynamic type, so fmt and the loggers print what it holds
func wantsText(want types.Type) bool {
	return want != nil && !isErr(want) && types.IsInterface(want)
}

// landsType tells if a value of type t, put where want is wanted, could end up printed as an error's text
// an error does in any interface but error, and so does a value holding one, a struct, a slice, a map or a pointer, in an interface with no methods, like any or a type parameter's, where fmt and the loggers print it
// in an interface with methods, like io.Reader or coded, fmt still prints the dynamic value whatever interface carried it, so a holder counts there too when fmt would print the error's text, by shown
func (c *checker) landsType(want, t types.Type) bool {
	if !wantsText(want) || !holds(t, map[types.Type]bool{}) {
		return false
	}
	iface, ok := want.Underlying().(*types.Interface)
	return !ok || iface.NumMethods() == 0 || shown(t, false, map[types.Type]bool{})
}

// shown tells if fmt printing a value of type t prints the text of an error it holds
// fmt calls Error on an error it reaches through exported fields, elements, keys and pointers, and prints an error of a type that isnt a pointer field by field even unexported, like x509.HostnameError
// an error behind an unexported field of type error, or a pointer, fmt prints as the address it points to, like an http.Transport's or a reader's own err field, so it isnt counted
func shown(t types.Type, unexported bool, seen map[types.Type]bool) bool {
	if t == nil || seen[t] {
		return false
	}
	if isErr(t) {
		_, ptr := t.Underlying().(*types.Pointer)
		return !unexported || !ptr && !types.IsInterface(t)
	}
	seen[t] = true
	switch u := t.Underlying().(type) {
	case *types.Pointer:
		return shown(u.Elem(), unexported, seen)
	case *types.Slice:
		return shown(u.Elem(), unexported, seen)
	case *types.Array:
		return shown(u.Elem(), unexported, seen)
	case *types.Chan:
		return shown(u.Elem(), unexported, seen)
	case *types.Map:
		return shown(u.Key(), unexported, seen) || shown(u.Elem(), unexported, seen)
	case *types.Struct:
		for i := range u.NumFields() {
			if shown(u.Field(i).Type(), unexported || !u.Field(i).Exported(), seen) {
				return true
			}
		}
	}
	return false
}

// printsHeld tells if an argument given to a printing call prints an error's text, an error itself or a value holding one
func (c *checker) printsHeld(a ast.Expr) bool {
	return c.errLike(a) || holds(c.info.TypeOf(a), map[types.Type]bool{})
}

// node checks one node, a call, a selector, a composite literal, an assignment, a return or a send
func (c *checker) node(n ast.Node) bool {
	switch v := n.(type) {
	case *ast.CallExpr:
		c.call(v)
	case *ast.SelectorExpr:
		c.selector(v)
	case *ast.Ident:
		c.sinkValue(v, v)
	case *ast.CompositeLit:
		c.composite(v)
	case *ast.AssignStmt:
		c.assign(v.Lhs, v.Rhs)
	case *ast.ValueSpec:
		if v.Type != nil {
			lhs := make([]ast.Expr, len(v.Names))
			for i := range v.Names {
				lhs[i] = v.Type
			}
			c.assign(lhs, v.Values)
		}
	case *ast.ReturnStmt:
		// checking each value returned into a non-error interface result, like func() any { return err }
		if len(c.sigs) > 0 && c.sigs[len(c.sigs)-1] != nil {
			res := c.sigs[len(c.sigs)-1].Results()
			if len(v.Results) == res.Len() {
				for i, r := range v.Results {
					c.into(res.At(i).Type(), r, "returned")
				}
			}
		}
	case *ast.SendStmt:
		// checking a value sent on a chan of a non-error interface, like chan any
		if ch, ok := c.info.TypeOf(v.Chan).Underlying().(*types.Chan); ok {
			c.into(ch.Elem(), v.Value, "sent")
		}
	}
	return true
}

// assign checks each value assigned to a non-error interface, like var x any = err, or x, _ = two() into an any
func (c *checker) assign(lhs, rhs []ast.Expr) {
	// checking if its one call giving several values, if so each value's type goes to its place
	if len(rhs) == 1 && len(lhs) > 1 {
		tuple, ok := c.info.TypeOf(rhs[0]).(*types.Tuple)
		if !ok {
			return
		}
		for i := range min(tuple.Len(), len(lhs)) {
			want := c.info.TypeOf(lhs[i])
			if want == nil {
				continue
			}
			if c.landsType(want, tuple.At(i).Type()) {
				c.add(rhs[0].Pos(), "an error assigned as "+want.String())
			}
		}
		return
	}
	if len(lhs) == len(rhs) {
		for i, r := range rhs {
			c.into(c.info.TypeOf(lhs[i]), r, "assigned")
		}
	}
}

// into records e when its an error, or holds one, put where a non-error interface is wanted, so its text is what the value later prints
func (c *checker) into(want types.Type, e ast.Expr, how string) {
	if c.lands(want, e) {
		c.add(e.Pos(), "an error "+how+" as "+want.String())
	}
}

// selector checks a selector, the Error method of an error called, taken as a value, err.Error, or as an expression, error.Error, and a logging function taken as a value
func (c *checker) selector(sel *ast.SelectorExpr) {
	if s := c.info.Selections[sel]; s != nil && s.Obj().Name() == "Error" && isErr(s.Recv()) {
		c.add(sel.Pos(), "Error() of an error")
		return
	}
	c.sinkValue(sel.Sel, sel)
}

// sinkValue records a logging package's function or method taken as a value, like lf := klog.ErrorS, as what it then prints isnt checked
func (c *checker) sinkValue(id *ast.Ident, e ast.Expr) {
	if c.funs[e] {
		return
	}
	if fn, ok := c.info.Uses[id].(*types.Func); ok && fn.Pkg() != nil && sinkPkgs[fn.Pkg().Path()] {
		// a method of a logging type called through its selector is a call, its selector is marked as the call's func
		c.add(e.Pos(), "a logging function taken as a value")
	}
}

// call checks each argument given where its callee wants a non-error interface, or to a logging package
func (c *checker) call(call *ast.CallExpr) {
	fun := ast.Unparen(call.Fun)
	c.funs[fun] = true
	if sel, ok := fun.(*ast.SelectorExpr); ok {
		c.funs[sel.Sel] = true
	}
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
		if id, ok := fun.(*ast.Ident); ok && (id.Name == "panic" || id.Name == "print" || id.Name == "println") {
			for _, a := range call.Args {
				if c.printsHeld(a) {
					c.add(a.Pos(), "an error given to "+id.Name)
				}
			}
		}
		return
	}
	var callee types.Object
	switch f := fun.(type) {
	case *ast.SelectorExpr:
		callee = c.info.Uses[f.Sel]
	case *ast.Ident:
		callee = c.info.Uses[f]
	case *ast.IndexExpr:
		// a generic func given its type arguments, show[error](err)
		if id, ok := ast.Unparen(f.X).(*ast.Ident); ok {
			callee = c.info.Uses[id]
		}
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
				switch {
				case c.errLike(a) && (i >= len(verbs) || verbs[i] != 'w'):
					c.add(a.Pos(), "an error put in fmt.Errorf's text, not wrapped with %w")
				case !c.errLike(a) && holds(c.info.TypeOf(a), map[types.Type]bool{}):
					// a value holding an error isnt one, so even %w prints it, as %!w(...) with the error's text in it
					c.add(a.Pos(), "a value holding an error put in fmt.Errorf's text")
				}
			}
			return
		}
		// checking if its the errors package, which only reads what its given, like errors.As filling a variable, if so that variable holds an error from here on
		if fn.Pkg().Path() == "errors" {
			if fn.Name() == "As" && len(call.Args) == 2 {
				if u, ok := ast.Unparen(call.Args[1]).(*ast.UnaryExpr); ok && u.Op == token.AND {
					if id, ok := ast.Unparen(u.X).(*ast.Ident); ok {
						c.asTargets[c.info.Uses[id]] = true
					}
				}
			}
			return
		}
		// a generic func's own signature, so an error given for a type parameter, func[T any](v T), is one given as any
		if gs, ok := fn.Origin().Type().(*types.Signature); ok {
			sig = gs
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
				pt = pt.Underlying().(*types.Slice).Elem()
			}
		case i < params.Len():
			pt = params.At(i).Type()
		default:
			continue
		}
		// checking if a logging package takes it, even as an error, or a non-error interface takes it, like any or a type parameter, invoking lands, its defined above
		if sink && c.printsHeld(a) {
			c.add(a.Pos(), "an error given to "+name)
		} else if !sink && c.lands(pt, a) {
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

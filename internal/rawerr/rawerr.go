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
	"regexp"
	"slices"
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
// an error is turned into text when its Error method is called or taken as a value, but where an error type's own Error method that prints nothing puts it in its text, when text it carries beside Error is read, by rawText, or when it, or a value holding one, like a struct, a slice, a map or a pointer, goes where a non-error interface is wanted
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
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Implicits: map[ast.Node]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Defs: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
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
	if isErr(t) || rawTypes[named(t)] {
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
	// the nodes being walked, the innermost last
	stack []ast.Node
	// set in an error type's Error method that only builds its text, where what goes into the text is left
	composes bool
	found    []Finding
}

// file walks each declaration, naming the function each finding is in
func (c *checker) file(f *ast.File) {
	for _, d := range f.Decls {
		c.fn, c.sigs, c.composes, c.stack = "", nil, false, nil
		if fd, ok := d.(*ast.FuncDecl); ok {
			c.fn = fd.Name.Name
			if fd.Recv != nil && len(fd.Recv.List) == 1 {
				c.fn = recvName(fd.Recv.List[0].Type) + "." + c.fn
			}
			// invoking ownError and prints, an error type's own Error method that prints nothing only builds its text, theyre defined below
			c.composes = c.ownError(fd) && !c.prints(fd)
		}
		ast.Inspect(d, func(n ast.Node) bool {
			// checking if a node ended, if so its taken off, with its func's signature when its a func
			if n == nil {
				top := c.stack[len(c.stack)-1]
				c.stack = c.stack[:len(c.stack)-1]
				switch top.(type) {
				case *ast.FuncDecl, *ast.FuncLit:
					c.sigs = c.sigs[:len(c.sigs)-1]
				}
				return true
			}
			c.stack = append(c.stack, n)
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

// builds tells if a call only makes text of what its given, never printing or sending it: fmt's Sprint and Errorf, strings, strconv, the scrubbers, and writing to a strings.Builder or a bytes.Buffer
func (c *checker) builds(call *ast.CallExpr) bool {
	if c.info.Types[call.Fun].IsType() {
		return true
	}
	var id *ast.Ident
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.SelectorExpr:
		if s := c.info.Selections[f]; s != nil && isBuffer(s.Recv()) {
			return true
		}
		id = f.Sel
	case *ast.Ident:
		id = f
	default:
		return false
	}
	if b, ok := c.info.Uses[id].(*types.Builtin); ok {
		return b.Name() == "append" || b.Name() == "len"
	}
	fn, ok := c.info.Uses[id].(*types.Func)
	if !ok || fn.Pkg() == nil || fn.Signature().Recv() != nil {
		return false
	}
	switch p := fn.Pkg().Path(); p {
	case "fmt":
		if strings.HasPrefix(fn.Name(), "Fprint") {
			return len(call.Args) > 0 && isBuffer(c.info.TypeOf(call.Args[0]))
		}
		return strings.HasPrefix(fn.Name(), "Sprint") || strings.HasPrefix(fn.Name(), "Append") || fn.Name() == "Errorf"
	case "strings", "strconv":
		return true
	default:
		return p == module+"/pkg/redact" || p == module+"/internal/errclass"
	}
}

// module is the module's path, its own types' fields are SetDrift's to fill
const module = "setdrift.io/setdrift-engine"

// isBuffer tells if t is a strings.Builder or a bytes.Buffer, or a pointer to one
func isBuffer(t types.Type) bool {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	n := named(t)
	return n == "strings.Builder" || n == "bytes.Buffer"
}

// named gives a named type as path.Name, a pointer's element's, empty for any other
func named(t types.Type) string {
	if t == nil {
		return ""
	}
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := types.Unalias(t).(*types.Named)
	if !ok || n.Obj().Pkg() == nil {
		return ""
	}
	return n.Obj().Pkg().Path() + "." + n.Obj().Name()
}

// outputName is a method that writes, prints or logs what its given, by its name
var outputName = regexp.MustCompile(`^(?:Print|Write|Fatal|Panic|Log|Warn|Info|Debug|Error|Encode|Send)`)

// prints tells if a function's body prints, writes or logs anything, so nothing in it counts as only building text
func (c *checker) prints(fd *ast.FuncDecl) bool {
	found := false
	ast.Inspect(fd, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 || c.builds(call) {
			return true
		}
		var id *ast.Ident
		switch f := ast.Unparen(call.Fun).(type) {
		case *ast.SelectorExpr:
			id = f.Sel
		case *ast.Ident:
			id = f
		default:
			return true
		}
		switch o := c.info.Uses[id].(type) {
		case *types.Builtin:
			found = found || o.Name() == "print" || o.Name() == "println" || o.Name() == "panic"
		case *types.Func:
			found = found || o.Pkg() != nil && sinkPkgs[o.Pkg().Path()] || outputName.MatchString(o.Name())
		}
		return true
	})
	return found
}

// intoText tells if the node being walked, or the call it is, only goes into the text an Error method is building
func (c *checker) intoText() bool {
	if !c.composes {
		return false
	}
	i := len(c.stack) - 2
	// going up past brackets to what takes the value
	for i >= 0 {
		if _, ok := c.stack[i].(*ast.ParenExpr); !ok {
			break
		}
		i--
	}
	if i < 0 {
		return false
	}
	switch p := c.stack[i].(type) {
	case *ast.BinaryExpr, *ast.ReturnStmt, *ast.AssignStmt, *ast.ValueSpec:
		return true
	case *ast.CallExpr:
		return c.builds(p)
	}
	return false
}

// rawTypes are the types an API server's answer is, whose text is the server's
var rawTypes = map[string]bool{
	"k8s.io/apimachinery/pkg/apis/meta/v1.Status": true, "k8s.io/apimachinery/pkg/apis/meta/v1.StatusDetails": true,
	"k8s.io/apimachinery/pkg/apis/meta/v1.StatusCause": true,
}

// outsideError tells if t is an error type declared outside the module, whose fields hold what was sent
func outsideError(t types.Type) bool {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	n := named(t)
	return n != "" && !strings.HasPrefix(n, module) && (isErr(t) || isErr(types.NewPointer(t)))
}

// isText tells if t can hold text: a string, bytes, a list of strings, a pointer to one, or a value of any type, like field.Error's BadValue
func isText(t types.Type) bool {
	switch u := t.Underlying().(type) {
	case *types.Pointer:
		return isText(u.Elem())
	case *types.Slice:
		b, ok := u.Elem().Underlying().(*types.Basic)
		return ok && b.Kind() == types.Byte || isText(u.Elem())
	case *types.Interface:
		return u.Empty()
	case *types.Basic:
		return u.Info()&types.IsString != 0
	}
	return false
}

// rawText tells what a selector reads of the text an error or an API server's answer carries beside Error, empty when nothing
// a status's or a cause's message, a text field of an error type from outside, like url.Error's URL, and the methods that give such text, String on an error included
func (c *checker) rawText(sel *ast.SelectorExpr) string {
	s := c.info.Selections[sel]
	recv := c.info.TypeOf(sel.X)
	name := sel.Sel.Name
	if s != nil && s.Kind() == types.FieldVal {
		// going down the embedded fields to the struct that declares the one read
		t := s.Recv()
		for _, i := range s.Index()[:len(s.Index())-1] {
			if p, ok := t.Underlying().(*types.Pointer); ok {
				t = p.Elem()
			}
			t = t.Underlying().(*types.Struct).Field(i).Type()
		}
		if p, ok := t.Underlying().(*types.Pointer); ok && named(t) == "" {
			t = p.Elem()
		}
		if rawTypes[named(t)] && name == "Message" || outsideError(t) && isText(s.Obj().Type()) {
			return "the field " + name + " of " + named(t)
		}
		return ""
	}
	if s == nil {
		return ""
	}
	switch name {
	case "String", "GoString":
		if c.errLike(sel.X) || rawTypes[named(recv)] {
			return name + "() of an error"
		}
	case "ErrorMessage", "Message":
		if c.errLike(sel.X) {
			return name + "() of an error"
		}
	}
	return ""
}

// assigned tells if the selector being walked is set, not read
func (c *checker) assigned(sel *ast.SelectorExpr) bool {
	if len(c.stack) < 2 {
		return false
	}
	a, ok := c.stack[len(c.stack)-2].(*ast.AssignStmt)
	return ok && slices.Contains(a.Lhs, ast.Expr(sel))
}

// taint marks the variable id as holding an error, whatever its type
func (c *checker) taint(id ast.Expr) {
	if i, ok := id.(*ast.Ident); ok {
		if o := c.info.Defs[i]; o != nil {
			c.asTargets[o] = true
		} else if o := c.info.Uses[i]; o != nil {
			c.asTargets[o] = true
		}
	}
}

// fromError tells if e gives an error as another type, a type assertion on one or errors.AsType
func (c *checker) fromError(e ast.Expr) bool {
	switch v := ast.Unparen(e).(type) {
	case *ast.TypeAssertExpr:
		return v.Type != nil && c.errLike(v.X)
	case *ast.CallExpr:
		if ix, ok := ast.Unparen(v.Fun).(*ast.IndexExpr); ok {
			if sel, ok := ast.Unparen(ix.X).(*ast.SelectorExpr); ok {
				fn, ok := c.info.Uses[sel.Sel].(*types.Func)
				return ok && fn.Pkg() != nil && fn.Pkg().Path() == "errors" && fn.Name() == "AsType"
			}
		}
	}
	return false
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

// errLike tells if an expression is an error, by its type, as a variable errors.As or a type assertion fills, or as an error asserted to another type
func (c *checker) errLike(e ast.Expr) bool {
	if id, ok := ast.Unparen(e).(*ast.Ident); ok && c.asTargets[c.info.Uses[id]] {
		return true
	}
	if a, ok := ast.Unparen(e).(*ast.TypeAssertExpr); ok && a.Type != nil && c.errLike(a.X) {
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
		if len(v.Rhs) == 1 && c.fromError(v.Rhs[0]) {
			c.taint(v.Lhs[0])
		}
		c.assign(v.Lhs, v.Rhs)
	case *ast.TypeSwitchStmt:
		// marking each case's variable as an error when the switch is on one
		if a, ok := v.Assign.(*ast.AssignStmt); ok {
			if x, ok := a.Rhs[0].(*ast.TypeAssertExpr); ok && c.errLike(x.X) {
				for _, cc := range v.Body.List {
					if o := c.info.Implicits[cc]; o != nil {
						c.asTargets[o] = true
					}
				}
			}
		}
	case *ast.ValueSpec:
		if len(v.Values) == 1 && c.fromError(v.Values[0]) {
			c.taint(v.Names[0])
		}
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
		if !c.calledIntoText(sel) {
			c.add(sel.Pos(), "Error() of an error")
		}
		return
	}
	if what := c.rawText(sel); what != "" && !c.assigned(sel) && !(strings.HasSuffix(what, "() of an error") && c.calledIntoText(sel)) {
		c.add(sel.Pos(), what)
	}
	c.sinkValue(sel.Sel, sel)
}

// calledIntoText tells if the method sel names is called and what it gives only goes into an Error method's text
func (c *checker) calledIntoText(sel *ast.SelectorExpr) bool {
	if len(c.stack) < 2 {
		return false
	}
	call, ok := c.stack[len(c.stack)-2].(*ast.CallExpr)
	if !ok || call.Fun != ast.Expr(sel) {
		return false
	}
	// looking at what takes the call, one node up
	stack := c.stack
	c.stack = c.stack[:len(c.stack)-1]
	defer func() { c.stack = stack }()
	return c.intoText()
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
	// checking if the call only builds the text of an Error method, if so what it takes is left
	if c.composes && c.builds(call) {
		if sel, ok := fun.(*ast.SelectorExpr); ok {
			c.funs[sel.Sel] = true
		}
		c.funs[fun] = true
		return
	}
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

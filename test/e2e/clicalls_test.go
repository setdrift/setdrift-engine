package e2e

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"mvdan.cc/sh/v3/syntax"
)

// cloudCLIs are the programs a call of is listed, the six e2e_bound_clis wraps and gsutil and kind
var cloudCLIs = []string{"kubectl", "helm", "az", "aws", "gcloud", "eksctl", "gsutil", "kind"}

// cliCall is one run of a cloud CLI in a script, with what runs it, where it runs and where its stderr goes
type cliCall struct {
	File string
	Line int
	// Offset is the byte of the script the call is at, for a call in a child shell's script the byte of the launch
	Offset int
	// Name is the CLI, empty when Dynamic is set
	Name string
	// Word is the command word as the script wrote it, like \kubectl, "$helm3" or $(command -v aws)
	Word string
	// ByPath is set when the word is a path or a lookup of one, which skips a shell function of the CLI's name
	ByPath bool
	// Dynamic says why the word couldn't be read and could still be a CLI
	Dynamic string
	// Chain is what runs the call, the outermost first, like sudo, env, a sh -c and timeout
	Chain []link
	// Child is the child shell the call runs in that has none of the script's functions, like sh -c, empty when it runs in the script's shell or e2e_bash's
	Child string
	// Func is the function the call is in, empty at the top level
	Func       string
	Background bool
	// Bounded is set when the call's own flags give it a deadline, kubectl's --request-timeout or aws's --cli-read-timeout
	Bounded bool
	// Stderr is where the call's stderr goes as far as the script shows: tty, pipe, capture, a file, /dev/null or closed
	Stderr string
	Src    string
}

// link is one thing in a call's chain: its kind and its name
// a runner (env, exec, xargs, sudo, find -exec and the like) runs a program, so skips a function, bound (timeout or gtimeout) does too and gives it
// a deadline, command and eval skip one too, a guard (e2e_timed, e2e_deadline) runs it with a deadline, a wrap is a function of the scripts that
// runs its arguments, like e2e_quiet or retry, and a shell is a child shell and how it reads its script
type link struct{ Kind, Name string }

// lookup is a command -v, type -P or which of a cloud CLI
type lookup struct {
	File, How, Name string
	Line            int
}

// cliScan lists the cloud CLI calls of scripts, its wraps the functions of the scripts that run their arguments
type cliScan struct {
	wraps map[string]bool
}

// dirScan is the scan of this folder's scripts, made once
var dirScan = sync.OnceValues(func() (*cliScan, error) {
	files, err := shellScripts(".")
	if err != nil {
		return nil, err
	}
	return newCLIScan(files)
})

// testScan returns dirScan or stops the test
func testScan(t *testing.T) *cliScan {
	t.Helper()
	s, err := dirScan()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// shellScripts lists every .sh under a folder, at any depth
func shellScripts(root string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".sh") {
			out = append(out, filepath.ToSlash(p))
		}
		return err
	})
	return out, err
}

// newCLIScan reads scripts and finds their wraps, a function whose body runs "$@"
func newCLIScan(files []string) (*cliScan, error) {
	s := &cliScan{wraps: map[string]bool{}}
	for _, f := range files {
		b, err := readFile(f)
		if err != nil {
			return nil, err
		}
		file, err := parse(f, b)
		if err != nil {
			return nil, err
		}
		s.learn(file)
	}
	for _, g := range []string{"e2e_timed", "e2e_deadline", "e2e_bash"} {
		delete(s.wraps, g)
	}
	return s, nil
}

// learn adds the wraps a script defines
func (s *cliScan) learn(file *syntax.File) {
	syntax.Walk(file, func(n syntax.Node) bool {
		fd, ok := n.(*syntax.FuncDecl)
		if !ok {
			return true
		}
		syntax.Walk(fd.Body, func(m syntax.Node) bool {
			if c, ok := m.(*syntax.CallExpr); ok && len(c.Args) > 0 && positional(c.Args[0]) {
				s.wraps[fd.Name.Value] = true
			}
			return true
		})
		return true
	})
}

// parse parses a script as bash
func parse(name, src string) (*syntax.File, error) {
	return syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(src), name)
}

// file lists the calls of a script
func (s *cliScan) file(f string) ([]cliCall, []lookup, error) {
	b, err := readFile(f)
	if err != nil {
		return nil, nil, err
	}
	return s.src(f, b)
}

// src lists the calls of a script's text, named f
func (s *cliScan) src(f, src string) ([]cliCall, []lookup, error) {
	file, err := parse(f, src)
	if err != nil {
		return nil, nil, err
	}
	// the script's own wraps count too, with the folder's
	own := &cliScan{wraps: maps(s.wraps)}
	own.learn(file)
	for _, g := range []string{"e2e_timed", "e2e_deadline", "e2e_bash"} {
		delete(own.wraps, g)
	}
	w := &walker{scan: own, name: f, vars: map[string][]*syntax.Word{}, dyn: map[string]syntax.WordPart{}}
	w.collect(file)
	w.stmts(file.Stmts, &frame{out: "tty", err: "tty"})
	return w.calls, w.lookups, nil
}

// bounds returns the offsets of a script's e2e_bound_clis calls, in its own shell and outside any function
func (s *cliScan) bounds(f, src string) ([]int, error) {
	file, err := parse(f, src)
	if err != nil {
		return nil, err
	}
	var out []int
	var walk func(n syntax.Node) bool
	walk = func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.FuncDecl:
			return false
		case *syntax.CallExpr:
			if len(n.Args) == 2 && n.Args[0].Lit() == "e2e_bound_clis" && number.MatchString(n.Args[1].Lit()) {
				out = append(out, int(n.Pos().Offset()))
			}
		}
		return true
	}
	syntax.Walk(file, walk)
	return out, nil
}

// walker walks one script
type walker struct {
	scan    *cliScan
	name    string
	vars    map[string][]*syntax.Word
	dyn     map[string]syntax.WordPart
	calls   []cliCall
	lookups []lookup
	// at is the outer launch a child script's calls are placed at, nil in the script itself
	at    syntax.Node
	depth int
}

// frame is what a command runs under: its function, the chain in front, its child shell and where its stdout and stderr go
type frame struct {
	fn, child string
	bg        bool
	chain     []link
	out, err  string
}

// with returns a copy of the frame with a link added
func (f *frame) with(l link) *frame {
	g := *f
	g.chain = append(slices.Clip(f.chain), l)
	return &g
}

// collect keeps every assignment of the script and each for loop's words, so a command word in a variable can be read
func (w *walker) collect(n syntax.Node) {
	syntax.Walk(n, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.Assign:
			if n.Name != nil && n.Value != nil {
				w.vars[n.Name.Value] = append(w.vars[n.Name.Value], n.Value)
			}
		case *syntax.WordIter:
			if n.Name != nil {
				w.vars[n.Name.Value] = append(w.vars[n.Name.Value], n.Items...)
			}
		}
		return true
	})
}

// stmts walks a list of statements
func (w *walker) stmts(ss []*syntax.Stmt, f *frame) {
	for _, s := range ss {
		w.stmt(s, f, nil)
	}
}

// stmt walks a statement, stdin the statement piped into it, if any
func (w *walker) stmt(s *syntax.Stmt, f *frame, stdin *syntax.Stmt) {
	if s == nil {
		return
	}
	g := *f
	g.bg = f.bg || s.Background
	for _, r := range s.Redirs {
		if r.Word != nil {
			w.subs(r.Word, &g)
		}
		if r.Hdoc != nil {
			w.subs(r.Hdoc, &g)
		}
		redirect(&g, r)
	}
	switch c := s.Cmd.(type) {
	case *syntax.CallExpr:
		w.call(c, s, &g, stdin)
	case *syntax.BinaryCmd:
		x := g
		if c.Op == syntax.Pipe || c.Op == syntax.PipeAll {
			x.out = "pipe"
			if c.Op == syntax.PipeAll {
				x.err = "pipe"
			}
			w.stmt(c.X, &x, stdin)
			w.stmt(c.Y, &g, c.X)
			return
		}
		w.stmt(c.X, &g, stdin)
		w.stmt(c.Y, &g, nil)
	case *syntax.Block:
		w.stmts(c.Stmts, &g)
	case *syntax.Subshell:
		w.stmts(c.Stmts, &g)
	case *syntax.IfClause:
		for ; c != nil; c = c.Else {
			w.stmts(c.Cond, &g)
			w.stmts(c.Then, &g)
		}
	case *syntax.WhileClause:
		w.stmts(c.Cond, &g)
		w.stmts(c.Do, &g)
	case *syntax.ForClause:
		if c.Loop != nil {
			w.subs(c.Loop, &g)
		}
		w.stmts(c.Do, &g)
	case *syntax.CaseClause:
		w.subs(c.Word, &g)
		for _, it := range c.Items {
			w.stmts(it.Stmts, &g)
		}
	case *syntax.FuncDecl:
		h := g
		h.fn = c.Name.Value
		w.stmt(c.Body, &h, nil)
	case *syntax.TimeClause:
		w.stmt(c.Stmt, g.with(link{"runner", "time"}), stdin)
	case *syntax.CoprocClause:
		w.stmt(c.Stmt, &g, nil)
	case nil:
	default:
		w.subs(c, &g)
	}
}

// redirect applies a redirect to a frame's stdout and stderr
func redirect(f *frame, r *syntax.Redirect) {
	fd := ""
	if r.N != nil {
		fd = r.N.Value
	}
	to := ""
	if r.Word != nil {
		to = r.Word.Lit()
	}
	if to == "" {
		to = "file"
	}
	switch r.Op {
	case syntax.RdrOut, syntax.AppOut, syntax.RdrClob:
		switch fd {
		case "", "1":
			f.out = to
		case "2":
			f.err = to
		}
	case syntax.RdrAll, syntax.AppAll:
		f.out, f.err = to, to
	case syntax.DplOut:
		var dst string
		switch to {
		case "1":
			dst = f.out
		case "2":
			dst = f.err
		case "-":
			dst = "closed"
		default:
			if fd == "" {
				f.out, f.err = to, to
				return
			}
			dst = to
		}
		switch fd {
		case "", "1":
			f.out = dst
		case "2":
			f.err = dst
		}
	}
}

// subs walks the command and process substitutions in a node, which run in the script's shell
func (w *walker) subs(n syntax.Node, f *frame) {
	syntax.Walk(n, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.CmdSubst:
			g := *f
			g.out = "capture"
			w.stmts(n.Stmts, &g)
			return false
		case *syntax.ProcSubst:
			g := *f
			if n.Op != syntax.CmdOut {
				g.out = "pipe"
			}
			w.stmts(n.Stmts, &g)
			return false
		}
		return true
	})
}

// call walks a simple command: what its assignments and words substitute, then the command
func (w *walker) call(c *syntax.CallExpr, s *syntax.Stmt, f *frame, stdin *syntax.Stmt) {
	for _, a := range c.Assigns {
		w.subs(a, f)
	}
	for _, a := range c.Args {
		w.subs(a, f)
	}
	if len(c.Args) > 0 {
		w.command(c.Args, s, f, stdin)
	}
}

// word is what a command word resolves to
type word struct {
	name   string // its program's name, a path's base
	path   bool   // run by a path or a lookup of one
	dyn    string // why it couldn't be read, when it could be a CLI
	posArg bool   // a positional parameter, "$@" or "$1", which the caller's call is judged at
}

// command walks a command from its first word, through the runners, guards and wraps in front of the program
func (w *walker) command(args []*syntax.Word, s *syntax.Stmt, f *frame, stdin *syntax.Stmt) {
	for len(args) > 0 {
		r := w.resolve(args[0])
		switch {
		case r.posArg:
			return
		case inContainer(r.name, args[1:], w):
			// what docker exec and the like run is in a container, not here, as kubectl exec's -- is in a pod
			return
		case slices.Contains(cloudCLIs, r.name), r.dyn != "":
			w.emit(args, s, f, r)
			return
		case isShell(r.name):
			w.shell(r.name, args[1:], s, f, stdin, false)
			return
		case r.name == "e2e_bash":
			w.shell("e2e_bash", args[1:], s, f, stdin, true)
			return
		case r.name == "e2e_timed" || r.name == "e2e_deadline":
			i := w.start(args[1:], true)
			if i < 0 {
				return
			}
			f, args = f.with(link{"guard", r.name}), args[1+i:]
			continue
		case r.name == "eval":
			w.script(args[1:], s, f.with(link{"eval", "eval"}))
			return
		case r.name == "source" || r.name == ".":
			if len(args) > 1 {
				if text, ok := w.procText(args[1]); ok {
					w.parseInto(text, s, f.with(link{"source", r.name}))
				}
			}
			return
		case r.name == "command":
			i := 1
			for i < len(args) && strings.HasPrefix(w.text(args[i]), "-") {
				if o := w.text(args[i]); strings.ContainsAny(o, "vV") {
					if i+1 < len(args) {
						w.look("command "+o, args[i+1], s)
					}
					return
				}
				i++
			}
			f, args = f.with(link{"command", "command"}), args[i:]
			continue
		case r.name == "type" || r.name == "which":
			for _, a := range args[1:] {
				if !strings.HasPrefix(w.text(a), "-") {
					w.look(r.name, a, s)
				}
			}
			return
		case r.name == "find":
			w.find(args[1:], s, f)
			return
		case runnerSpecs[r.name] != nil:
			sp := runnerSpecs[r.name]
			rest, str := sp.skip(w, args[1:])
			kind := "runner"
			if sp.bound {
				kind = "bound"
			}
			g := f.with(link{kind, r.name})
			if str != nil {
				// flock -c runs its string in sh, env -S splits its string into the command
				h := g
				if sp.strFlag == "-c" {
					h = g.with(link{"shell", r.name + " -c"})
					h.child, h.bg = r.name+" -c", false
				}
				w.script([]*syntax.Word{str}, s, h)
				return
			}
			f, args = g, rest
			continue
		case w.scan.wraps[r.name]:
			i := w.start(args[1:], false)
			if i < 0 {
				return
			}
			f, args = f.with(link{"wrap", r.name}), args[1+i:]
			continue
		default:
			w.argShells(r.name, args[1:], s, f, stdin)
			return
		}
	}
}

// start finds where the command in a guard's or a wrap's arguments starts: after a --, else at the first word that is a CLI, a shell, a runner,
// a guard or a wrap, -1 when none is
// a wrap's words are read as written, never through a variable, since its first words are often a description or a name, like check's
func (w *walker) start(args []*syntax.Word, guard bool) int {
	for i, a := range args {
		if w.text(a) == "--" {
			return i + 1
		}
	}
	for i, a := range args {
		r := w.resolve(a)
		if !guard && strings.Contains(w.text(a), dynMark) {
			continue
		}
		if slices.Contains(cloudCLIs, r.name) || r.dyn != "" || isShell(r.name) || runnerSpecs[r.name] != nil || w.scan.wraps[r.name] ||
			r.name == "e2e_timed" || r.name == "e2e_deadline" || r.name == "e2e_bash" || r.name == "command" || r.name == "eval" {
			return i
		}
	}
	return -1
}

// argShells looks in the words of a command it can't read for a shell given a script, like until_ok 120 sh -c "...", and walks it,
// but not past kubectl exec's --, whose words run in a pod
func (w *walker) argShells(name string, args []*syntax.Word, s *syntax.Stmt, f *frame, stdin *syntax.Stmt) {
	exec := false
	for i, a := range args {
		t := w.text(a)
		if t == "exec" {
			exec = true
		}
		if exec && t == "--" {
			return
		}
		if r := w.resolve(a); isShell(r.name) && i+1 < len(args) && shellScriptFlag(w.text(args[i+1])) {
			w.shell(r.name, args[i+1:], s, f.with(link{"wrap", name}), stdin, false)
			return
		}
	}
}

// inContainer is set for a container runtime's exec or run, whose command runs in the container
func inContainer(name string, args []*syntax.Word, w *walker) bool {
	switch name {
	case "docker", "podman", "nerdctl", "crictl":
		for _, a := range args {
			if t := w.text(a); t == "exec" || t == "run" {
				return true
			}
		}
	}
	return false
}

// shellScriptFlag is a shell's flag that gives it a script, -c alone or with others, or -s
func shellScriptFlag(t string) bool {
	return len(t) > 1 && t[0] == '-' && t[1] != '-' && strings.ContainsAny(t, "cs")
}

// isShell is a shell's name
func isShell(n string) bool {
	switch n {
	case "sh", "bash", "dash", "zsh", "ksh", "mksh", "ash", "busybox":
		return true
	}
	return false
}

// shell walks a shell launch: its flags, then the script it runs, from -c, its stdin (a heredoc, a here-string, a pipe or < <(...)), or a <(...)
// e2e_bash's shell has the script's functions, any other has none
func (w *walker) shell(name string, args []*syntax.Word, s *syntax.Stmt, f *frame, stdin *syntax.Stmt, functions bool) {
	cmode, smode, i := false, false, 0
flags:
	for i < len(args) {
		t := w.text(args[i])
		switch {
		case t == "--" || t == "-":
			i++
			smode = smode || t == "-"
			break flags
		case t == "--rcfile" || t == "--init-file":
			i += 2
		case strings.HasPrefix(t, "--"):
			i++
		case len(t) > 1 && (t[0] == '-' || t[0] == '+'):
			if t[0] == '-' && strings.Contains(t[1:], "n") && !strings.ContainsAny(t[1:], "co") {
				// -n reads the script for its syntax and runs none of it
				return
			}
			cmode = cmode || strings.Contains(t[1:], "c")
			smode = smode || strings.Contains(t[1:], "s")
			i++
			if strings.ContainsAny(t[1:], "oO") {
				i++
			}
		default:
			break flags
		}
	}
	how := ""
	var text string
	ok := false
	switch {
	case cmode:
		how = name + " -c"
		if i < len(args) {
			text, ok = w.text(args[i]), true
		}
	case i < len(args) && !smode:
		how = name + " <(...)"
		if text, ok = w.procText(args[i]); !ok {
			if w.resolve(args[i]).posArg || functions {
				return
			}
			if t := w.text(args[i]); !strings.Contains(t, dynMark) {
				// a script file of the repo, scanned as a script of its own
				return
			}
			w.emit(args[i:], s, f.with(link{"shell", name + " " + w.raw(args[i])}), word{dyn: name + " runs a script this scan cant read, " + w.raw(args[i])})
			return
		}
	default:
		how = name + " -s"
		text, ok = w.stdinText(s, stdin)
		if !ok && stdin == nil && !hasInput(s) {
			return
		}
	}
	g := f.with(link{"shell", how})
	// a call in the child is in the background only if the child puts it there
	g.bg = false
	if !functions {
		g.child = how
	}
	if !ok {
		w.emit(nil, s, g, word{dyn: how + " reads a script this scan cant read"})
		return
	}
	w.parseInto(text, s, g)
}

// hasInput is set when a statement redirects its stdin
func hasInput(s *syntax.Stmt) bool {
	for _, r := range s.Redirs {
		if r.N == nil || r.N.Value == "0" {
			switch r.Op {
			case syntax.RdrIn, syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc, syntax.DplIn:
				return true
			}
		}
	}
	return false
}

// stdinText returns the script a shell reads on stdin: its heredoc, here-string or < <(...), else what the statement piped into it prints
func (w *walker) stdinText(s *syntax.Stmt, stdin *syntax.Stmt) (string, bool) {
	for _, r := range s.Redirs {
		if r.N != nil && r.N.Value != "0" {
			continue
		}
		switch r.Op {
		case syntax.Hdoc, syntax.DashHdoc:
			return w.text(r.Hdoc), true
		case syntax.WordHdoc:
			return w.text(r.Word), true
		case syntax.RdrIn:
			if t, ok := w.procText(r.Word); ok {
				return t, true
			}
			return "", false
		}
	}
	if stdin != nil {
		return w.printed(stdin)
	}
	return "", false
}

// procText returns what a <(...) word prints, when it is one
func (w *walker) procText(a *syntax.Word) (string, bool) {
	if len(a.Parts) != 1 {
		return "", false
	}
	p, ok := a.Parts[0].(*syntax.ProcSubst)
	if !ok || p.Op == syntax.CmdOut {
		return "", false
	}
	var out []string
	for _, st := range p.Stmts {
		t, ok := w.printed(st)
		if !ok {
			return "", false
		}
		out = append(out, t)
	}
	return strings.Join(out, "\n"), true
}

// printed returns what a statement prints when it is echo, printf or cat of a heredoc or here-string, or a group of them
func (w *walker) printed(s *syntax.Stmt) (string, bool) {
	switch c := s.Cmd.(type) {
	case *syntax.Block:
		return w.printedAll(c.Stmts)
	case *syntax.Subshell:
		return w.printedAll(c.Stmts)
	case *syntax.CallExpr:
		if len(c.Args) == 0 {
			return "", false
		}
		args := c.Args[1:]
		switch w.resolve(c.Args[0]).name {
		case "echo":
			for len(args) > 0 && regexp.MustCompile(`^-[neE]+$`).MatchString(w.text(args[0])) {
				args = args[1:]
			}
		case "printf":
			if len(args) > 1 && strings.Contains(w.text(args[0]), "%") {
				args = args[1:]
			}
		case "cat":
			if len(args) == 0 || len(args) == 1 && w.text(args[0]) == "-" {
				return w.stdinText(s, nil)
			}
			return "", false
		default:
			return "", false
		}
		var out []string
		for _, a := range args {
			out = append(out, w.text(a))
		}
		return strings.Join(out, "\n"), true
	}
	return "", false
}

// printedAll returns what a list of statements prints, as printed does
func (w *walker) printedAll(ss []*syntax.Stmt) (string, bool) {
	var out []string
	for _, s := range ss {
		t, ok := w.printed(s)
		if !ok {
			return "", false
		}
		out = append(out, t)
	}
	return strings.Join(out, "\n"), true
}

// script walks the script made of the words of eval, env -S or flock -c, joined by spaces, under frame g
func (w *walker) script(args []*syntax.Word, s *syntax.Stmt, g *frame) {
	var parts []string
	for _, a := range args {
		parts = append(parts, w.text(a))
	}
	w.parseInto(strings.Join(parts, " "), s, g)
}

// parseInto parses a script a launch runs and walks it in the frame, its calls placed at the launch
// a script that doesn't parse is listed as a dynamic call when it holds a CLI's name
func (w *walker) parseInto(text string, s *syntax.Stmt, f *frame) {
	if w.depth > 8 {
		return
	}
	file, err := parse(w.name, text)
	if err != nil {
		if mentionsCLI(text) {
			w.emit(nil, s, f, word{dyn: "a script it runs doesnt parse, " + err.Error()})
		}
		return
	}
	inner := *w
	inner.calls, inner.lookups = nil, nil
	inner.depth++
	if inner.at == nil {
		inner.at = s
	}
	inner.vars = maps(w.vars)
	inner.collect(file)
	inner.stmts(file.Stmts, f)
	w.calls = append(w.calls, inner.calls...)
	w.lookups = append(w.lookups, inner.lookups...)
}

// maps copies a map
func maps[V any](m map[string]V) map[string]V {
	out := make(map[string]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// mentionsCLI is set when a text holds a cloud CLI's name as a word
func mentionsCLI(t string) bool { return cliWord.MatchString(t) }

// cliWord finds a cloud CLI's name as a word, and placeholder a placeholder of text
var (
	cliWord     = regexp.MustCompile(`\b(` + strings.Join(cloudCLIs, "|") + `)\b`)
	placeholder = regexp.MustCompile(dynMark + `[0-9]+__`)
	number      = regexp.MustCompile(`^[0-9]+$`)
)

// find walks each command of find's -exec, -execdir, -ok and -okdir, to its ; or +
func (w *walker) find(args []*syntax.Word, s *syntax.Stmt, f *frame) {
	for i := 0; i < len(args); i++ {
		switch t := w.text(args[i]); t {
		case "-exec", "-execdir", "-ok", "-okdir":
			j := i + 1
			for j < len(args) && w.text(args[j]) != ";" && w.text(args[j]) != "+" {
				j++
			}
			if j > i+1 {
				w.command(args[i+1:j], s, f.with(link{"runner", "find " + t}), nil)
			}
			i = j
		}
	}
}

// look keeps a lookup of a cloud CLI
func (w *walker) look(how string, a *syntax.Word, s *syntax.Stmt) {
	if n := w.text(a); slices.Contains(cloudCLIs, n) {
		w.lookups = append(w.lookups, lookup{File: w.name, How: how, Name: n, Line: w.line(s)})
	}
}

// line is the script's line a statement is at, the launch's for a child script
func (w *walker) line(s *syntax.Stmt) int {
	if w.at != nil {
		return int(w.at.Pos().Line())
	}
	return int(s.Pos().Line())
}

// emit lists a call
func (w *walker) emit(args []*syntax.Word, s *syntax.Stmt, f *frame, r word) {
	c := cliCall{
		File: w.name, Line: w.line(s), Name: r.name, ByPath: r.path, Dynamic: r.dyn,
		Chain: f.chain, Child: f.child, Func: f.fn, Background: f.bg, Stderr: f.err,
	}
	if r.dyn != "" {
		c.Name = ""
	}
	c.Offset = int(s.Pos().Offset())
	if w.at != nil {
		c.Offset = int(w.at.Pos().Offset())
	}
	var src []string
	for i, a := range args {
		t := w.raw(a)
		if i == 0 {
			c.Word = t
		}
		if strings.HasPrefix(t, "--request-timeout") || strings.HasPrefix(t, "--cli-read-timeout") {
			c.Bounded = true
		}
		src = append(src, t)
	}
	c.Src = strings.Join(src, " ")
	w.calls = append(w.calls, c)
}

// raw prints a word as the script wrote it, a child script's placeholders put back
func (w *walker) raw(a *syntax.Word) string {
	var b strings.Builder
	syntax.NewPrinter().Print(&b, a)
	return w.undyn(b.String())
}

// dynMark starts the placeholder text puts where a word has a part it cant read, the part kept in dyn
const dynMark = "__sd_dyn_"

// undyn puts back the parts the placeholders of a text stand for
func (w *walker) undyn(t string) string {
	return placeholder.ReplaceAllStringFunc(t, func(m string) string {
		if p, ok := w.dyn[m]; ok {
			var b strings.Builder
			syntax.NewPrinter().Print(&b, p)
			return b.String()
		}
		return m
	})
}

// text returns a word's value with its quotes taken off, a part it cant read, like $x or $(...), left as a placeholder
func (w *walker) text(a *syntax.Word) string {
	if a == nil {
		return ""
	}
	var b strings.Builder
	w.parts(&b, a.Parts, false)
	return b.String()
}

// parts writes the value of word parts, in double quotes when dq is set
func (w *walker) parts(b *strings.Builder, ps []syntax.WordPart, dq bool) {
	for _, p := range ps {
		switch p := p.(type) {
		case *syntax.Lit:
			b.WriteString(unescape(p.Value, dq))
		case *syntax.SglQuoted:
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			w.parts(b, p.Parts, true)
		default:
			key := dynMark + strconv.Itoa(len(w.dyn)) + "__"
			w.dyn[key] = p
			b.WriteString(key)
		}
	}
}

// unescape takes the backslashes off a literal, in double quotes only those before $ ` " \ and a newline
func unescape(s string, dq bool) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && (!dq || strings.IndexByte("$`\"\\\n", s[i+1]) >= 0) {
			i++
			if s[i] != '\n' {
				b.WriteByte(s[i])
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// resolve reads a command word: a literal, a path, \name, a variable assigned in the script, $SHELL or $BASH, or a lookup like $(command -v aws)
func (w *walker) resolve(a *syntax.Word) word {
	t := w.text(a)
	if !strings.Contains(t, dynMark) {
		return word{name: path.Base(t), path: strings.Contains(t, "/")}
	}
	if m := regexp.MustCompile(`^` + dynMark + `[0-9]+__$`).FindString(t); m != "" {
		return w.resolvePart(w.dyn[m], 0)
	}
	// a word with a placeholder and a literal tail, like $dir/helm
	if i := strings.LastIndex(t, "/"); i >= 0 && !strings.Contains(t[i:], dynMark) {
		return word{name: t[i+1:], path: true}
	}
	for _, m := range placeholder.FindAllString(t, -1) {
		if r := w.resolvePart(w.dyn[m], 0); r.dyn != "" {
			return r
		}
	}
	return word{name: w.undyn(t)}
}

// cliNamed finds a variable named for a cloud CLI, like helm3, kubectl_bin or AWS_CLI
var cliNamed = regexp.MustCompile(`(^|_)(` + strings.Join(cloudCLIs, "|") + `)([0-9]*|_?(bin|cmd|cli|exe|path))$`)

// resolvePart reads a command word's one part it couldn't read as text
func (w *walker) resolvePart(p syntax.WordPart, depth int) word {
	switch p := p.(type) {
	case *syntax.DblQuoted:
		if len(p.Parts) == 1 {
			return w.resolvePart(p.Parts[0], depth)
		}
	case *syntax.ParamExp:
		if p.Param == nil {
			break
		}
		v := p.Param.Value
		if v == "@" || v == "*" || number.MatchString(v) {
			return word{posArg: true}
		}
		if v == "SHELL" || v == "BASH" {
			return word{name: "bash", path: true}
		}
		var cands []string
		if p.Exp != nil && p.Exp.Word != nil {
			cands = append(cands, w.cands(p.Exp.Word, depth)...)
		}
		for _, val := range w.vars[v] {
			cands = append(cands, w.cands(val, depth)...)
		}
		for _, c := range cands {
			if slices.Contains(cloudCLIs, c) {
				return word{name: c, path: true}
			}
		}
		if len(cands) > 0 {
			return word{name: cands[0], path: true}
		}
		if m := cliNamed.FindStringSubmatch(strings.ToLower(v)); m != nil {
			return word{dyn: "$" + v + " is named for " + m[2] + " and isnt set in the script"}
		}
		return word{name: "$" + v}
	case *syntax.CmdSubst:
		if n, ok := lookupOf(p); ok {
			return word{name: n, path: true}
		}
	}
	// what a $(...) prints, an arithmetic or a parameter with an operation could be anything, but its own calls are listed where they are
	var b strings.Builder
	syntax.NewPrinter().Print(&b, p)
	return word{name: b.String()}
}

// cands returns the program names a variable's value could be: its literal base, the base of its literal tail after a slash,
// a default's, or a lookup's
func (w *walker) cands(v *syntax.Word, depth int) []string {
	if depth > 4 {
		return nil
	}
	if l := w.text(v); !strings.Contains(l, dynMark) {
		return []string{path.Base(l)}
	}
	var out []string
	if n := len(v.Parts); n > 0 {
		if l, ok := v.Parts[n-1].(*syntax.Lit); ok && strings.Contains(l.Value, "/") {
			out = append(out, path.Base(l.Value))
		}
	}
	for _, p := range v.Parts {
		if q, ok := p.(*syntax.DblQuoted); ok && len(q.Parts) == 1 {
			p = q.Parts[0]
		}
		switch p := p.(type) {
		case *syntax.ParamExp:
			if p.Exp != nil && p.Exp.Word != nil {
				out = append(out, w.cands(p.Exp.Word, depth+1)...)
			}
		case *syntax.CmdSubst:
			if n, ok := lookupOf(p); ok {
				out = append(out, n)
			}
		}
	}
	return out
}

// lookupOf reads $(command -v x), $(type -P x) or $(which x), with || true after it or not, and returns x
func lookupOf(c *syntax.CmdSubst) (string, bool) {
	if len(c.Stmts) != 1 {
		return "", false
	}
	cmd := c.Stmts[0].Cmd
	if b, ok := cmd.(*syntax.BinaryCmd); ok && b.Op == syntax.OrStmt {
		cmd = b.X.Cmd
	}
	ce, ok := cmd.(*syntax.CallExpr)
	if !ok || len(ce.Args) < 2 {
		return "", false
	}
	switch ce.Args[0].Lit() {
	case "command", "type", "which":
		return ce.Args[len(ce.Args)-1].Lit(), true
	}
	return "", false
}

// positional is set when a word is "$@", "$*", "${@:2}" or the like, a command a function was given
func positional(a *syntax.Word) bool {
	ps := a.Parts
	if len(ps) == 1 {
		if q, ok := ps[0].(*syntax.DblQuoted); ok {
			ps = q.Parts
		}
	}
	if len(ps) != 1 {
		return false
	}
	p, ok := ps[0].(*syntax.ParamExp)
	return ok && p.Param != nil && (p.Param.Value == "@" || p.Param.Value == "*")
}

// runnerSpec is how a runner takes its words before the command it runs: the flags that take a value, the words it takes after its flags
// (timeout's duration, flock's file), whether it takes VAR=value words, and a flag whose value is a script, like flock -c
type runnerSpec struct {
	values  []string
	pos     int
	assigns bool
	bound   bool
	strFlag string
}

// runnerSpecs are the runners and how each takes its words
var runnerSpecs = map[string]*runnerSpec{
	"env":        {values: []string{"-u", "--unset", "-C", "--chdir"}, assigns: true, strFlag: "-S"},
	"exec":       {values: []string{"-a"}},
	"builtin":    {},
	"nohup":      {},
	"setsid":     {},
	"time":       {values: []string{"-o", "-f"}},
	"watch":      {values: []string{"-n", "--interval"}},
	"nice":       {values: []string{"-n", "--adjustment"}},
	"ionice":     {values: []string{"-c", "-n", "--class", "--classdata"}},
	"stdbuf":     {values: []string{"-i", "-o", "-e"}},
	"sudo":       {values: []string{"-u", "-g", "-C", "-D", "-h", "-p", "-r", "-t", "-U", "-T", "-R"}, assigns: true},
	"doas":       {values: []string{"-u", "-C"}},
	"chrt":       {pos: 1},
	"taskset":    {pos: 1},
	"flock":      {values: []string{"-E", "-w", "--timeout", "--conflict-exit-code"}, pos: 1, strFlag: "-c"},
	"unbuffer":   {},
	"caffeinate": {values: []string{"-t", "-w"}},
	"parallel":   {values: []string{"-j", "-P", "-n", "-N", "-S", "-I", "--jobs", "--delay"}},
	"xargs":      {values: []string{"-I", "-n", "-P", "-L", "-s", "-d", "-E", "-a", "--max-args", "--max-procs", "--delimiter", "--arg-file", "--replace"}},
	"timeout":    {values: []string{"-s", "-k", "--signal", "--kill-after"}, pos: 1, bound: true},
	"gtimeout":   {values: []string{"-s", "-k", "--signal", "--kill-after"}, pos: 1, bound: true},
}

// skip takes a runner's words and returns the command after them, or the script of its script flag
func (sp *runnerSpec) skip(w *walker, args []*syntax.Word) ([]*syntax.Word, *syntax.Word) {
	i := 0
	for i < len(args) {
		t := w.text(args[i])
		switch {
		case t == "--":
			i++
			goto positionals
		case sp.strFlag != "" && t == sp.strFlag:
			if i+1 < len(args) {
				return nil, args[i+1]
			}
			return nil, nil
		case len(t) > 1 && t[0] == '-':
			i++
			name, _, attached := strings.Cut(t, "=")
			if !attached && slices.Contains(sp.values, name) {
				i++
			}
		case sp.assigns && regexp.MustCompile(`^[A-Za-z_][A-Za-z_0-9]*=`).MatchString(t):
			i++
		default:
			goto positionals
		}
	}
positionals:
	i += sp.pos
	if i > len(args) {
		i = len(args)
	}
	// flock takes its -c after its file
	if sp.strFlag == "-c" && i+1 < len(args) && w.text(args[i]) == "-c" {
		return nil, args[i+1]
	}
	return args[i:], nil
}

// readFile returns a file's text
func readFile(f string) (string, error) {
	b, err := os.ReadFile(f)
	return string(b), err
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

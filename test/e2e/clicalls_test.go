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

// cloudCLIs are the programs a call of is listed, boundCLIs, the six e2e_bound_clis wraps, and gsutil and kind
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
	// Unbound is why the script's bare calls get no deadline, empty when a run that sources it binds its CLIs
	Unbound string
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

// cliScan lists the cloud CLI calls of scripts, its wraps the functions of the scripts that run their arguments, and unbound the scripts whose
// bare calls get no deadline, since no run that sources them gives its CLIs one, each with why
type cliScan struct {
	wraps   map[string][]wrapSite
	unbound map[string]string
}

// wrapSite is where a wrap runs its arguments: the chain in front of them in the function, the child shell they run in, and whether they are
// read as a script, as by eval "$@" or sh -c "$1"
type wrapSite struct {
	chain  []link
	child  string
	script bool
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

// guards are the functions that run their arguments with a deadline, or in a shell with the script's functions, so arent wraps
var guards = []string{"e2e_timed", "e2e_deadline", "e2e_bash"}

// newCLIScan reads scripts, finds their wraps and the scripts whose bare calls get no deadline
func newCLIScan(files []string) (*cliScan, error) {
	s := &cliScan{wraps: map[string][]wrapSite{}, unbound: map[string]string{}}
	parsed := map[string]*syntax.File{}
	srcs := map[string]string{}
	for _, f := range files {
		b, err := readFile(f)
		if err != nil {
			return nil, err
		}
		file, err := parse(f, b)
		if err != nil {
			return nil, err
		}
		parsed[f], srcs[f] = file, b
	}
	var all []*syntax.File
	for _, f := range files {
		all = append(all, parsed[f])
	}
	s.learn(all...)
	s.binding(files, parsed, srcs)
	return s, nil
}

// learn finds the wraps scripts define, a function that runs its arguments, and where in it they run, again until no more are found,
// since a function that hands its arguments to a wrap is one too
func (s *cliScan) learn(files ...*syntax.File) {
	for round := 0; round < 4; round++ {
		found := map[string][]wrapSite{}
		for _, file := range files {
			syntax.Walk(file, func(n syntax.Node) bool {
				fd, ok := n.(*syntax.FuncDecl)
				if !ok || slices.Contains(guards, fd.Name.Value) {
					return true
				}
				w := &walker{scan: s, name: "learn", vars: map[string][]*syntax.Word{}, dyn: map[string]syntax.WordPart{}, fn: fd.Name.Value}
				w.collect(fd.Body)
				w.fvars[fd.Name.Value] = w.vars
				w.onPos = func(f *frame, depth int) {
					site := wrapSite{chain: slices.Clone(f.chain), child: f.child, script: depth > 0}
					if !slices.ContainsFunc(found[fd.Name.Value], func(o wrapSite) bool { return sameSite(o, site) }) {
						found[fd.Name.Value] = append(found[fd.Name.Value], site)
					}
				}
				w.stmt(fd.Body, &frame{fn: fd.Name.Value, out: "tty", err: "tty"}, nil)
				return true
			})
		}
		changed := false
		for name, sites := range found {
			for _, site := range sites {
				if !slices.ContainsFunc(s.wraps[name], func(o wrapSite) bool { return sameSite(o, site) }) {
					s.wraps[name] = append(s.wraps[name], site)
					changed = true
				}
			}
		}
		if !changed {
			return
		}
	}
}

// sameSite is set when two wrap sites run their arguments the same way
func sameSite(a, b wrapSite) bool {
	return a.child == b.child && a.script == b.script && slices.Equal(a.chain, b.chain)
}

// binding finds the scripts whose bare calls get no deadline: a run script, one that sets -e, that never runs e2e_bound_clis, and a library
// that no bound run script sources or that an unbound one does, as seen in their source lines, the *-test.sh files left out
func (s *cliScan) binding(files []string, parsed map[string]*syntax.File, srcs map[string]string) {
	by := map[string][]string{}
	for _, f := range files {
		if strings.HasSuffix(f, "-test.sh") {
			continue
		}
		for _, lib := range sourced(f, parsed[f], files) {
			by[lib] = append(by[lib], f)
		}
	}
	run := func(f string) bool { return runScript.MatchString(srcs[f]) }
	for _, f := range files {
		switch {
		case strings.HasSuffix(f, "-test.sh"):
		case run(f):
			if !boundCall.MatchString(srcs[f]) {
				s.unbound[f] = f + " never runs e2e_bound_clis, so its bare call has no deadline, bind its CLIs or use e2e_timed"
			}
		default:
			for _, r := range by[f] {
				if run(r) && !boundCall.MatchString(srcs[r]) {
					s.unbound[f] = r + " sources it and never runs e2e_bound_clis, so its bare call has no deadline, bind its CLIs or use e2e_timed"
					break
				}
			}
		}
	}
}

// sourced returns the scripts of the folder a script sources at its top level, by the literal tail of each source path
func sourced(f string, file *syntax.File, files []string) []string {
	var out []string
	for _, st := range file.Stmts {
		c, ok := st.Cmd.(*syntax.CallExpr)
		if !ok || len(c.Args) < 2 {
			continue
		}
		if n := c.Args[0].Lit(); n != "source" && n != "." {
			continue
		}
		w := &walker{dyn: map[string]syntax.WordPart{}}
		t := w.text(c.Args[1])
		if i := strings.LastIndex(t, dynMark); i >= 0 {
			t = placeholder.ReplaceAllString(t[i:], "")
		}
		t = strings.TrimPrefix(t, "/")
		want := path.Clean(path.Join(path.Dir(f), t))
		var match []string
		for _, g := range files {
			if g == want {
				match = []string{g}
				break
			}
			if path.Base(g) == path.Base(t) && strings.HasSuffix(g, "/"+path.Clean(t)) || g == path.Clean(t) {
				match = append(match, g)
			}
		}
		out = append(out, match...)
	}
	return out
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
	own := &cliScan{wraps: maps(s.wraps), unbound: s.unbound}
	own.learn(file)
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
	scan *cliScan
	name string
	vars map[string][]*syntax.Word
	// fvars are each function's own assignments, read first in its body, and fn the function the walk is in
	fvars   map[string]map[string][]*syntax.Word
	fn      string
	dyn     map[string]syntax.WordPart
	calls   []cliCall
	lookups []lookup
	// at is the outer launch a child script's calls are placed at, nil in the script itself
	at    syntax.Node
	depth int
	// onPos is called where a function's own arguments run as a command, while learn reads a function, with the depth of child scripts
	onPos func(f *frame, depth int)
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

// collect keeps every assignment of the script and each for loop's words, so a command word in a variable can be read, and each function's own
func (w *walker) collect(n syntax.Node) {
	if w.fvars == nil {
		w.fvars = map[string]map[string][]*syntax.Word{}
	}
	var in func(fn string) func(n syntax.Node) bool
	in = func(fn string) func(n syntax.Node) bool {
		add := func(name string, vs ...*syntax.Word) {
			w.vars[name] = append(w.vars[name], vs...)
			if fn != "" {
				if w.fvars[fn] == nil {
					w.fvars[fn] = map[string][]*syntax.Word{}
				}
				w.fvars[fn][name] = append(w.fvars[fn][name], vs...)
			}
		}
		return func(n syntax.Node) bool {
			switch n := n.(type) {
			case *syntax.FuncDecl:
				syntax.Walk(n.Body, in(n.Name.Value))
				return false
			case *syntax.Assign:
				if n.Name != nil && n.Value != nil {
					add(n.Name.Value, n.Value)
				}
			case *syntax.WordIter:
				if n.Name != nil {
					add(n.Name.Value, n.Items...)
				}
			}
			return true
		}
	}
	syntax.Walk(n, in(""))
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
		outer := w.fn
		w.fn = c.Name.Value
		w.stmt(c.Body, &h, nil)
		w.fn = outer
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
	cli    bool   // a word it cant read whose value names a cloud CLI, like cmd="aws s3 ls"
}

// command walks a command from its first word, through the runners, guards and wraps in front of the program
// it fails closed: a command word it cant read, a runner whose flags it cant read and a program that runs a command it doesnt follow are
// each listed as a dynamic call, which the rules refuse unless dynamicSites lists the site
func (w *walker) command(args []*syntax.Word, s *syntax.Stmt, f *frame, stdin *syntax.Stmt) {
	for len(args) > 0 {
		r := w.resolve(args[0])
		switch {
		case r.posArg:
			switch {
			case w.onPos != nil:
				w.onPos(f, w.depth)
			case f.fn == "":
				w.emit(args, s, f, word{dyn: "the script runs its own arguments as a command"})
			}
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
				} else if !w.repoScript(args[1]) {
					w.emit(args, s, f, word{dyn: r.name + " of " + w.raw(args[1]) + ", which the scan cant read"})
				}
			}
			return
		case r.name == "alias":
			for _, a := range args[1:] {
				if strings.Contains(w.text(a), "=") {
					w.emit(args, s, f, word{dyn: "alias " + w.raw(a) + " makes a command the scan cant follow"})
					return
				}
			}
			return
		case r.name == "trap":
			w.trap(args[1:], s, f)
			return
		case strings.Contains(w.text(args[0]), "{}"):
			// xargs -I{} and find -exec fill the command word in
			w.emit(args, s, f, word{dyn: "the command word " + w.raw(args[0]) + " is filled in at run time"})
			return
		case r.name == "unset":
			// unset of a CLI's name, without -v, drops the function e2e_bound_clis gave it
			for _, a := range args[1:] {
				if t := w.text(a); t == "-v" {
					return
				} else if slices.Contains(boundCLIs, t) {
					w.emit(args, s, f, word{dyn: "unset " + t + " drops the function that gives its calls a deadline"})
					return
				}
			}
			return
		case r.name == "command":
			i := 1
			for i < len(args) && strings.HasPrefix(w.text(args[i]), "-") && w.text(args[i]) != "-" {
				o := w.text(args[i])
				if o == "--" {
					i++
					break
				}
				if strings.Trim(o[1:], "pvV") != "" {
					w.emit(args, s, f, word{dyn: "command's flag " + o + " cant be read"})
					return
				}
				if strings.ContainsAny(o, "vV") {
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
		case r.name == "busybox":
			// busybox runs the applet its first word names, its flags run none
			if len(args) < 2 || strings.HasPrefix(w.text(args[1]), "-") {
				return
			}
			f, args = f.with(link{"runner", "busybox"}), args[1:]
			continue
		case r.name == "su":
			w.su(args, s, f)
			return
		case runnerSpecs[r.name] != nil:
			sp := runnerSpecs[r.name]
			p := sp.skip(w, args[1:])
			if p.bad != "" {
				w.emit(args, s, f, word{dyn: r.name + "'s flag " + p.bad + " cant be read"})
				return
			}
			kind := "runner"
			if sp.bound {
				kind = "bound"
			}
			g := f.with(link{kind, r.name})
			// parallel with no command before its ::: runs each word after it as a command
			if r.name == "parallel" && len(p.rest) > 0 && strings.HasPrefix(w.text(p.rest[0]), ":::") {
				w.emit(args, s, f, word{dyn: "parallel runs the words after ::: as commands"})
				return
			}
			switch {
			case p.script != nil:
				// flock -c runs its string in sh, env -S splits its string into the command
				h := g
				if sp.script == "-c" {
					h = g.with(link{"shell", r.name + " -c"})
					h.child, h.bg = r.name+" -c", false
				}
				w.parseInto(*p.script, s, h)
				return
			case r.name == "watch" && !p.exec:
				// watch runs its words joined in sh -c, unless -x runs them as they are
				if len(p.rest) > 0 {
					h := g.with(link{"shell", "watch"})
					h.child, h.bg = "watch", false
					w.script(p.rest, s, h)
				}
				return
			}
			f, args = g, p.rest
			continue
		case r.name == "make":
			if !goTargets(w, args[1:]) {
				w.emit(args, s, f, word{dyn: "make runs a recipe the scan cant read"})
			}
			return
		case unreadRunners[r.name]:
			w.emit(args, s, f, word{dyn: r.name + " runs a command the scan doesnt follow"})
			return
		case len(w.scan.wraps[r.name]) > 0:
			sites := w.scan.wraps[r.name]
			var rest []*syntax.Word
			if !sites[0].script {
				i := w.start(args[1:], false)
				if i < 0 {
					return
				}
				rest = args[1+i:]
			}
			for _, site := range sites[1:] {
				w.wrapped(r.name, site, args[1:], rest, s, f, stdin)
			}
			if sites[0].script {
				w.wrapped(r.name, sites[0], args[1:], nil, s, f, stdin)
				return
			}
			f, args = w.through(r.name, sites[0], f), rest
			continue
		case r.path && strings.Contains(w.text(args[0]), "/") && !strings.HasSuffix(w.text(args[0]), ".sh"):
			// a program or script run by a path, which the scan never reads
			w.emit(args, s, f, word{dyn: w.raw(args[0]) + " runs a file the scan doesnt read"})
			return
		default:
			w.argShells(r.name, args[1:], s, f, stdin)
			return
		}
	}
}

// through returns the frame a wrap's arguments run in at one of its sites
func (w *walker) through(name string, site wrapSite, f *frame) *frame {
	g := f.with(link{"wrap", name})
	g.chain = append(slices.Clip(g.chain), site.chain...)
	if site.child != "" {
		g.child, g.bg = site.child, false
	}
	return g
}

// wrapped walks a wrap's arguments at one of its sites: as a script when the site reads them as one, else as the command from rest
func (w *walker) wrapped(name string, site wrapSite, all, rest []*syntax.Word, s *syntax.Stmt, f *frame, stdin *syntax.Stmt) {
	g := w.through(name, site, f)
	if site.script {
		w.script(all, s, g)
		return
	}
	if len(rest) > 0 {
		w.command(rest, s, g, stdin)
	}
}

// trap walks a trap's command as code of the script's shell, which runs it later, so as a function would
func (w *walker) trap(args []*syntax.Word, s *syntax.Stmt, f *frame) {
	for len(args) > 0 {
		t := w.text(args[0])
		if t == "--" {
			args = args[1:]
			break
		}
		if t == "-p" || t == "-l" || t == "-P" {
			return
		}
		break
	}
	if len(args) < 2 || w.text(args[0]) == "-" {
		return
	}
	g := *f
	g.fn, g.bg = "trap", false
	w.script(args[:1], s, g.with(link{"trap", "trap"}))
}

// su runs the script of its -c or --command in the user's shell, and without one a login shell, which runs nothing of the script
func (w *walker) su(args []*syntax.Word, s *syntax.Stmt, f *frame) {
	for i := 1; i < len(args); i++ {
		t := w.text(args[i])
		if t == "-c" || t == "--command" || t == "--session-command" ||
			len(t) > 2 && t[0] == '-' && t[1] != '-' && strings.HasSuffix(t, "c") && strings.Trim(t[1:], "lmpfc") == "" {
			if i+1 >= len(args) {
				return
			}
			g := f.with(link{"runner", "su"}).with(link{"shell", "su -c"})
			g.child, g.bg = "su -c", false
			w.script(args[i+1:i+2], s, g)
			return
		}
		if v, ok := strings.CutPrefix(t, "--command="); ok {
			g := f.with(link{"runner", "su"}).with(link{"shell", "su -c"})
			g.child, g.bg = "su -c", false
			w.parseInto(v, s, g)
			return
		}
	}
}

// repoScript is set for a script of the repo, scanned on its own: a path whose file part is literal and ends in .sh, or a literal pattern of
// them, like $here/fixture-$cloud.sh, with a literal start and the .sh end
func (w *walker) repoScript(a *syntax.Word) bool {
	t := w.text(a)
	i := strings.LastIndex(t, "/")
	if i < 0 && strings.Contains(t, dynMark) {
		return false
	}
	file := t[i+1:]
	lit := placeholder.ReplaceAllString(file, "")
	if strings.Contains(file, dynMark) && (!strings.HasSuffix(file, ".sh") || strings.HasPrefix(file, dynMark)) {
		return false
	}
	return strings.HasSuffix(lit, ".sh") && len(lit) > 3 && !strings.ContainsAny(lit, " \t\n")
}

// goTargets is set for a make of only targets that run no cloud call of their own: the Go builds, and e2e-populate, whose script binds its CLIs
func goTargets(w *walker, args []*syntax.Word) bool {
	found := false
	for i := 0; i < len(args); i++ {
		switch t := w.text(args[i]); t {
		case "-C":
			i++
		case "-s":
		case "build", "plugin", "helm-plugin", "e2e-populate":
			found = true
		default:
			return false
		}
	}
	return found
}

// unreadRunners are programs that run a command the scan doesnt follow, refused wherever one is
var unreadRunners = map[string]bool{
	"chroot": true, "strace": true, "ltrace": true, "script": true, "runuser": true, "nsenter": true, "unshare": true, "systemd-run": true,
	"pkexec": true, "sg": true, "chronic": true, "ifne": true, "entr": true, "tmux": true, "screen": true, "faketime": true, "firejail": true,
	"dbus-run-session": true, "aws-vault": true, "direnv": true, "expect": true, "sem": true, "coproc": true,
}

// start finds where the command in a guard's or a wrap's arguments starts: after a --, else at the first word that is a CLI, a shell, a runner,
// a guard, a wrap or a function's own arguments, -1 when none is
// a wrap's words are read as written, never through a variable, since its first words are often a description or a name, like check's
func (w *walker) start(args []*syntax.Word, guard bool) int {
	for i, a := range args {
		if w.text(a) == "--" {
			return i + 1
		}
	}
	for i, a := range args {
		r := w.resolve(a)
		if r.posArg {
			return i
		}
		if !guard && strings.Contains(w.text(a), dynMark) && !r.cli {
			continue
		}
		if slices.Contains(cloudCLIs, r.name) || r.dyn != "" || isShell(r.name) || runnerSpecs[r.name] != nil || len(w.scan.wraps[r.name]) > 0 ||
			unreadRunners[r.name] || r.name == "busybox" || r.name == "su" ||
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
	case "sh", "bash", "dash", "zsh", "ksh", "mksh", "ash":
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
			if t := w.text(args[i]); !strings.Contains(t, dynMark) && strings.HasSuffix(t, ".sh") {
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

// startsCLI is set when a text starts with a cloud CLI's name, like "aws s3 ls", a command held in a variable
func startsCLI(t string) bool { return cliFirst.MatchString(t) }

// cliWord finds a cloud CLI's name as a word, and placeholder a placeholder of text
var (
	cliWord     = regexp.MustCompile(`\b(` + strings.Join(cloudCLIs, "|") + `)\b`)
	cliFirst    = regexp.MustCompile(`^\s*(\S*/)?(` + strings.Join(cloudCLIs, "|") + `)(\s|$)`)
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
		Chain: f.chain, Child: f.child, Func: f.fn, Background: f.bg, Stderr: f.err, Unbound: w.scan.unbound[w.name],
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
// any other word is one it cant read, so dynamic
func (w *walker) resolve(a *syntax.Word) word {
	t := w.text(a)
	if !strings.Contains(t, dynMark) {
		return word{name: path.Base(t), path: strings.Contains(t, "/")}
	}
	if m := regexp.MustCompile(`^` + dynMark + `[0-9]+__$`).FindString(t); m != "" {
		return w.resolvePart(w.dyn[m], 0)
	}
	// a word with a placeholder and a literal tail, like $dir/helm
	if i := strings.LastIndex(t, "/"); i >= 0 && !strings.Contains(t[i:], dynMark) && t[i+1:] != "" {
		return word{name: t[i+1:], path: true}
	}
	return word{dyn: "the command word " + w.undyn(t) + " cant be read"}
}

// cliNamed finds a variable named for a cloud CLI, like helm3, kubectl_bin or AWS_CLI
var cliNamed = regexp.MustCompile(`(^|_)(` + strings.Join(cloudCLIs, "|") + `)([0-9]*|_?(bin|cmd|cli|exe|path))$`)

// resolvePart reads a command word's one part it couldn't read as text: a variable whose every value in the script is one program, a lookup,
// else it is dynamic
func (w *walker) resolvePart(p syntax.WordPart, depth int) word {
	var b strings.Builder
	syntax.NewPrinter().Print(&b, p)
	dyn := word{dyn: "the command word " + b.String() + " cant be read"}
	switch p := p.(type) {
	case *syntax.DblQuoted:
		if len(p.Parts) == 1 {
			return w.resolvePart(p.Parts[0], depth)
		}
	case *syntax.ParamExp:
		if p.Param == nil || p.Excl || p.Length || p.Width || p.Index != nil || p.Repl != nil || p.Names != 0 {
			if p.Param != nil && (p.Param.Value == "@" || p.Param.Value == "*") && p.Index == nil && !p.Excl && !p.Length {
				// "${@:2}", the arguments from the second
				return word{posArg: true}
			}
			if p.Param != nil {
				dyn.cli = slices.ContainsFunc(w.vars[p.Param.Value], func(v *syntax.Word) bool { return startsCLI(w.text(v)) })
			}
			return dyn
		}
		v := p.Param.Value
		if v == "@" || v == "*" || number.MatchString(v) {
			return word{posArg: true}
		}
		if v == "SHELL" || v == "BASH" {
			return word{name: "bash", path: true}
		}
		if p.Exp != nil {
			switch p.Exp.Op {
			case syntax.DefaultUnset, syntax.DefaultUnsetOrNull, syntax.AssignUnset, syntax.AssignUnsetOrNull, syntax.ErrorUnset, syntax.ErrorUnsetOrNull:
			default:
				return dyn
			}
		}
		var vals []*syntax.Word
		if p.Exp != nil && p.Exp.Word != nil && p.Exp.Op != syntax.ErrorUnset && p.Exp.Op != syntax.ErrorUnsetOrNull {
			vals = append(vals, p.Exp.Word)
		}
		if own := w.fvars[w.fn][v]; len(own) > 0 {
			vals = append(vals, own...)
		} else {
			vals = append(vals, w.vars[v]...)
		}
		if len(vals) == 0 {
			if m := cliNamed.FindStringSubmatch(strings.ToLower(v)); m != nil {
				return word{dyn: "$" + v + " is named for " + m[2] + " and isnt set in the script", cli: true}
			}
			dyn.dyn = "$" + v + " isnt set in the script"
			return dyn
		}
		pos := 0
		var cands []string
		for _, val := range vals {
			if positional(val) || w.positionalOne(val) {
				pos++
				continue
			}
			c, ok := w.cands(val, depth)
			if !ok {
				dyn.dyn = "$" + v + " is set to " + w.raw(val) + ", which cant be read as one program"
				dyn.cli = startsCLI(w.text(val))
				return dyn
			}
			cands = append(cands, c...)
		}
		if pos == len(vals) {
			// a variable set to the function's own arguments, like local cmd=$1
			return word{posArg: true}
		}
		if pos > 0 {
			dyn.dyn = "$" + v + " is set to a function's argument in one place and a program in another"
			return dyn
		}
		for _, c := range cands {
			if slices.Contains(cloudCLIs, c) {
				return word{name: c, path: true}
			}
		}
		return word{name: cands[0], path: true}
	case *syntax.CmdSubst:
		if n, ok := lookupOf(p); ok {
			return word{name: n, path: true}
		}
	}
	return dyn
}

// positionalOne is set when a word is a single positional parameter, like $1 or "$2"
func (w *walker) positionalOne(a *syntax.Word) bool {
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
	return ok && p.Param != nil && number.MatchString(p.Param.Value) && p.Exp == nil && p.Index == nil
}

// cands returns the program names a variable's value is, its literal base, the base of its literal tail after a slash, a default's or a
// lookup's, not ok when a value isnt one program, like "aws s3 ls" or $(get_cli)
func (w *walker) cands(v *syntax.Word, depth int) ([]string, bool) {
	if depth > 4 {
		return nil, false
	}
	if l := w.text(v); !strings.Contains(l, dynMark) {
		if l == "" || strings.ContainsAny(l, " \t\n") {
			return nil, false
		}
		return []string{path.Base(l)}, true
	}
	if n := len(v.Parts); n > 0 {
		if l, ok := v.Parts[n-1].(*syntax.Lit); ok && strings.Contains(l.Value, "/") && !strings.HasSuffix(l.Value, "/") {
			return []string{path.Base(l.Value)}, true
		}
	}
	if len(v.Parts) == 1 {
		p := v.Parts[0]
		if q, ok := p.(*syntax.DblQuoted); ok && len(q.Parts) == 1 {
			p = q.Parts[0]
		}
		switch p := p.(type) {
		case *syntax.ParamExp:
			r := w.resolvePart(p, depth+1)
			if r.dyn == "" && !r.posArg {
				return []string{r.name}, true
			}
		case *syntax.CmdSubst:
			if n, ok := lookupOf(p); ok {
				return []string{n}, true
			}
		}
	}
	return nil, false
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

// runnerSpec is how a runner takes its words before the command it runs: its short flags with no value, with one, and with one only when
// attached, the same for its long flags, the words it takes after its flags (timeout's duration, flock's file), whether it takes VAR=value
// words, a -NUM flag (nice -5) or a lone -, and its flag whose value is a script, like flock -c and env -S
type runnerSpec struct {
	short, shortVal, shortOpt string
	long, longVal, longOpt    []string
	pos                       int
	assigns, bound, num, dash bool
	script, scriptLong        string
}

// runnerSpecs are the runners and how each takes its words
var runnerSpecs = map[string]*runnerSpec{
	"env": {short: "i0v", shortVal: "uCPa", script: "-S", scriptLong: "--split-string", assigns: true, dash: true,
		long: []string{"--ignore-environment", "--null", "--debug", "--list-signal-handling"}, longVal: []string{"--unset", "--chdir", "--argv0"},
		longOpt: []string{"--block-signal", "--default-signal", "--ignore-signal"}},
	"exec":    {short: "cl", shortVal: "a"},
	"builtin": {},
	"nohup":   {},
	"setsid":  {short: "cfw", long: []string{"--ctty", "--fork", "--wait"}},
	"time": {short: "apqvlh", shortVal: "of", long: []string{"--append", "--portability", "--quiet", "--verbose"},
		longVal: []string{"--output", "--format"}},
	"watch": {short: "gtbecxpwr", shortVal: "nq", shortOpt: "d", longVal: []string{"--interval", "--equexit"},
		long:    []string{"--chgexit", "--no-title", "--beep", "--errexit", "--color", "--exec", "--precise", "--no-wrap", "--no-rerun"},
		longOpt: []string{"--differences"}},
	"nice":   {shortVal: "n", longVal: []string{"--adjustment"}, num: true},
	"ionice": {short: "t", shortVal: "cnp", long: []string{"--ignore"}, longVal: []string{"--class", "--classdata", "--pid"}},
	"stdbuf": {shortVal: "ioe", longVal: []string{"--input", "--output", "--error"}},
	"sudo": {short: "AbEeHiKklnPSsVv", shortVal: "CDghpRrTtUu",
		long: []string{"--askpass", "--background", "--preserve-env", "--edit", "--set-home", "--login", "--remove-timestamp", "--reset-timestamp",
			"--list", "--non-interactive", "--preserve-groups", "--stdin", "--shell", "--validate"},
		longVal: []string{"--close-from", "--chdir", "--group", "--host", "--prompt", "--chroot", "--role", "--type", "--command-timeout", "--other-user", "--user"},
		assigns: true},
	"doas":    {short: "nsL", shortVal: "uC"},
	"chrt":    {short: "abdfiomrRv", pos: 1, long: []string{"--all-tasks", "--batch", "--deadline", "--fifo", "--idle", "--other", "--rr", "--reset-on-fork", "--verbose"}},
	"taskset": {short: "ac", pos: 1, long: []string{"--all-tasks", "--cpu-list"}},
	"flock": {short: "sxeunoF", shortVal: "Ew", script: "-c", scriptLong: "--command", pos: 1,
		long:    []string{"--shared", "--exclusive", "--unlock", "--nb", "--nonblock", "--close", "--no-fork", "--verbose"},
		longVal: []string{"--conflict-exit-code", "--timeout", "--wait"}},
	"unbuffer":   {short: "p"},
	"caffeinate": {short: "dimsu", shortVal: "tw"},
	"parallel":   {short: "kqvX0", shortVal: "jPnNSI", long: []string{"--keep-order", "--line-buffer", "--null"}, longVal: []string{"--jobs", "--delay", "--max-args"}},
	"xargs": {short: "0oprtx", shortVal: "EIJLnPRSsda", shortOpt: "eil",
		long:    []string{"--null", "--open-tty", "--interactive", "--no-run-if-empty", "--verbose", "--exit", "--show-limits"},
		longVal: []string{"--arg-file", "--delimiter", "--max-args", "--max-procs", "--max-chars", "--process-slot-var"},
		longOpt: []string{"--eof", "--replace", "--max-lines"}},
	"timeout":  {short: "vfp", shortVal: "sk", pos: 1, bound: true, long: []string{"--preserve-status", "--foreground", "--verbose"}, longVal: []string{"--signal", "--kill-after"}},
	"gtimeout": {short: "v", shortVal: "sk", pos: 1, bound: true, long: []string{"--preserve-status", "--foreground", "--verbose"}, longVal: []string{"--signal", "--kill-after"}},
}

// runnerWords is what a runner's words are: the command after them, the script of its script flag, whether watch's -x is set, and a flag
// it cant read
type runnerWords struct {
	rest   []*syntax.Word
	script *string
	exec   bool
	bad    string
}

// assignWord finds a VAR=value word
var assignWord = regexp.MustCompile(`^[A-Za-z_][A-Za-z_0-9]*=`)

// skip reads a runner's flags, its VAR=value words and its positional words, and returns what follows them
func (sp *runnerSpec) skip(w *walker, args []*syntax.Word) runnerWords {
	var out runnerWords
	str := func(t string) runnerWords { out.script = &t; return out }
	i := 0
flags:
	for i < len(args) {
		t := w.text(args[i])
		switch {
		case t == "--":
			i++
			break flags
		case t == "-":
			if !sp.dash {
				break flags
			}
			i++
		case strings.HasPrefix(t, "-") && strings.Contains(t, dynMark):
			out.bad = w.raw(args[i])
			return out
		case strings.HasPrefix(t, "--"):
			name, val, attached := strings.Cut(t, "=")
			switch {
			case sp.scriptLong != "" && name == sp.scriptLong:
				if attached {
					return str(val)
				}
				if i+1 < len(args) {
					return str(w.text(args[i+1]))
				}
				return out
			case slices.Contains(sp.longVal, name):
				if !attached {
					i++
				}
			case slices.Contains(sp.long, name), slices.Contains(sp.longOpt, name):
				out.exec = out.exec || name == "--exec"
			default:
				out.bad = t
				return out
			}
			i++
		case len(t) > 1 && t[0] == '-':
			if sp.num && number.MatchString(t[1:]) {
				i++
				continue
			}
			for j := 1; j < len(t); j++ {
				c := t[j]
				switch {
				case sp.script != "" && c == sp.script[1]:
					if j+1 < len(t) {
						return str(t[j+1:])
					}
					if i+1 < len(args) {
						return str(w.text(args[i+1]))
					}
					return out
				case strings.IndexByte(sp.shortVal, c) >= 0:
					if j+1 == len(t) {
						i++
					}
					j = len(t)
				case strings.IndexByte(sp.shortOpt, c) >= 0:
					j = len(t)
				case strings.IndexByte(sp.short, c) >= 0:
					out.exec = out.exec || c == 'x'
				default:
					out.bad = t
					return out
				}
			}
			i++
		case sp.assigns && assignWord.MatchString(t):
			i++
		default:
			break flags
		}
	}
	i += sp.pos
	if i > len(args) {
		i = len(args)
	}
	// flock takes its -c after its file
	if sp.script == "-c" && i+1 < len(args) && (w.text(args[i]) == "-c" || w.text(args[i]) == sp.scriptLong) {
		return str(w.text(args[i+1]))
	}
	out.rest = args[i:]
	return out
}

// readFile returns a file's text
func readFile(f string) (string, error) {
	b, err := os.ReadFile(f)
	return string(b), err
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

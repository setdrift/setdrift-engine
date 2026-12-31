// the door, the Bouncer, a glance at every test for the tells of one that can't be trusted, each a fast static scan with a one-line reason
// a test a pull request adds or changes must pass it, a test older than it is in bouncer.tsv with what it fails, the to-do list for earning its seat

package testguard

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// doorChecks are the door's checks, by name, each with the one-line reason a test showing it fails the door
var doorChecks = map[string]string{
	"unseeded": "reads random input no seed fixes, so two runs read different input",
	"sleep":    "sleeps on the wall clock, which a busy runner stretches, so the result depends on the machine's load",
	"port":     "listens on a fixed TCP port, which another test or process on the runner can hold",
	"internet": "calls a real host on the internet, which can be down, slow or changed",
	"write":    "writes outside t.TempDir, so a run leaves files that change the next one",
	"noassert": "has no assertion and passes nothing t to a helper, so it can't fail on wrong output",
	"skip":     "skips every time, so it never runs",
	"global":   "changes the environment, working folder or a package variable with no cleanup, so the next test sees it",
	"shell":    "a shell test with no timeout, a hang holds the job until its time limit",
}

// doorAllowed are the tests, by file:test:check, that show a check's tell but where the tell misreads them, each with why
// it's for a heuristic that misfires, a test that really has the problem gets fixed
var doorAllowed = map[string]string{}

// writeBouncer writes bouncer.tsv from the tests as they are, run once when the Bouncer started, go test ./internal/testguard -run '^TestDoor$' -bouncer-write
// running it again would let every test failing the door in, so it refuses once the file has rows
var writeBouncer = flag.Bool("bouncer-write", false, "write bouncer.tsv, the tests older than the Bouncer")

// doorFinding is one test showing one check's tell, by its package folder, test, check and where, a blank check records the test itself
// sum is a fingerprint of the test's source, so a pull request changing the test changes it, and allowed names an older list the finding is on, like unseededAllowed
type doorFinding struct{ dir, test, check, where, sum, allowed string }

// key gives back a finding's package and test, the way bouncer.tsv names it
func (f doorFinding) key() string { return f.dir + " " + f.test }

// bouncerFile is the list of tests older than the Bouncer, beside this file
const bouncerFile = "bouncer.tsv"

// check that every test a pull request adds or changes passes the door, the Bouncer
// a test older than it, in bouncer.tsv with the checks it failed and its fingerprint, keeps its seat until a pull request changes it, then it passes like a new one
func TestDoor(t *testing.T) {
	root := repoRoot(t)
	all := doorScan(t, root)
	if *writeBouncer {
		writeBouncerFile(t, all)
		return
	}
	rows := readBouncer(t)
	t.Logf("the Bouncer started %s", bouncerSince(root))
	older := map[string]bool{}
	for _, r := range rows {
		for _, c := range strings.Split(r.checks, ",") {
			if c != "" {
				older[r.dir+" "+r.test+" "+c+" "+r.sum] = true
			}
		}
	}
	for _, f := range all {
		if f.check == "" || f.allowed != "" || older[f.key()+" "+f.check+" "+f.sum] {
			continue
		}
		t.Errorf("%s %s at %s %s, a test a pull request adds or changes passes the Bouncer, fix it", f.dir, f.test, f.where, doorChecks[f.check])
	}
}

// bouncerRow is one test older than the Bouncer, by its package folder and test, the checks it failed then, comma separated, whether it guards secrets, and its fingerprint
type bouncerRow struct{ dir, test, checks, security, sum string }

// bouncerSince gives back when the Bouncer started, the commit time of the commit on main that added bouncer.tsv, which the squash merge of its pull request made
// on a branch where main doesnt have the file yet it's now, and a clone without main's history can't tell, it only reports, nothing is judged by it
func bouncerSince(root string) string {
	const path = "internal/testguard/" + bouncerFile
	git := func(args ...string) (string, error) {
		out, err := exec.Command("git", append([]string{"-C", root}, args...)...).Output()
		return strings.TrimSpace(string(out)), err
	}
	if out, err := git("rev-parse", "--is-shallow-repository"); err != nil || out != "false" {
		return "unknown, this clone doesnt have main's history"
	}
	for _, main := range []string{"origin/main", "main"} {
		if _, err := git("cat-file", "-e", main+":"+path); err != nil {
			continue
		}
		out, err := git("log", "--diff-filter=A", "--format=%cI", main, "--", path)
		if lines := strings.Split(out, "\n"); err == nil && out != "" {
			return lines[len(lines)-1]
		}
	}
	return "now, " + time.Now().UTC().Format(time.RFC3339) + ", main doesnt have " + bouncerFile + " yet"
}

// readBouncer reads bouncer.tsv's rows
func readBouncer(t *testing.T) []bouncerRow {
	t.Helper()
	b, err := os.ReadFile(bouncerFile)
	if err != nil {
		t.Fatal(err)
	}
	var rows []bouncerRow
	for i, line := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "package\t") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 5 {
			t.Fatalf("%s:%d has %d fields, want package, test, checks, security, sum", bouncerFile, i+1, len(f))
		}
		rows = append(rows, bouncerRow{f[0], f[1], f[2], f[3], f[4]})
	}
	return rows
}

// writeBouncerFile writes one row per test, with the checks it fails, its security flag, and its fingerprint when it fails any, the security rows first
func writeBouncerFile(t *testing.T, all []doorFinding) {
	t.Helper()
	if rows := readBouncer(t); len(rows) > 0 {
		t.Fatalf("%s already has rows, writing it again would let every failing test in", bouncerFile)
	}
	type acc struct {
		row    bouncerRow
		checks []string
	}
	byKey := map[string]*acc{}
	var keys []string
	for _, f := range all {
		a := byKey[f.key()]
		if a == nil {
			a = &acc{row: bouncerRow{dir: f.dir, test: f.test, security: "no"}}
			if securityDir(f.dir, f.where) {
				a.row.security = "yes"
			}
			byKey[f.key()] = a
			keys = append(keys, f.key())
		}
		if f.check != "" {
			c := f.check
			if f.allowed != "" {
				c += "(allowed " + f.allowed + ")"
			}
			a.checks = append(a.checks, c)
		}
		if f.sum != "" {
			a.row.sum = f.sum
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := byKey[keys[i]], byKey[keys[j]]
		ra, rb := rank(a.row.security, len(a.checks)), rank(b.row.security, len(b.checks))
		if ra != rb {
			return ra < rb
		}
		return keys[i] < keys[j]
	})
	var b strings.Builder
	b.WriteString("# the tests older than the Bouncer, one a row, each keeps its seat until a pull request changes it, then it passes the door like a new test, internal/testguard's TestDoor\n")
	b.WriteString("# checks are the door checks it failed when the Bouncer started, the to-do list for evaluating it, security rows first, then the ones failing a check\n")
	b.WriteString("# sum is a fingerprint of the test's source, a change to the test changes it, written only for a test failing a check\n")
	b.WriteString("# the Bouncer started when the commit adding this file landed on main, TestDoor prints the time\n")
	b.WriteString("package\ttest\tchecks\tsecurity\tsum\n")
	for _, k := range keys {
		a := byKey[k]
		a.row.checks = strings.Join(a.checks, ",")
		if a.row.checks == "" {
			a.row.sum = ""
		}
		b.WriteString(strings.Join([]string{a.row.dir, a.row.test, a.row.checks, a.row.security, a.row.sum}, "\t") + "\n")
	}
	if err := os.WriteFile(bouncerFile, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// rank orders the to-do list, security tests failing a check, other tests failing one, then the rest
func rank(security string, failed int) int {
	switch {
	case failed > 0 && security == "yes":
		return 0
	case failed > 0:
		return 1
	}
	return 2
}

// securityDirs are the packages whose tests guard secret redaction, export or the gatekeeper, never just dropped from coverage
var securityDirs = []string{"pkg/redact", "internal/redactparity", "internal/gatekeeper", "cmd/gatekeeper", "internal/secretbar", "test/e2e/redactor"}

// securityDir tells if a test guards secrets, by its package, a secret test file anywhere, or an export test file in the CLI
func securityDir(dir, where string) bool {
	for _, d := range securityDirs {
		if dir == d || strings.HasPrefix(dir, d+"/") {
			return true
		}
	}
	file := filepath.Base(strings.SplitN(where, ":", 2)[0])
	return strings.HasPrefix(file, "secret") || dir == "cmd/setdrift" && (strings.HasPrefix(file, "export") || strings.HasPrefix(file, "hidekeys"))
}

// check that each door check catches its tell in a small package written here, and passes the same test written the right way
// a check that stops catching its tell lets every test showing it through the door, so each is proven on one bad and one good test
func TestDoorCatchesEachTell(t *testing.T) {
	dir := t.TempDir()
	src := `package bad

import (
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var shared = 1

func TestSleeps(t *testing.T) { time.Sleep(time.Millisecond); t.Fatal("x") }

func TestSleepsInSubtest(t *testing.T) {
	for range 2 {
		t.Run("a", func(t *testing.T) { time.Sleep(time.Millisecond); t.Fatal("x") })
	}
}

func TestPort(t *testing.T) { l, _ := net.Listen("tcp", "127.0.0.1:8080"); l.Close(); t.Fatal("x") }

func TestInternet(t *testing.T) { _, _ = http.Get("https://api.github.com/zen"); t.Fatal("x") }

func TestWrite(t *testing.T) { _ = os.WriteFile(filepath.Join(os.TempDir(), "x"), nil, 0o600); t.Fatal("x") }

func TestNoAssert(t *testing.T) { _ = 1 + 1 }

func TestSkip(t *testing.T) { t.Skip("later"); t.Fatal("x") }

func TestGlobal(t *testing.T) { shared = 2; os.Setenv("A", "b"); t.Fatal("x") }

func TestUnseeded(t *testing.T) { if rand.IntN(2) == 0 { t.Fatal("x") } }

func TestGood(t *testing.T) {
	old := shared
	shared = 2
	t.Cleanup(func() { shared = old })
	t.Setenv("A", "b")
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	if testing.Short() {
		t.Skip("short")
	}
	r := rand.New(rand.NewPCG(1, 2))
	if err := os.WriteFile(filepath.Join(t.TempDir(), "x"), []byte{byte(r.IntN(9))}, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Run("sub", func(t *testing.T) { check(t) })
	for i := 0; i < 3 && l == nil; i++ {
		time.Sleep(time.Millisecond)
	}
	_ = func() { time.Sleep(time.Millisecond) }
}

func check(t *testing.T) { t.Helper() }
`
	if err := os.MkdirAll(filepath.Join(dir, "bad"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bad", "bad_test.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hang-test.sh"), []byte("#!/usr/bin/env bash\nread -r x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bounded-test.sh"), []byte("#!/usr/bin/env bash\ntimeout 5 read -r x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, f := range doorScan(t, dir) {
		if f.check != "" {
			got[f.test+" "+f.check] = true
		}
	}
	want := []string{"TestSleeps sleep", "TestSleepsInSubtest sleep", "TestPort port", "TestInternet internet", "TestWrite write", "TestNoAssert noassert", "TestSkip skip", "TestGlobal global", "TestUnseeded unseeded", "hang-test.sh shell"}
	for _, w := range want {
		if !got[w] {
			t.Errorf("the door missed %s", w)
		}
		delete(got, w)
	}
	for k := range got {
		t.Errorf("the door failed %s, which it shouldn't", k)
	}
	for check := range doorChecks {
		found := false
		for _, w := range want {
			found = found || strings.HasSuffix(w, " "+check)
		}
		if !found {
			t.Errorf("door check %s has no tell proven here", check)
		}
	}
}

// repoRoot gives back the repository's root, two folders up, where go.mod is
func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("no go.mod at %s: %v", root, err)
	}
	return root
}

// doorScan runs every check over the repository's Go tests and shell tests, and gives back one record per test and one per check it fails, less doorAllowed, sorted
func doorScan(t *testing.T, root string) []doorFinding {
	t.Helper()
	byDir := map[string][]string{}
	var shells []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); path != root && (name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		switch {
		case strings.HasSuffix(path, ".go"):
			byDir[filepath.Dir(path)] = append(byDir[filepath.Dir(path)], path)
		case strings.HasSuffix(path, "-test.sh") || strings.HasSuffix(path, "_test.sh"):
			shells = append(shells, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var found []doorFinding
	dirs := make([]string, 0, len(byDir))
	for dir := range byDir {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	for _, dir := range dirs {
		rel := relSlash(root, dir)
		fs := goDoor(t, root, rel, byDir[dir])
		found = append(found, fs...)
		sums := map[string]string{}
		for _, f := range fs {
			sums[f.key()] = f.sum
		}
		var tests []string
		for _, p := range byDir[dir] {
			if strings.HasSuffix(p, "_test.go") {
				tests = append(tests, p)
			}
		}
		for _, r := range unseeded(t, root, tests) {
			f := doorFinding{dir: rel, test: r.fn, check: "unseeded", where: r.file + ":" + r.line, sum: sums[rel+" "+r.fn]}
			if a, ok := unseededAllowed[r.file]; ok {
				f.allowed = a.owner + " until " + a.until
			}
			found = append(found, f)
		}
	}
	for _, p := range shells {
		found = append(found, shellDoor(t, root, p)...)
	}
	var out []doorFinding
	for _, f := range found {
		if _, ok := doorAllowed[strings.SplitN(f.where, ":", 2)[0]+":"+f.test+":"+f.check]; ok {
			continue
		}
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].key() != out[j].key() {
			return out[i].key() < out[j].key()
		}
		return out[i].check < out[j].check
	})
	return out
}

// relSlash gives back a path relative to the root, with forward slashes
func relSlash(root, path string) string {
	rel, _ := filepath.Rel(root, path)
	return filepath.ToSlash(rel)
}

// goDoor parses one folder's Go files and runs the checks over each test function in its _test.go files, one finding per test and check
func goDoor(t *testing.T, root, dir string, paths []string) []doorFinding {
	t.Helper()
	fset := token.NewFileSet()
	type parsed struct {
		rel  string
		file *ast.File
	}
	var files []parsed
	// the package-level variables of each package in the folder, by package name, a test assigning one changes state the next test sees
	pkgVars := map[string]map[string]bool{}
	pkgSpecs := map[*ast.ValueSpec]bool{}
	srcs := map[string][]byte{}
	for _, path := range paths {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, path, src, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		srcs[relSlash(root, path)] = src
		pkg := strings.TrimSuffix(file.Name.Name, "_test")
		if pkgVars[pkg] == nil {
			pkgVars[pkg] = map[string]bool{}
		}
		for _, decl := range file.Decls {
			if gd, ok := decl.(*ast.GenDecl); ok && gd.Tok == token.VAR {
				for _, spec := range gd.Specs {
					vs := spec.(*ast.ValueSpec)
					pkgSpecs[vs] = true
					// an external test package sees only the exported ones, through export_test.go or the package itself
					for _, n := range vs.Names {
						pkgVars[pkg][n.Name] = true
					}
				}
			}
		}
		if strings.HasSuffix(path, "_test.go") {
			files = append(files, parsed{relSlash(root, path), file})
		}
	}
	var out []doorFinding
	for _, p := range files {
		names := importNames(p.file)
		vars := pkgVars[strings.TrimSuffix(p.file.Name.Name, "_test")]
		for _, decl := range p.file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") || fn.Name.Name == "TestMain" {
				continue
			}
			at := func(n ast.Node) string { return p.rel + ":" + strconv.Itoa(fset.Position(n.Pos()).Line) }
			hits := map[string]string{}
			hit := func(check string, n ast.Node) {
				if _, ok := hits[check]; !ok {
					hits[check] = at(n)
				}
			}
			tName := paramName(fn)
			asserts, cleans := false, false
			var stack []ast.Node
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if n == nil {
					stack = stack[:len(stack)-1]
					return true
				}
				stack = append(stack, n)
				switch n := n.(type) {
				case *ast.DeferStmt:
					cleans = true
				case *ast.CallExpr:
					pkg, name := callName(n, names)
					switch {
					case pkg == "time" && name == "Sleep" && !pollOrWork(stack[:len(stack)-1]):
						hit("sleep", n)
					case pkg == "net" && (name == "Listen" || name == "ListenPacket") && len(n.Args) == 2 && fixedPort(n.Args[1]),
						pkg == "net/http" && (name == "ListenAndServe" || name == "ListenAndServeTLS") && len(n.Args) > 0 && fixedPort(n.Args[0]),
						pkg == "crypto/tls" && name == "Listen" && len(n.Args) > 1 && fixedPort(n.Args[1]):
						hit("port", n)
					case pkg == "net/http" && (name == "Get" || name == "Head" || name == "Post" || name == "PostForm" || name == "NewRequest" || name == "NewRequestWithContext"),
						pkg == "net" && strings.HasPrefix(name, "Dial") || pkg == "net" && strings.HasPrefix(name, "Lookup"):
						for _, a := range n.Args {
							if internetHost(a) {
								hit("internet", n)
							}
						}
					case pkg == "os" && (name == "WriteFile" || name == "Create" || name == "Mkdir" || name == "MkdirAll" || name == "OpenFile") && len(n.Args) > 0 && outsideTemp(n.Args[0], names) && !underUpdate(stack):
						hit("write", n)
					case pkg == "os" && (name == "Setenv" || name == "Unsetenv" || name == "Chdir" || name == "Clearenv"):
						hit("global", n)
					}
					if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
						if id, ok := sel.X.(*ast.Ident); ok && tName != "" && id.Name == tName {
							switch sel.Sel.Name {
							case "Error", "Errorf", "Fatal", "Fatalf", "Fail", "FailNow":
								asserts = true
							case "Cleanup":
								cleans = true
							case "Skip", "Skipf", "SkipNow":
								// a skip straight in the test's body, under no condition, skips every run
								if len(stack) >= 3 {
									if _, ok := stack[len(stack)-3].(*ast.BlockStmt); ok && stack[len(stack)-3] == fn.Body {
										hit("skip", n)
									}
								}
							}
						}
					}
					// a call handed the test's t, a helper or a subtest's closure, may assert for it, and a func literal's own t is checked inside it
					for _, a := range n.Args {
						if id, ok := a.(*ast.Ident); ok && tName != "" && id.Name == tName {
							asserts = true
						}
						if _, ok := a.(*ast.FuncLit); ok {
							asserts = asserts || funcLitAsserts(a.(*ast.FuncLit))
						}
					}
					if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "panic" {
						asserts = true
					}
				case *ast.AssignStmt:
					if n.Tok != token.ASSIGN {
						break
					}
					for _, l := range n.Lhs {
						switch l := l.(type) {
						case *ast.Ident:
							if vars[l.Name] && (l.Obj == nil || isPkgSpec(l.Obj, pkgSpecs)) {
								hit("global", n)
							}
						case *ast.SelectorExpr:
							// another package's exported variable, pkg.Var = value
							if id, ok := l.X.(*ast.Ident); ok && id.Obj == nil && names[id.Name] != "" && ast.IsExported(l.Sel.Name) {
								hit("global", n)
							}
						}
					}
				}
				return true
			})
			if !asserts {
				hit("noassert", fn)
			}
			if cleans {
				delete(hits, "global")
			}
			src := srcs[p.rel][fset.Position(fn.Pos()).Offset:fset.Position(fn.End()).Offset]
			sum := fingerprint(src)
			out = append(out, doorFinding{dir: dir, test: fn.Name.Name, where: at(fn), sum: sum})
			for check, where := range hits {
				out = append(out, doorFinding{dir: dir, test: fn.Name.Name, check: check, where: where, sum: sum})
			}
		}
	}
	return out
}

// pollOrWork tells if a sleep is a poll's pause, inside a loop that checks again, or work the test hands a server or a timer, inside a func literal that isnt a subtest
// either way the result doesn't hinge on how long it slept, a sleep straight in a test or subtest is a wait that hopes the other side is done
func pollOrWork(stack []ast.Node) bool {
	for i := len(stack) - 1; i >= 0; i-- {
		switch n := stack[i].(type) {
		case *ast.ForStmt, *ast.RangeStmt:
			return true
		case *ast.FuncLit:
			return !funcLitAsserts(n)
		}
	}
	return false
}

// paramName gives back the name of a test's *testing.T, blank when it has none it can use
func paramName(fn *ast.FuncDecl) string {
	if fn.Type.Params == nil || len(fn.Type.Params.List) == 0 || len(fn.Type.Params.List[0].Names) == 0 {
		return ""
	}
	if n := fn.Type.Params.List[0].Names[0].Name; n != "_" {
		return n
	}
	return ""
}

// funcLitAsserts tells if a func literal handed to a call takes a *testing.T or testing.TB of its own, a subtest whose t asserts there
func funcLitAsserts(f *ast.FuncLit) bool {
	for _, p := range f.Type.Params.List {
		if s, ok := p.Type.(*ast.StarExpr); ok {
			if sel, ok := s.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "T" {
				return true
			}
		}
		if sel, ok := p.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "TB" {
			return true
		}
	}
	return false
}

// callName gives back a call's package path and function name, blank when it isnt a call of an imported package's function
func callName(call *ast.CallExpr, names map[string]string) (string, string) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", ""
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || id.Obj != nil {
		return "", ""
	}
	return names[id.Name], sel.Sel.Name
}

// isPkgSpec tells if an identifier's object is declared by a package-level var
func isPkgSpec(obj *ast.Object, specs map[*ast.ValueSpec]bool) bool {
	vs, ok := obj.Decl.(*ast.ValueSpec)
	return ok && specs[vs]
}

// portLit finds a literal address with a port that isnt 0, like "127.0.0.1:8080" or ":9443"
var portLit = regexp.MustCompile(`:([0-9]{2,5})$`)

// fixedPort tells if an address argument is a string literal with a fixed port, port 0 asks the system for a free one
func fixedPort(e ast.Expr) bool {
	s, ok := stringLit(e)
	if !ok {
		return false
	}
	m := portLit.FindStringSubmatch(s)
	return m != nil && strings.Trim(m[1], "0") != ""
}

// stringLit gives back a string literal's value
func stringLit(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

// localHost finds the hosts that never leave the machine or are reserved for examples and tests, RFC 2606 and 6761
var localHost = regexp.MustCompile(`^(localhost|127\.[0-9.]+|\[::1\]|::1|0\.0\.0\.0|.*\.(invalid|test|example|localhost|local|internal)|(.*\.)?example\.(com|org|net))$`)

// internetHost tells if an argument is a literal URL or host:port naming a host outside the machine
func internetHost(e ast.Expr) bool {
	s, ok := stringLit(e)
	if !ok {
		return false
	}
	host := s
	if i := strings.Index(host, "://"); i >= 0 {
		host = host[i+3:]
	} else if !strings.Contains(host, ".") || !strings.Contains(host, ":") {
		// a dial or lookup's network name, tcp or udp, or a bare word
		return false
	}
	host = strings.SplitN(host, "/", 2)[0]
	if h, _, ok := strings.Cut(host, ":"); ok && !strings.HasPrefix(host, "[") {
		host = h
	}
	return host != "" && !localHost.MatchString(host)
}

// outsideTemp tells if a path written to is plainly outside the test's temp folder, a literal path, os.TempDir, or a join that starts with either
// a path held in a variable is taken as the test's own, the glance can't follow it
func outsideTemp(e ast.Expr, names map[string]string) bool {
	if call, ok := e.(*ast.CallExpr); ok {
		pkg, name := callName(call, names)
		switch {
		case pkg == "os" && name == "TempDir":
			return true
		case pkg == "path/filepath" && name == "Join" && len(call.Args) > 0:
			return outsideTemp(call.Args[0], names)
		}
		return false
	}
	_, ok := stringLit(e)
	return ok
}

// underUpdate tells if a node sits under an if on an update flag, like -update, the golden files a run is asked to rewrite
func underUpdate(stack []ast.Node) bool {
	for _, n := range stack {
		if s, ok := n.(*ast.IfStmt); ok {
			found := false
			ast.Inspect(s.Cond, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && strings.Contains(strings.ToLower(id.Name), "update") {
					found = true
				}
				if lit, ok := n.(*ast.BasicLit); ok && strings.Contains(strings.ToUpper(lit.Value), "UPDATE") {
					found = true
				}
				return !found
			})
			if found {
				return true
			}
		}
	}
	return false
}

// shellTimeout finds a timeout in a shell test, the timeout command, a --timeout or --request-timeout flag, or a self-imposed deadline
var shellTimeout = regexp.MustCompile(`(^|[^A-Za-z_])(timeout|gtimeout)\s|--(request-)?timeout|TEST_DEADLINE`)

// fingerprint gives back a short hash of a test's source, line endings made one, so a checkout on Windows reads the same
func fingerprint(src []byte) string {
	h := sha256.Sum256([]byte(strings.ReplaceAll(string(src), "\r\n", "\n")))
	return hex.EncodeToString(h[:6])
}

// shellDoor checks a shell test has a timeout of its own, so a hang fails it rather than holding the job
func shellDoor(t *testing.T, root, path string) []doorFinding {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rel := relSlash(root, path)
	f := doorFinding{dir: filepath.ToSlash(filepath.Dir(rel)), test: filepath.Base(rel), where: rel + ":1", sum: fingerprint(b)}
	out := []doorFinding{f}
	if !shellTimeout.Match(b) {
		f.check = "shell"
		out = append(out, f)
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

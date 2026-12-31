// the door, the Bouncer, a glance at every test for the tells of one that can't be trusted, each a fast static scan with a one-line reason
// a test a pull request adds or changes must pass it, a test older than it is in bouncer.tsv with what it fails, the to-do list for earning its seat

package testguard

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// doorCheck is one of the door's checks, its name, the tell it looks for, why a test showing it fails, and how to pass it
type doorCheck struct{ name, tell, why, pass string }

// doorCheckList are the door's checks in the order docs/contributing/test-door.md lists them, the one source both the door and that page read
var doorCheckList = []doorCheck{
	{"unseeded", "random input no seed fixes, math/rand's global source, a clock seed, or crypto/rand with no `cryptotest.SetGlobalRandom`",
		"reads random input no seed fixes, so two runs read different input", "seed it with a constant, `rand.New(rand.NewPCG(1, n))`, or call `cryptotest.SetGlobalRandom(t, 1)` first"},
	{"sleep", "a `time.Sleep`, or a wait on `time.After` or a new timer outside a select, straight in a test or subtest, outside a poll loop or work handed to a server",
		"sleeps on the wall clock, which a busy runner stretches, so the result depends on the machine's load", "wait on a signal, a channel or a poll loop with a long deadline"},
	{"elapsed", "a read of elapsed time, `time.Since`, `time.Until`, `cputime.Thread`, `cputime.Process` or `testguard.Spent`, outside a log or error message, in a test that sets no `testguard.Within` budget, or any `cputime.Growth` or `testing.Benchmark`",
		"bounds its work by the time it took, which a busy runner stretches, so it fails under load and passes alone", "count the work with `testguard.Linear`, bound it with `testguard.Run`, or set the bound with `testguard.Within`"},
	{"port", "a listen on an address, a literal or a const or variable set to one, with a port other than 0",
		"listens on a fixed TCP port, which another test or process on the runner can hold", "listen on port 0, or use `httptest.NewServer`, and read the address back"},
	{"internet", "a URL or host, a literal or a const or variable set to one, in an HTTP call, dial or lookup that isn't local or reserved for examples",
		"calls a real host on the internet, which can be down, slow or changed", "serve the answer from `httptest`, or use an `example.com` or `.invalid` name"},
	{"write", "a write, create or mkdir on a path, a literal or a const or variable set to one, or `os.TempDir`, outside an if that asks for it, a golden `-update`, another flag or an env var",
		"writes outside t.TempDir, so a run leaves files that change the next one", "write under `t.TempDir()`"},
	{"noassert", "a test that never calls `t.Error`, `t.Fatal` or `t.Fail` and never hands `t` to a helper",
		"has no assertion and passes nothing t to a helper, so it can't fail on wrong output", "check the result and fail on a wrong one"},
	{"skip", "a `t.Skip` straight in the test's body, under no condition",
		"skips every time, so it never runs", "skip only under a condition, like a missing tool, or delete the test"},
	{"global", "`os.Setenv`, `os.Chdir` or a change to a package variable, an assignment, `++` or `+=`, or one to its entry or field, that no `defer`, `t.Cleanup`, `t.Setenv`, `t.Chdir` or restore function puts back",
		"changes the environment, working folder or a package variable with no cleanup, so the next test sees it", "use `t.Setenv` or `t.Chdir`, or put the old value back in `t.Cleanup`"},
	{"shell", "a shell test, a `-test.sh` or `_test.sh` file, that never mentions a timeout",
		"a shell test with no timeout, a hang holds the job until its time limit", "run it, or its slow steps, under `timeout`"},
}

// doorChecks are the door's checks, by name, each with the one-line reason a test showing it fails the door
var doorChecks = func() map[string]string {
	m := map[string]string{}
	for _, c := range doorCheckList {
		m[c.name] = c.why
	}
	return m
}()

// updateDoorDoc rewrites docs/contributing/test-door.md from doorCheckList, make docs runs it
var updateDoorDoc = flag.Bool("update", false, "rewrite docs/contributing/test-door.md from the door's checks")

// doorDoc is the page's path from the repository's root
const doorDoc = "docs/contributing/test-door.md"

// check that docs/contributing/test-door.md lists the door's checks as the code has them, so the page builders and reviewers read can't drift from what the door runs
func TestDoorDoc(t *testing.T) {
	path := filepath.Join(repoRoot(t), filepath.FromSlash(doorDoc))
	want := doorDocText()
	if *updateDoorDoc {
		if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(string(got), "\r\n", "\n") != want {
		t.Errorf("%s is out of date with the door's checks, run make docs", doorDoc)
	}
}

// doorDocText gives back the page, written from doorCheckList
func doorDocText() string {
	var b strings.Builder
	b.WriteString(`<!-- written by internal/testguard's TestDoorDoc from the door's checks, run make docs after changing them -->

# Test door

Every test a pull request adds or changes must pass the test door, also called the Bouncer. It's a few cheap checks that read the test's source in under a second, for the plain signs of a test that can't be trusted. Run ` + "`make door`" + ` before you push. The pre-push hook runs it too, once ` + "`make hooks`" + ` turns the hooks on.

A test that was already on main when the door started and fails a check is listed in [internal/testguard/bouncer.tsv](https://github.com/setdrift/setdrift-engine/blob/main/internal/testguard/bouncer.tsv). It keeps its place until a pull request changes its code. From then on it has to pass like a new test. A row comes out once its test passes, and the list only shrinks.

| Check | What it looks for | How to pass |
|---|---|---|
`)
	for _, c := range doorCheckList {
		b.WriteString("| " + c.name + " | " + c.tell + " | " + c.pass + " |\n")
	}
	b.WriteString("\nA check that misreads a test can be answered in `doorAllowed` in internal/testguard/door_test.go, with the reason, in the pull request.\n")
	b.WriteString("\nThe door reads a test and the helpers it calls in the same package, one call deep. It can't see what only shows when the test runs, like data races, map order, a time or memory budget set by the machine, or state left by an earlier test. The same-result-twice check catches those by running the changed tests twice.\n")
	return b.String()
}

// doorAllowed are the tests, by file:test:check, that show a check's tell but where the tell misreads them, each with why
// it's for a heuristic that misfires, a test that really has the problem gets fixed
var doorAllowed = map[string]string{
	// the redact gate's speed budgets measure speed on purpose, they skip unless scripts/redact-gate.sh sets their budget and runs them alone on one core
	"pkg/redact/speed_test.go:TestSpeedBudget:elapsed":     "the redact gate's speed budget, it skips unless SETDRIFT_SPEED_BUDGET is set",
	"pkg/redact/speed_test.go:TestSpeedConfigMaps:elapsed": "the redact gate's ConfigMap budget, it skips unless SETDRIFT_CONFIGMAP_BUDGET is set",
	// a hung CLI's child must be stopped by its deadline, wall time is the behavior under test, the 30 second bound is 15 times the 2 second deadline
	"test/e2e/groundtruth/lib_test.go:TestProbeCallsHaveADeadline:elapsed": "a deadline's own test, its bound is 15 times the deadline",
}

// writeBouncer writes bouncer.tsv from the tests as they are, run once when the Bouncer started, go test ./internal/testguard -run '^TestDoor$' -bouncer-write
// running it again would let every test failing the door in, so it refuses once the file has rows
var writeBouncer = flag.Bool("bouncer-write", false, "write bouncer.tsv, the tests older than the Bouncer")

// doorFinding is one test showing one check's tell, by its package folder, file, test, check and where, a blank check records the test itself
// sum is a fingerprint of the test's code, so a pull request changing the test changes it, and allowed names an older list the finding is on, like unseededAllowed
type doorFinding struct{ dir, file, test, check, where, sum, allowed string }

// key gives back a finding's file and test, the way bouncer.tsv names it, the file keeps apart two tests of one name behind different build tags
func (f doorFinding) key() string { return f.file + " " + f.test }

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
	t.Logf("the Bouncer started %s, %d older tests still fail a check", bouncerSince(root), len(rows))
	older := map[string]bool{}
	for _, r := range rows {
		for _, c := range strings.Split(r.checks, ",") {
			older[r.file+" "+r.test+" "+c+" "+r.sum] = true
		}
	}
	found := map[string]bool{}
	for _, f := range all {
		if f.check == "" {
			continue
		}
		k := f.key() + " " + f.check + " " + f.sum
		found[k] = true
		if f.allowed != "" || older[k] {
			continue
		}
		t.Errorf("%s %s at %s %s, a test a pull request adds or changes passes the Bouncer, fix it (docs/contributing/test-door.md)", f.file, f.test, f.where, doorChecks[f.check])
	}
	// the list only shrinks, a row whose test was fixed, changed or deleted comes out, so a revert can't win its seat back
	for k := range older {
		if !found[k] {
			t.Errorf("bouncer.tsv lists %s, which the door no longer finds, the test was fixed, changed or deleted, take it out", k)
		}
	}
}

// check that bouncer.tsv only shrinks against main's copy, every row in it is in main's, so a pull request can't let a test in by adding or editing a row
// make lint runs it with BOUNCER_BASE_REQUIRED=1, in CI's checks job, which has main's history, and fails there when main's copy can't be read, a shallow clone elsewhere skips it
func TestBouncerOnlyShrinks(t *testing.T) {
	required := os.Getenv("BOUNCER_BASE_REQUIRED") == "1"
	base, ok, err := baseBouncer(repoRoot(t))
	switch baseVerdict(required, ok, err) {
	case "fail":
		t.Fatalf("can't read main's %s: %v", bouncerFile, err)
	case "skip":
		t.Skipf("can't read main's %s here, make lint checks it: %v", bouncerFile, err)
	case "new":
		t.Logf("main doesnt have %s yet, this pull request adds it", bouncerFile)
		return
	}
	in := map[string]bool{}
	for _, r := range parseBouncer(t, base, "main's "+bouncerFile) {
		in[r.file+" "+r.test+" "+r.checks+" "+r.sum] = true
	}
	for _, r := range readBouncer(t) {
		if !in[r.file+" "+r.test+" "+r.checks+" "+r.sum] {
			t.Errorf("bouncer.tsv has %s %s %s %s, which main's copy doesnt, the list only shrinks, a test gets in by passing the door", r.file, r.test, r.checks, r.sum)
		}
	}
}

// baseVerdict says what the shrink check does with main's copy: fail when it's required and can't be read, as in CI, skip when it can't be read elsewhere, new when main doesnt have it yet, else check
func baseVerdict(required, ok bool, err error) string {
	switch {
	case err != nil && required:
		return "fail"
	case err != nil:
		return "skip"
	case !ok:
		return "new"
	}
	return "check"
}

// check that the shrink check reads main's list where the branch left main, so a branch behind main isnt failed for a row main dropped since, and fails when CI can't read main
func TestBouncerBase(t *testing.T) {
	// a git hook runs the tests with GIT_DIR and the like set to the repository being pushed, which would point every git call here at it, so they're cleared
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "GIT_") {
			t.Setenv(k, "")
			if err := os.Unsetenv(k); err != nil {
				t.Fatal(err)
			}
		}
	}
	dir := t.TempDir()
	// the repository the test's git calls must land in, the temp folder's own, never the one being tested or pushed
	want, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	want = filepath.Join(want, ".git")
	run := func(args ...string) (string, error) {
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=acme", "-c", "user.email=acme@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		var env []string
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "GIT_") {
				env = append(env, kv)
			}
		}
		cmd.Env = append(env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	git := func(args ...string) string {
		t.Helper()
		// every call but the first init checks git resolves the temp folder's repository, so a stray GIT_DIR or a parent repository can't take a write
		if args[0] != "init" {
			got, err := run("rev-parse", "--absolute-git-dir")
			if g, _ := filepath.EvalSymlinks(got); err != nil || g != want {
				t.Fatalf("git would run in %q, not the test's own %s: %v", got, want, err)
			}
		}
		out, err := run(args...)
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return out
	}
	list := filepath.Join(dir, "internal", "testguard", bouncerFile)
	put := func(rows string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(list), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(list, []byte(rows), 0o600); err != nil {
			t.Fatal(err)
		}
		git("add", "-A")
		git("commit", "-q", "-m", "list")
	}
	git("init", "-q", "-b", "main")
	put("a_test.go\tTestA\tsleep\tno\t111111111111\nb_test.go\tTestB\tsleep\tno\t222222222222\n")
	// no origin/main, like a shallow clone, fails only where it's required
	_, ok, err := baseBouncer(dir)
	if err == nil || baseVerdict(true, ok, err) != "fail" || baseVerdict(false, ok, err) != "skip" {
		t.Fatalf("no origin/main: err %v, required gives %s, else %s", err, baseVerdict(true, ok, err), baseVerdict(false, ok, err))
	}
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	git("checkout", "-q", "-b", "shop")
	git("checkout", "-q", "main")
	put("a_test.go\tTestA\tsleep\tno\t111111111111\n")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	git("checkout", "-q", "shop")
	base, ok, err := baseBouncer(dir)
	if err != nil || !ok || baseVerdict(true, ok, err) != "check" {
		t.Fatalf("base: ok %v, %v", ok, err)
	}
	if !strings.Contains(string(base), "TestB") {
		t.Error("a branch behind main was read against main's tip, which dropped TestB since the branch left it")
	}
}

// baseBouncer gives back main's copy of bouncer.tsv, from the merge base with origin/main, ok false when main doesnt have it yet
func baseBouncer(root string) ([]byte, bool, error) {
	git := func(args ...string) ([]byte, error) {
		return exec.Command("git", append([]string{"-C", root}, args...)...).Output()
	}
	mb, err := git("merge-base", "HEAD", "origin/main")
	if err != nil {
		return nil, false, fmt.Errorf("no merge base with origin/main: %w", err)
	}
	b, err := git("show", strings.TrimSpace(string(mb))+":internal/testguard/"+bouncerFile)
	if err != nil {
		return nil, false, nil
	}
	return b, true, nil
}

// bouncerRow is one test older than the Bouncer that fails a check, by its file and test, the checks it fails, comma separated, whether it guards secrets, and its fingerprint
type bouncerRow struct{ file, test, checks, security, sum string }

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
	return parseBouncer(t, b, bouncerFile)
}

// parseBouncer parses a copy of bouncer.tsv, named for its errors
func parseBouncer(t *testing.T, b []byte, name string) []bouncerRow {
	t.Helper()
	var rows []bouncerRow
	for i, line := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "file\t") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 5 {
			t.Fatalf("%s:%d has %d fields, want file, test, checks, security, sum", name, i+1, len(f))
		}
		rows = append(rows, bouncerRow{f[0], f[1], f[2], f[3], f[4]})
	}
	return rows
}

// writeBouncerFile writes one row per test failing a check, the checks it fails, its security flag and its fingerprint, the security rows first
func writeBouncerFile(t *testing.T, all []doorFinding) {
	t.Helper()
	// it's written once, before main has it, writing it again would let every failing test in
	if _, onMain, _ := baseBouncer(repoRoot(t)); onMain {
		t.Fatalf("main already has %s, it only shrinks now", bouncerFile)
	}
	if b, err := os.ReadFile(bouncerFile); err == nil && len(parseBouncer(t, b, bouncerFile)) > 0 {
		t.Fatalf("%s already has rows, empty it to write it again before it merges", bouncerFile)
	}
	byKey := map[string]*bouncerRow{}
	var keys []string
	for _, f := range all {
		if f.check == "" {
			continue
		}
		r := byKey[f.key()]
		if r == nil {
			r = &bouncerRow{file: f.file, test: f.test, security: "no", sum: f.sum}
			if securityDir(f.dir, f.file) {
				r.security = "yes"
			}
			byKey[f.key()] = r
			keys = append(keys, f.key())
		}
		if !slices.Contains(strings.Split(r.checks, ","), f.check) {
			r.checks = strings.Trim(r.checks+","+f.check, ",")
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := byKey[keys[i]], byKey[keys[j]]
		if a.security != b.security {
			return a.security == "yes"
		}
		return keys[i] < keys[j]
	})
	var b strings.Builder
	b.WriteString("# the tests older than the Bouncer that fail a door check, the finite to-do list, it only shrinks, security rows first, internal/testguard's TestDoor reads it\n")
	b.WriteString("# a listed test keeps its seat until a pull request changes its code, then it passes the door like a new test, a row whose test no longer fails comes out\n")
	b.WriteString("# sum is a fingerprint of the test's code as gofmt prints it, comments left out, the Bouncer started when the commit adding this file landed on main, TestDoor prints the time\n")
	b.WriteString("file\ttest\tchecks\tsecurity\tsum\n")
	for _, k := range keys {
		r := byKey[k]
		b.WriteString(strings.Join([]string{r.file, r.test, r.checks, r.security, r.sum}, "\t") + "\n")
	}
	if err := os.WriteFile(bouncerFile, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// securityDirs are the packages whose tests guard secret redaction, export or the gatekeeper, never just dropped from coverage
var securityDirs = []string{"pkg/redact", "internal/redactparity", "internal/gatekeeper", "cmd/gatekeeper", "internal/secretbar", "test/e2e/redactor"}

// securityDir tells if a test guards secrets, by its package, a secret test file anywhere, or an export test file in the CLI
func securityDir(dir, file string) bool {
	for _, d := range securityDirs {
		if dir == d || strings.HasPrefix(dir, d+"/") {
			return true
		}
	}
	file = filepath.Base(file)
	return strings.HasPrefix(file, "secret") || dir == "cmd/setdrift" && (strings.HasPrefix(file, "export") || strings.HasPrefix(file, "hidekeys"))
}

// check that each door check catches its tell in a small package written here, and passes the same test written the right way
// a check that stops catching its tell lets every test showing it through the door, so each is proven on one bad and one good test
func TestDoorCatchesEachTell(t *testing.T) {
	dir := t.TempDir()
	src := `package bad

import (
	"flag"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/cputime"
	"setdrift.io/setdrift-engine/internal/testguard"
)

var sink int

func spin() { sink = sink + 1 }

func TestSleeps(t *testing.T) { spin(); time.Sleep(time.Millisecond); t.Fatal("x") }

func TestElapsedBound(t *testing.T) {
	took := cputime.Thread(spin)
	if took > time.Second {
		t.Fatal(took)
	}
}

func TestElapsedRatio(t *testing.T) {
	if r, _, _ := cputime.Growth(spin, spin, 3, 24); r > 24 {
		t.Fatal(r)
	}
}

func TestElapsedWall(t *testing.T) {
	start := time.Now()
	spin()
	if time.Since(start) > time.Second {
		t.Fatal("slow")
	}
}

func slowCheck(t *testing.T) {
	if d, _ := testguard.Spent(spin); d > time.Second {
		t.Error(d)
	}
}

func TestElapsedHelper(t *testing.T) { slowCheck(t) }

func TestElapsedShown(t *testing.T) {
	start := time.Now()
	took, alloc := testguard.Spent(spin)
	t.Logf("took %s of CPU, %s in all", took, time.Since(start))
	if alloc > 1<<20 {
		t.Fatal(alloc)
	}
}

func TestElapsedWithin(t *testing.T) {
	var took time.Duration
	testguard.Run(t, 1<<20, time.Second, func() { took, _ = testguard.Spent(spin) })
	if took > testguard.Within(time.Second) {
		t.Fatal(took)
	}
}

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

func TestGlobal(t *testing.T) { os.Setenv("A", "b"); t.Fatal("x") }

func TestGlobalVar(t *testing.T) { shared = 2; t.Fatal("x") }

func TestUnseeded(t *testing.T) { if rand.IntN(2) == 0 { t.Fatal("x") } }

func TestGlobalOtherDefer(t *testing.T) {
	f, _ := os.Open("x")
	defer f.Close()
	os.Setenv("A", "b")
	t.Fatal("x")
}

func TestNoAssertSubtest(t *testing.T) { t.Run("a", func(t *testing.T) { _ = 1 }) }

func TestSkipSubtest(t *testing.T) { t.Run("a", func(t *testing.T) { t.Skip("later"); t.Fatal("x") }) }

func TestHelperSleeps(t *testing.T) { nap(); t.Fatal("x") }

func TestRetries(t *testing.T) {
	for range 50 {
		if sink > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("x")
}

func TestRangeSleeps(t *testing.T) {
	for range []int{1} {
		time.Sleep(time.Second)
	}
	t.Fatal("x")
}

func TestLookup(t *testing.T) { _, _ = net.LookupHost("github.com"); t.Fatal("x") }

func TestUnrelatedRestore(t *testing.T) {
	defer os.Unsetenv("Z")
	os.Setenv("A", "b")
	t.Fatal("x")
}

func TestIncrements(t *testing.T) { shared++; t.Fatal("x") }

func TestAddsTo(t *testing.T) { shared += 2; t.Fatal("x") }

func TestSliceEntry(t *testing.T) { slots[0] = 1; t.Fatal("x") }

func TestField(t *testing.T) { conf.N = 1; t.Fatal("x") }

func TestAfter(t *testing.T) { <-time.After(time.Millisecond); t.Fatal("x") }

func TestTimer(t *testing.T) { <-time.NewTimer(time.Millisecond).C; t.Fatal("x") }

const addr = "127.0.0.1:8080"

func TestPortConst(t *testing.T) { l, _ := net.Listen("tcp", addr); l.Close(); t.Fatal("x") }

var record = flag.Bool("record", false, "rewrite the record")

func writeRecord() { _ = os.WriteFile("testdata/record.txt", nil, 0o600) }

func TestRecordsWhenAsked(t *testing.T) {
	if *record {
		writeRecord()
		return
	}
	if name := os.Getenv("ACME_RECORD"); name != "" {
		_ = os.WriteFile("testdata/"+name, nil, 0o600)
	}
	if err := os.WriteFile(filepath.Join(t.TempDir(), "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWritesUnasked(t *testing.T) {
	if len(os.Args) > 0 {
		writeRecord()
	}
	t.Fatal("x")
}

func TestWriteVar(t *testing.T) {
	path := "/var/acme/y"
	_ = os.WriteFile(path, nil, 0o600)
	t.Fatal("x")
}

func TestDeadline(t *testing.T) {
	done := make(chan struct{})
	close(done)
	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("never done")
	}
	path := filepath.Join(t.TempDir(), "x")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMapEntry(t *testing.T) { table["a"] = 1; t.Fatal("x") }

func TestChdirAbsoluteWrite(t *testing.T) {
	t.Chdir(t.TempDir())
	_ = os.WriteFile("/var/acme/x", nil, 0o600)
	t.Fatal("x")
}

func swap(v int) func() {
	old := shared
	shared = v
	return func() { shared = old }
}

func set(v int) { shared = v }

func TestRestoresThroughHelpers(t *testing.T) {
	t.Setenv("A", "")
	os.Unsetenv("A")
	defer swap(2)()
	old := shared
	defer set(old)
	set(3)
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	c, err := net.Dial("tcp", "[::1]:8080")
	if err == nil {
		c.Close()
	}
	t.Fatal("x")
}

func nap() { time.Sleep(time.Millisecond) }

func TestGoodToo(t *testing.T) {
	old := shared
	shared = 3
	defer func() { shared = old }()
	f, err := os.OpenFile("testdata/in.txt", os.O_RDONLY, 0)
	if err == nil {
		f.Close()
	}
	_ = os.WriteFile("/dev/null", nil, 0o600)
	r, _ := http.NewRequest("GET", "https://api.github.com/zen", nil)
	_ = r
	t.Chdir(t.TempDir())
	if err := os.WriteFile("local.txt", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Run("sub", func(st *testing.T) { st.Error("x") })
}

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
	if err := os.WriteFile(filepath.Join(dir, "bad", "bad.go"), []byte("package bad\n\nvar shared = 1\n\nvar table = map[string]int{}\n\nvar slots = []int{0}\n\nvar conf struct{ N int }\n\nvar _ = shared\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hang-test.sh"), []byte("#!/usr/bin/env bash\nread -r x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "commented-test.sh"), []byte("#!/usr/bin/env bash\n# add a timeout later\nread -r x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "trailing-test.sh"), []byte("#!/usr/bin/env bash\nread -r x # no timeout here\n"), 0o600); err != nil {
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
	want := []string{"TestSleeps sleep", "TestElapsedBound elapsed", "TestElapsedRatio elapsed", "TestElapsedWall elapsed", "TestElapsedHelper elapsed", "TestSleepsInSubtest sleep", "TestGlobalOtherDefer global", "TestGlobalVar global", "TestRangeSleeps sleep", "TestLookup internet", "TestUnrelatedRestore global", "TestIncrements global", "TestMapEntry global", "TestAddsTo global", "TestSliceEntry global", "TestField global", "TestAfter sleep", "TestTimer sleep", "TestPortConst port", "TestWriteVar write", "TestWritesUnasked write", "TestChdirAbsoluteWrite write", "trailing-test.sh shell", "TestNoAssertSubtest noassert", "TestSkipSubtest skip", "TestHelperSleeps sleep", "commented-test.sh shell", "TestPort port", "TestInternet internet", "TestWrite write", "TestNoAssert noassert", "TestSkip skip", "TestGlobal global", "TestUnseeded unseeded", "hang-test.sh shell"}
	for _, w := range want {
		if !got[w] {
			t.Errorf("the door missed %s", w)
		}
		delete(got, w)
	}
	for k := range got {
		t.Errorf("the door failed %s, which it shouldn't", k)
	}
	for _, c := range doorCheckList {
		check := c.name
		found := false
		for _, w := range want {
			found = found || strings.HasSuffix(w, " "+check)
		}
		if !found {
			t.Errorf("door check %s has no tell proven here", check)
		}
	}
}

// check that a test's fingerprint holds through a comment, a comment on its own line, a blank line, a format change or a wrapped call, and moves with a change to its code
// a fingerprint a comment moves would cost a grandfathered test its seat on an edit that changed nothing it does
func TestDoorFingerprint(t *testing.T) {
	sum := func(src string) string {
		t.Helper()
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "acme_test.go", "package acme\n\n"+src, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		return funcFingerprint(fset, f.Decls[0].(*ast.FuncDecl))
	}
	base := sum("func TestShop(t *testing.T) {\n\ta := 1\n\tif a != 1 {\n\t\tt.Fatal(a)\n\t}\n}\n")
	for name, src := range map[string]string{
		"comment":            "// the shop\nfunc TestShop(t *testing.T) {\n\ta := 1 // one\n\tif a != 1 {\n\t\tt.Fatal(a)\n\t}\n}\n",
		"comment on its own": "func TestShop(t *testing.T) {\n\ta := 1\n\t// check it\n\tif a != 1 {\n\t\tt.Fatal(a)\n\t}\n}\n",
		"blank line":         "func TestShop(t *testing.T) {\n\ta := 1\n\n\tif a != 1 {\n\t\tt.Fatal(a)\n\t}\n}\n",
		"format":             "func TestShop(t *testing.T) { a := 1; if a != 1 { t.Fatal(a) } }\n",
		"wrapped call":       "func TestShop(t *testing.T) {\n\ta := 1\n\tif a != 1 {\n\t\tt.Fatal(\n\t\t\ta,\n\t\t)\n\t}\n}\n",
	} {
		if got := sum(src); got != base {
			t.Errorf("a %s change moved the fingerprint", name)
		}
	}
	if sum("func TestShop(t *testing.T) {\n\ta := 2\n\tif a != 1 {\n\t\tt.Fatal(a)\n\t}\n}\n") == base {
		t.Error("a code change kept the fingerprint")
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
		fs, sums := goDoor(t, root, rel, byDir[dir])
		found = append(found, fs...)
		var tests []string
		for _, p := range byDir[dir] {
			if strings.HasSuffix(p, "_test.go") {
				tests = append(tests, p)
			}
		}
		for _, r := range unseeded(t, root, tests) {
			f := doorFinding{dir: rel, file: r.file, test: r.fn, check: "unseeded", where: r.file + ":" + r.line, sum: sums[r.file+" "+r.fn]}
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
		if _, ok := doorAllowed[f.file+":"+f.test+":"+f.check]; ok {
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
// a helper the test calls by name, in the folder's _test.go files, counts as the test's own code, one call deep, so moving a sleep into a helper doesn't dodge the door
// it gives back each function's fingerprint too, by file and name, for the unseeded check's findings
func goDoor(t *testing.T, root, dir string, paths []string) ([]doorFinding, map[string]string) {
	t.Helper()
	fset := token.NewFileSet()
	type parsed struct {
		rel  string
		file *ast.File
	}
	var files []parsed
	// the package-level variables the package's own code declares, by package name, a test assigning one changes state the next test sees
	// a test file's own variables, like a benchmark's sink, are the tests' scratch and left out
	pkgVars := map[string]map[string]bool{}
	pkgSpecs := map[*ast.ValueSpec]bool{}
	// the package-level strings, consts and vars set to a literal, by package name, so an address, path or statement held in one is read like the literal
	pkgStrs := map[string]map[string]string{}
	for _, path := range paths {
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		pkg := strings.TrimSuffix(file.Name.Name, "_test")
		if pkgVars[pkg] == nil {
			pkgVars[pkg] = map[string]bool{}
			pkgStrs[pkg] = map[string]string{}
		}
		for _, decl := range file.Decls {
			if gd, ok := decl.(*ast.GenDecl); ok && (gd.Tok == token.CONST || gd.Tok == token.VAR) {
				for _, spec := range gd.Specs {
					vs := spec.(*ast.ValueSpec)
					for i, n := range vs.Names {
						if i < len(vs.Values) {
							if v, ok := stringLit(vs.Values[i]); ok {
								pkgStrs[pkg][n.Name] = v
							}
						}
					}
				}
			}
		}
		for _, decl := range file.Decls {
			if gd, ok := decl.(*ast.GenDecl); ok && gd.Tok == token.VAR && !strings.HasSuffix(path, "_test.go") {
				for _, spec := range gd.Specs {
					vs := spec.(*ast.ValueSpec)
					pkgSpecs[vs] = true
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
	// every function in the folder's _test.go files, its tells, the helpers it calls, and for a test its name and fingerprint
	type scanned struct {
		rel, pkg, name, where, sum string
		tells                      doorTell
	}
	var tests []*scanned
	helpers := map[string]*scanned{}
	sums := map[string]string{}
	for _, p := range files {
		names := importNames(p.file)
		pkg := p.file.Name.Name
		vars := pkgVars[strings.TrimSuffix(pkg, "_test")]
		strs := pkgStrs[strings.TrimSuffix(pkg, "_test")]
		for _, decl := range p.file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Recv != nil || fn.Name.Name == "TestMain" {
				continue
			}
			at := func(n ast.Node) string { return p.rel + ":" + strconv.Itoa(fset.Position(n.Pos()).Line) }
			sc := &scanned{rel: p.rel, pkg: pkg, name: fn.Name.Name, where: at(fn), sum: funcFingerprint(fset, fn), tells: doorTells(fn, names, vars, pkgSpecs, strs, at)}
			sums[p.rel+" "+fn.Name.Name] = sc.sum
			if strings.HasPrefix(fn.Name.Name, "Test") {
				tests = append(tests, sc)
			} else if helpers[pkg+"."+fn.Name.Name] == nil {
				// a helper by its package and name, pkg and pkg_test keep theirs apart
				helpers[pkg+"."+fn.Name.Name] = sc
			}
		}
	}
	var out []doorFinding
	for _, sc := range tests {
		hits := sc.tells.hits
		changed := map[string]string{}
		restored := map[string]bool{}
		for k, w := range sc.tells.changed {
			changed[k] = w
		}
		for k := range sc.tells.restored {
			restored[k] = true
		}
		for _, c := range sc.tells.calls {
			h := helpers[sc.pkg+"."+c.name]
			if h == nil {
				continue
			}
			for _, check := range []string{"sleep", "elapsed", "port", "internet", "write"} {
				// a helper that writes, called only when the run asks for it, writes only then
				if check == "write" && c.optIn {
					continue
				}
				if w, ok := h.tells.hits[check]; ok && hits[check] == "" {
					hits[check] = w + " in " + c.name
				}
			}
			// a helper's changes are the test's, unless the test calls it from a defer or t.Cleanup, which puts things back, and a helper handing back a restore function restores its own
			for k, w := range h.tells.changed {
				if c.cleanup {
					restored[k] = true
				} else if changed[k] == "" {
					changed[k] = w + " in " + c.name
				}
			}
			for k := range h.tells.restored {
				restored[k] = true
			}
		}
		keys := make([]string, 0, len(changed))
		for k := range changed {
			if !restored[k] {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		if len(keys) > 0 {
			hits["global"] = changed[keys[0]]
		}
		out = append(out, doorFinding{dir: dir, file: sc.rel, test: sc.name, where: sc.where, sum: sc.sum})
		for check, where := range hits {
			out = append(out, doorFinding{dir: dir, file: sc.rel, test: sc.name, check: check, where: where, sum: sc.sum})
		}
	}
	return out, sums
}

// doorTell is what the checks found in one function, where each check's tell first shows, the shared state it changes and puts back, and the functions it calls
type doorTell struct {
	hits     map[string]string
	changed  map[string]string
	restored map[string]bool
	calls    []doorCall
}

// doorCall is a call of a function by name, whether it's made from a defer or a t.Cleanup, and whether under an explicit opt-in, like a -update flag
type doorCall struct {
	name    string
	cleanup bool
	optIn   bool
}

// doorTells runs the Go checks over one function, a test or a helper
func doorTells(fn *ast.FuncDecl, names map[string]string, vars map[string]bool, pkgSpecs map[*ast.ValueSpec]bool, strs map[string]string, at func(ast.Node) string) doorTell {
	tl := doorTell{hits: map[string]string{}, changed: map[string]string{}, restored: map[string]bool{}}
	// str reads a string a literal, or a const or var set to one, holds
	str := func(e ast.Expr) (string, bool) { return stringValue(e, strs) }
	hits := tl.hits
	hit := func(check string, n ast.Node) {
		if _, ok := hits[check]; !ok {
			hits[check] = at(n)
		}
	}
	// the names the test's t goes by, its own and each subtest's
	tNames := map[string]bool{}
	if n := paramName(fn); n != "" {
		tNames[n] = true
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if f, ok := n.(*ast.FuncLit); ok && funcLitTakesT(f) {
			for _, p := range f.Type.Params.List {
				for _, id := range p.Names {
					tNames[id.Name] = true
				}
			}
		}
		return true
	})
	isT := func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
		return ok && tNames[id.Name]
	}
	asserts, chdir := false, false
	// elapsed is the first read of elapsed time outside a message, within tells if the test sets a budget with testguard.Within
	// timeVars are the variables a read is assigned to, by name, with the identifiers that set them, a variable only shown in messages bounds nothing
	var elapsed ast.Node
	within := false
	timeVars := map[string]bool{}
	setting := map[*ast.Ident]bool{}
	type write struct {
		n        ast.Node
		relative bool
	}
	var writes []write
	var stack []ast.Node
	// inCleanup tells if the node being read runs to put things back, in a defer, a t.Cleanup, or a func literal a helper hands back to restore
	inCleanup := func() bool {
		for _, n := range stack {
			switch n := n.(type) {
			case *ast.DeferStmt:
				return true
			case *ast.CallExpr:
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Cleanup" {
					return true
				}
			case *ast.FuncLit:
				if !funcLitTakesT(n) {
					return true
				}
			}
		}
		return false
	}
	// a change is put back when a defer, t.Cleanup or restore function changes the same thing again, the same variable or the same environment variable
	change := func(key string, n ast.Node) {
		if inCleanup() {
			tl.restored[key] = true
		} else if _, ok := tl.changed[key]; !ok {
			tl.changed[key] = at(n)
		}
	}
	envKey := func(args []ast.Expr) string {
		if len(args) > 0 {
			if v, ok := str(args[0]); ok {
				return "env " + v
			}
		}
		return "env ?"
	}
	// productVar gives back the package variable an assignment's left side changes, through an index or a field too, blank when it's none
	var productVar func(e ast.Expr) string
	productVar = func(e ast.Expr) string {
		switch l := e.(type) {
		case *ast.Ident:
			// the blank name is no variable, var _ = x in the package is a compile-time check
			if l.Name != "_" && vars[l.Name] && (l.Obj == nil || isPkgSpec(l.Obj, pkgSpecs)) {
				return "var " + l.Name
			}
		case *ast.IndexExpr:
			return productVar(l.X)
		case *ast.SelectorExpr:
			// another package's exported variable, pkg.Var = value
			if id, ok := l.X.(*ast.Ident); ok && id.Obj == nil && names[id.Name] != "" && ast.IsExported(l.Sel.Name) {
				return "var " + id.Name + "." + l.Sel.Name
			}
			return productVar(l.X)
		}
		return ""
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		switch n := n.(type) {
		case *ast.CallExpr:
			if id, ok := n.Fun.(*ast.Ident); ok {
				tl.calls = append(tl.calls, doorCall{id.Name, inCleanup(), underUpdate(stack, names)})
			}
			pkg, name := callName(n, names)
			switch {
			case pkg == "time" && name == "Sleep" && !pollOrWork(stack[:len(stack)-1]):
				hit("sleep", n)
			// a ratio of times or a benchmark's time is a bound on time whatever it's compared to
			case strings.HasSuffix(pkg, "/internal/cputime") && name == "Growth", pkg == "testing" && name == "Benchmark":
				hit("elapsed", n)
			case pkg == "time" && (name == "Since" || name == "Until"), strings.HasSuffix(pkg, "/internal/cputime") && (name == "Thread" || name == "Process"),
				strings.HasSuffix(pkg, "/internal/testguard") && name == "Spent":
				if elapsed == nil && !inMessage(stack[:len(stack)-1]) {
					// checking if its assigned to a variable, if so its uses are read below, else its used where it is, a bound
					if id := timeAssigned(stack[:len(stack)-1], n); id != nil {
						timeVars[id.Name] = true
						setting[id] = true
					} else {
						elapsed = n
					}
				}
			case strings.HasSuffix(pkg, "/internal/testguard") && name == "Within":
				within = true
			case pkg == "net" && (name == "Listen" || name == "ListenPacket") && len(n.Args) == 2 && fixedPort(n.Args[1], str),
				pkg == "net/http" && (name == "ListenAndServe" || name == "ListenAndServeTLS") && len(n.Args) > 0 && fixedPort(n.Args[0], str),
				pkg == "crypto/tls" && name == "Listen" && len(n.Args) > 1 && fixedPort(n.Args[1], str):
				hit("port", n)
			// http.NewRequest only builds a request, a handler test sends it nowhere, so only the calls that send are read
			case pkg == "net/http" && (name == "Get" || name == "Head" || name == "Post" || name == "PostForm"),
				pkg == "net" && strings.HasPrefix(name, "Dial") || pkg == "net" && strings.HasPrefix(name, "Lookup"):
				for _, a := range n.Args {
					if internetHost(a, str) {
						hit("internet", n)
					}
				}
			case pkg == "os" && (name == "WriteFile" || name == "Create" || name == "Mkdir" || name == "MkdirAll") && len(n.Args) > 0,
				pkg == "os" && name == "OpenFile" && len(n.Args) > 1 && opensToWrite(n.Args[1]):
				if outsideTemp(n.Args[0], names, str) && !underUpdate(stack, names) {
					v, lit := str(n.Args[0])
					writes = append(writes, write{n, lit && !filepath.IsAbs(v)})
				}
			case pkg == "os" && (name == "Setenv" || name == "Unsetenv"):
				change(envKey(n.Args), n)
			case pkg == "os" && name == "Clearenv":
				change("env *", n)
			case pkg == "os" && name == "Chdir":
				change("dir", n)
			}
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && isT(sel.X) {
				switch sel.Sel.Name {
				case "Error", "Errorf", "Fatal", "Fatalf", "Fail", "FailNow":
					asserts = true
				// t.Setenv and t.Chdir put the old value back when the test ends
				case "Setenv":
					tl.restored[envKey(n.Args)] = true
				case "Chdir":
					chdir = true
					tl.restored["dir"] = true
				case "Skip", "Skipf", "SkipNow":
					// a skip straight in the body of the test or a subtest, under no condition, skips every run
					if len(stack) >= 3 && isTBody(stack[len(stack)-3], fn, stack) {
						hit("skip", n)
					}
				}
			}
			// a call handed the test's t, a helper, may assert for it
			for _, a := range n.Args {
				if isT(a) {
					asserts = true
				}
			}
			if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "panic" {
				asserts = true
			}
		case *ast.AssignStmt:
			if n.Tok == token.DEFINE {
				break
			}
			for _, l := range n.Lhs {
				if k := productVar(l); k != "" {
					change(k, n)
				}
			}
		case *ast.IncDecStmt:
			if k := productVar(n.X); k != "" {
				change(k, n)
			}
		case *ast.Ident:
			// a use of a variable holding a time read, outside a message and not where its set, is a bound on it
			if timeVars[n.Name] && !setting[n] && elapsed == nil && !assignedTo(stack[:len(stack)-1], n) && !inMessage(stack[:len(stack)-1]) {
				elapsed = n
			}
		case *ast.UnaryExpr:
			// <-time.After(d) and <-time.NewTimer(d).C wait like a sleep, a select case beside another channel is a deadline, not a wait
			if n.Op == token.ARROW && timerWait(n.X, names) && !inSelect(stack) && !pollOrWork(stack[:len(stack)-1]) {
				hit("sleep", n)
			}
		}
		return true
	})
	if !asserts {
		hit("noassert", fn)
	}
	// a time read outside a message is a bound on it, unless the test scales its bound by testguard.Within, a budget for the mode the tests run in
	if elapsed != nil && !within {
		hit("elapsed", elapsed)
	}
	// a relative path after t.Chdir(t.TempDir()) is in the temp folder, an absolute one or os.TempDir isnt
	for _, w := range writes {
		if !chdir || !w.relative {
			hit("write", w.n)
			break
		}
	}
	return tl
}

// messageCalls are the calls that only show a value, a time read inside one is a message, never a bound
var messageCalls = map[string]bool{"Log": true, "Logf": true, "Error": true, "Errorf": true, "Fatal": true, "Fatalf": true, "Skip": true, "Skipf": true,
	"Sprint": true, "Sprintf": true, "Sprintln": true, "Print": true, "Printf": true, "Println": true, "Fprint": true, "Fprintf": true, "Fprintln": true}

// inMessage tells if the node being read is an argument of a call that only shows a value, like t.Logf or fmt.Sprintf, or of a method that formats a time, like Round
func inMessage(stack []ast.Node) bool {
	for i := len(stack) - 1; i >= 0; i-- {
		switch n := stack[i].(type) {
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && messageCalls[sel.Sel.Name] {
				return true
			}
		case *ast.FuncLit, *ast.BlockStmt:
			return false
		}
	}
	return false
}

// timeAssigned gives back the variable a time read is assigned to, when the call is the right side of an assignment or a var, the first name on the left for testguard.Spent's time, nil otherwise
func timeAssigned(stack []ast.Node, call *ast.CallExpr) *ast.Ident {
	if len(stack) == 0 {
		return nil
	}
	var lhs []ast.Expr
	switch p := stack[len(stack)-1].(type) {
	case *ast.AssignStmt:
		if len(p.Rhs) != 1 || p.Rhs[0] != call {
			return nil
		}
		lhs = p.Lhs
	case *ast.ValueSpec:
		if len(p.Values) != 1 || p.Values[0] != call {
			return nil
		}
		for _, n := range p.Names {
			lhs = append(lhs, n)
		}
	default:
		return nil
	}
	if id, ok := lhs[0].(*ast.Ident); ok && id.Name != "_" {
		return id
	}
	return nil
}

// assignedTo tells if an identifier is on the left of the assignment being read, set there rather than used
func assignedTo(stack []ast.Node, id *ast.Ident) bool {
	if len(stack) == 0 {
		return false
	}
	if a, ok := stack[len(stack)-1].(*ast.AssignStmt); ok {
		for _, l := range a.Lhs {
			if l == id {
				return true
			}
		}
	}
	return false
}

// isTBody tells if a block is the test's own body or the body of a subtest's func literal
func isTBody(n ast.Node, fn *ast.FuncDecl, stack []ast.Node) bool {
	if n == fn.Body {
		return true
	}
	for i := len(stack) - 1; i > 0; i-- {
		if stack[i] == n {
			if f, ok := stack[i-1].(*ast.FuncLit); ok {
				return funcLitTakesT(f)
			}
			return false
		}
	}
	return false
}

// opensToWrite tells if an os.OpenFile flag argument asks to write, create, append or truncate
func opensToWrite(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			switch sel.Sel.Name {
			case "O_WRONLY", "O_RDWR", "O_CREATE", "O_APPEND", "O_TRUNC":
				found = true
			}
		}
		return !found
	})
	return found
}

// funcFingerprint gives back a fingerprint of a function's tokens, comments, blank lines, spacing and trailing commas left out, so a comment or format change keeps a test's seat and a change to its code doesn't
// printing the function alone drops its comments but keeps line breaks around where one stood, so the printed text is read back as tokens
func funcFingerprint(fset *token.FileSet, fn *ast.FuncDecl) string {
	bare := *fn
	bare.Doc = nil
	var b bytes.Buffer
	if err := printer.Fprint(&b, fset, &bare); err != nil {
		return "unprintable"
	}
	var sc scanner.Scanner
	src := b.Bytes()
	sc.Init(token.NewFileSet().AddFile("", -1, len(src)), src, nil, 0)
	var toks []string
	for {
		_, tok, lit := sc.Scan()
		if tok == token.EOF {
			break
		}
		// the scanner adds a semicolon at each line end, which is layout, not code
		if tok == token.SEMICOLON && lit == "\n" {
			continue
		}
		// and gofmt wants a comma before a closing bracket on its own line, layout too
		if n := len(toks); n > 0 && toks[n-1] == "," && (tok == token.RPAREN || tok == token.RBRACE || tok == token.RBRACK) {
			toks = toks[:n-1]
		}
		if lit == "" {
			lit = tok.String()
		}
		toks = append(toks, lit)
	}
	return fingerprint([]byte(strings.Join(toks, "\n")))
}

// pollOrWork tells if a sleep is a poll's pause, inside a loop that checks again, or work the test hands a server or a timer, inside a func literal that isnt a subtest
// either way the result doesn't hinge on how long it slept, a sleep straight in a test or subtest is a wait that hopes the other side is done
func pollOrWork(stack []ast.Node) bool {
	for i := len(stack) - 1; i >= 0; i-- {
		switch n := stack[i].(type) {
		// a loop that checks again, one with a condition or one it breaks or returns from, a range over a table is no poll
		// a range over a count it breaks or returns from, for range 50, is a retry, a poll too
		case *ast.ForStmt:
			return n.Cond != nil || leaves(n.Body)
		case *ast.RangeStmt:
			lit, ok := n.X.(*ast.BasicLit)
			return ok && lit.Kind == token.INT && leaves(n.Body)
		case *ast.FuncLit:
			return !funcLitTakesT(n)
		}
	}
	return false
}

// leaves tells if a loop body has a break or return of its own, a poll that stops once what it waits for is there
func leaves(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			found = true
		case *ast.BranchStmt:
			found = found || n.Tok == token.BREAK || n.Tok == token.GOTO
		}
		return !found
	})
	return found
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

// funcLitTakesT tells if a func literal takes a *testing.T or testing.TB of its own, a subtest's body
func funcLitTakesT(f *ast.FuncLit) bool {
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

// fixedPort tells if an address argument is a string, a literal or a const or var set to one, with a fixed port, port 0 asks the system for a free one
func fixedPort(e ast.Expr, str func(ast.Expr) (string, bool)) bool {
	s, ok := str(e)
	if !ok {
		return false
	}
	m := portLit.FindStringSubmatch(s)
	return m != nil && strings.Trim(m[1], "0") != ""
}

// stringValue gives back the string a literal holds, or a const or var set to one, in the function, its file or its package, strs
// a variable set from anything else, or set again later, is read by its first value or not at all, the glance follows one step
func stringValue(e ast.Expr, strs map[string]string) (string, bool) {
	if v, ok := stringLit(e); ok {
		return v, true
	}
	id, ok := e.(*ast.Ident)
	if !ok {
		return "", false
	}
	if id.Obj == nil {
		v, ok := strs[id.Name]
		return v, ok
	}
	switch d := id.Obj.Decl.(type) {
	case *ast.ValueSpec:
		for i, n := range d.Names {
			if n.Name == id.Name && i < len(d.Values) {
				return stringLit(d.Values[i])
			}
		}
	case *ast.AssignStmt:
		for i, l := range d.Lhs {
			if l, ok := l.(*ast.Ident); ok && l.Name == id.Name && i < len(d.Rhs) && len(d.Lhs) == len(d.Rhs) {
				return stringLit(d.Rhs[i])
			}
		}
	}
	return "", false
}

// timerWait tells if a channel is a timer's, time.After(d) or time.NewTimer(d).C, so receiving from it waits out d
func timerWait(e ast.Expr, names map[string]string) bool {
	if sel, ok := e.(*ast.SelectorExpr); ok && sel.Sel.Name == "C" {
		e = sel.X
	}
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	pkg, name := callName(call, names)
	return pkg == "time" && (name == "After" || name == "NewTimer")
}

// inSelect tells if a receive is a select case's own, where a timer is a deadline beside the channel the test waits on
// the stack ends at the receive, its statement before it, the case before that
func inSelect(stack []ast.Node) bool {
	if len(stack) < 3 {
		return false
	}
	cc, ok := stack[len(stack)-3].(*ast.CommClause)
	return ok && cc.Comm == stack[len(stack)-2]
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

// internetHost tells if an argument is a URL or host:port, a literal or a const or var set to one, naming a host outside the machine
func internetHost(e ast.Expr, str func(ast.Expr) (string, bool)) bool {
	s, ok := str(e)
	if !ok {
		return false
	}
	host := s
	if i := strings.Index(host, "://"); i >= 0 {
		host = host[i+3:]
	} else if !strings.Contains(host, ".") && !strings.Contains(host, ":") {
		// a dial's network name, tcp or udp, or a bare word, a lookup's host has a dot
		return false
	}
	host = strings.SplitN(host, "/", 2)[0]
	if strings.HasPrefix(host, "[") {
		// an IPv6 address, [::1]:8080
		host = host[:strings.Index(host+"]", "]")+1]
	} else if h, _, ok := strings.Cut(host, ":"); ok {
		host = h
	}
	return host != "" && host != "[" && !localHost.MatchString(host)
}

// outsideTemp tells if a path written to is plainly outside the test's temp folder, a literal path or a const or var set to one, os.TempDir, or a join that starts with either
// a path a variable gets from anything but a literal, like t.TempDir, is taken as the test's own, the glance doesn't follow it further
func outsideTemp(e ast.Expr, names map[string]string, str func(ast.Expr) (string, bool)) bool {
	if call, ok := e.(*ast.CallExpr); ok {
		pkg, name := callName(call, names)
		switch {
		case pkg == "os" && name == "TempDir":
			return true
		case pkg == "path/filepath" && name == "Join" && len(call.Args) > 0:
			return outsideTemp(call.Args[0], names, str)
		}
		return false
	}
	v, ok := str(e)
	return ok && v != "/dev/null"
}

// underUpdate tells if a node sits under an if that asks for the write, an explicit opt-in checked in the same function
// a golden -update flag, any flag read through its pointer (*writePending), or an env var read with os.Getenv or os.LookupEnv (SCHEMA_RECORD), in the if's condition or its init
// a write a run makes only when someone asks for it doesn't leave files behind on an ordinary run
func underUpdate(stack []ast.Node, names map[string]string) bool {
	for _, n := range stack {
		s, ok := n.(*ast.IfStmt)
		if !ok {
			continue
		}
		found := false
		look := func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.Ident:
				found = found || strings.Contains(strings.ToLower(n.Name), "update")
			case *ast.BasicLit:
				found = found || strings.Contains(strings.ToUpper(n.Value), "UPDATE")
			case *ast.StarExpr:
				_, isName := n.X.(*ast.Ident)
				found = found || isName
			case *ast.CallExpr:
				pkg, name := callName(n, names)
				found = found || pkg == "os" && (name == "Getenv" || name == "LookupEnv")
			}
			return !found
		}
		if s.Init != nil {
			ast.Inspect(s.Init, look)
		}
		ast.Inspect(s.Cond, look)
		if found {
			return true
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

// shellComment finds a shell comment, from a # at the start of a line or after a space to the line's end
var shellComment = regexp.MustCompile(`(^|\s)#.*$`)

// shellDoor checks a shell test has a timeout of its own, in its code rather than a comment, so a hang fails it rather than holding the job
func shellDoor(t *testing.T, root, path string) []doorFinding {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var code []string
	for _, line := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		// a comment, the whole line or the end of one, isnt code, a # inside a word or a ${#x} stays
		line = shellComment.ReplaceAllString(line, "")
		if l := strings.TrimSpace(line); l != "" {
			code = append(code, line)
		}
	}
	src := []byte(strings.Join(code, "\n"))
	rel := relSlash(root, path)
	f := doorFinding{dir: filepath.ToSlash(filepath.Dir(rel)), file: rel, test: filepath.Base(rel), where: rel + ":1", sum: fingerprint(src)}
	out := []doorFinding{f}
	if !shellTimeout.Match(src) {
		f.check = "shell"
		out = append(out, f)
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

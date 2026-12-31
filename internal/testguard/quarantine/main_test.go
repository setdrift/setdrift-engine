// tests that the quarantine reads bouncer.tsv, that the gate skips what it evicts and keeps the security rows, and that the nightly run runs what the gate skips

package main

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/yaml"
)

// a list with a quarantined Go test, a quarantined shell test, a security row and a second package
const shopList = `# the tests older than the Bouncer
file	test	checks	security	sum
cart/cart_test.go	TestGuard	unseeded	yes	aaaaaaaaaaaa
cart/cart_test.go	TestEvicted	sleep	no	bbbbbbbbbbbb
cart/cart_test.go	TestFlaky	sleep,global	no	cccccccccccc
orders/orders_test.go	TestOrders	write	no	dddddddddddd
cart/check-test.sh	check-test.sh	shell	no	eeeeeeeeeeee
`

// check that parse reads the rows past the comments and header, and refuses a list it can't trust
func TestParse(t *testing.T) {
	rows, err := parse([]byte(shopList))
	if err != nil {
		t.Fatal(err)
	}
	want := []row{
		{"cart/cart_test.go", "TestGuard", "unseeded", true},
		{"cart/cart_test.go", "TestEvicted", "sleep", false},
		{"cart/cart_test.go", "TestFlaky", "sleep,global", false},
		{"orders/orders_test.go", "TestOrders", "write", false},
		{"cart/check-test.sh", "check-test.sh", "shell", false},
	}
	if len(rows) != len(want) {
		t.Fatalf("got %d rows, want %d: %v", len(rows), len(want), rows)
	}
	for i := range want {
		if rows[i] != want[i] {
			t.Errorf("row %d is %v, want %v", i, rows[i], want[i])
		}
	}
	if q := quarantined(rows); len(q) != 4 || q[0].test != "TestEvicted" {
		t.Errorf("quarantined %v, want every row but TestGuard", q)
	}
	for name, bad := range map[string]string{
		"no header":      "cart/cart_test.go\tTestEvicted\tsleep\tno\tbbbbbbbbbbbb\n",
		"four fields":    "file\ttest\tchecks\tsecurity\tsum\ncart/cart_test.go\tTestEvicted\tsleep\tno\n",
		"security maybe": "file\ttest\tchecks\tsecurity\tsum\ncart/cart_test.go\tTestEvicted\tsleep\tmaybe\tbbbbbbbbbbbb\n",
		"empty":          "# only a comment\n",
	} {
		if _, err := parse([]byte(bad)); err == nil {
			t.Errorf("%s: parse took it", name)
		}
	}
}

// check that the gate's pattern names the quarantined Go tests of the packages given, never a security test or a shell test
func TestSkipPattern(t *testing.T) {
	rows, err := parse([]byte(shopList))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		pkgs []string
		want string
	}{
		{nil, "^(TestEvicted|TestFlaky|TestOrders)$"},
		{[]string{"./..."}, "^(TestEvicted|TestFlaky|TestOrders)$"},
		{[]string{"./cart"}, "^(TestEvicted|TestFlaky)$"},
		{[]string{"cart/", "./orders"}, "^(TestEvicted|TestFlaky|TestOrders)$"},
		{[]string{"./checkout"}, ""},
	} {
		if got := skipPattern(rows, c.pkgs); got != c.want {
			t.Errorf("skipPattern(%v) = %q, want %q", c.pkgs, got, c.want)
		}
	}
}

// check that the real bouncer.tsv parses, and that each quarantined Go test is in its file under its name
// the gate's -skip pattern names tests, not packages, so it also fails when another package has a test of a quarantined test's name, which the gate would skip too
func TestRealList(t *testing.T) {
	root := repoRoot(t)
	b, err := os.ReadFile(filepath.Join(root, listFile))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parse(b)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, r := range quarantined(rows) {
		src, err := os.ReadFile(filepath.Join(root, r.file))
		if err != nil {
			t.Errorf("%s lists %s, which can't be read: %v", listFile, r.file, err)
			continue
		}
		if !r.shell() {
			if !bytes.Contains(src, []byte("func "+r.test+"(t *testing.T)")) {
				t.Errorf("%s lists %s in %s, which doesn't have it", listFile, r.test, r.file)
			}
			names[r.test] = r.file
		}
	}
	decl := regexp.MustCompile(`(?m)^func (Test\w+)\(`)
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "testdata" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		for _, m := range decl.FindAllSubmatch(src, -1) {
			if file, ok := names[string(m[1])]; ok && filepath.Dir(file) != filepath.Dir(filepath.ToSlash(rel)) {
				t.Errorf("%s in %s shares a name with %s, quarantined in %s, so the gate would skip it too, rename one", m[1], rel, m[1], file)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// the parts of a workflow the gate check reads
type workflow struct {
	Jobs map[string]struct {
		Steps []struct {
			Name string `json:"name"`
			Run  string `json:"run"`
		} `json:"steps"`
	} `json:"jobs"`
}

// check that the gate goes through the quarantine: ci.yaml's race tests take its -skip pattern, and every step running a quarantined shell test runs it through quarantine gate
func TestGateUsesQuarantine(t *testing.T) {
	root := repoRoot(t)
	b, err := os.ReadFile(filepath.Join(root, listFile))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parse(b)
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(root, ".github", "workflows", "*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no workflows: %v", err)
	}
	raceSkips := false
	for _, f := range files {
		y, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var w workflow
		if err := yaml.Unmarshal(y, &w); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for job, j := range w.Jobs {
			for _, s := range j.Steps {
				if filepath.Base(f) == "ci.yaml" && job == "race" && s.Name == "Test" {
					raceSkips = strings.Contains(s.Run, "go run ./internal/testguard/quarantine skip")
				}
				if filepath.Base(f) == "quarantine.yaml" {
					continue
				}
				for _, r := range quarantined(rows) {
					if r.shell() && strings.Contains(s.Run, r.file) && !strings.Contains(s.Run, "go run ./internal/testguard/quarantine gate") {
						t.Errorf("%s's %s job runs %s, quarantined, outside quarantine gate", filepath.Base(f), job, r.file)
					}
				}
			}
		}
	}
	if !raceSkips {
		t.Error("ci.yaml's race Test step doesn't take go run ./internal/testguard/quarantine skip, so the gate still runs the quarantined tests")
	}
}

// shop is a small module whose cart package has a test the gate keeps, a quarantined one, one that fails its second run, and a security one
const shopTest = `package cart

import "testing"

var runs int

func TestKeep(t *testing.T) {}

func TestGuard(t *testing.T) {}

func TestEvicted(t *testing.T) {}

func TestFlaky(t *testing.T) {
	runs++
	if runs == 2 {
		t.Fatal("the second run fails")
	}
}
`

// writeShop writes the shop module under a temp dir and gives back its root, with go test kept to that module
func writeShop(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go on PATH")
	}
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "")
	root := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":                "module example.com/shop\n\ngo 1.22\n",
		"cart/cart_test.go":     shopTest,
		"cart/check-test.sh":    "#!/bin/sh\necho checked the cart\n",
		"orders/orders.go":      "package orders\n",
		"orders/orders_test.go": "package orders\n\nimport \"testing\"\n\nfunc TestOrders(t *testing.T) {}\n",
	} {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// check against go test itself that the gate's -skip pattern leaves out the quarantined tests and keeps the rest, the security one among them
func TestGateSkipsQuarantined(t *testing.T) {
	root := writeShop(t)
	rows, err := parse([]byte(shopList))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "test", "-v", "-count=1", "-skip", skipPattern(rows, []string{"./..."}), "./...")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go test: %v\n%s", err, out)
	}
	for _, name := range []string{"TestKeep", "TestGuard"} {
		if !bytes.Contains(out, []byte("--- PASS: "+name+" ")) {
			t.Errorf("the gate didn't run %s:\n%s", name, out)
		}
	}
	for _, name := range []string{"TestEvicted", "TestFlaky", "TestOrders"} {
		if bytes.Contains(out, []byte("=== RUN   "+name+"\n")) {
			t.Errorf("the gate ran %s, quarantined:\n%s", name, out)
		}
	}
}

// check that the nightly run runs each quarantined test count times and nothing else, counts a run that fails, and shows its output
func TestRunQuarantined(t *testing.T) {
	root := writeShop(t)
	rows, err := parse([]byte(shopList))
	if err != nil {
		t.Fatal(err)
	}
	var summary, log bytes.Buffer
	run(root, rows, 3, false, &summary, &log)
	got := summary.String()
	for _, line := range []string{
		"| `TestEvicted` | `cart/cart_test.go` | sleep | 3 | 0 | 0 |",
		"| `TestFlaky` | `cart/cart_test.go` | sleep,global | 2 | 1 | 0 |",
		"| `TestOrders` | `orders/orders_test.go` | write | 3 | 0 | 0 |",
		"| `check-test.sh` | `cart/check-test.sh` | shell | 3 | 0 | 0 |",
		"4 tests from internal/testguard/bouncer.tsv, run 3 times each.",
		"1 of 4 failed at least once.",
		"the second run fails",
	} {
		if !strings.Contains(got, line) {
			t.Errorf("the summary has no %q:\n%s", line, got)
		}
	}
	for _, name := range []string{"TestKeep", "TestGuard"} {
		if strings.Contains(got, name) || strings.Contains(log.String(), "=== RUN   "+name+"\n") {
			t.Errorf("the nightly run ran %s, which the gate keeps:\n%s", name, got)
		}
	}
	if n := strings.Count(log.String(), "checked the cart"); n != 3 {
		t.Errorf("the shell test ran %d times, want 3", n)
	}
}

// check that quarantine gate runs the shell tests the gate keeps, passes over the quarantined ones, and fails on the first that fails
func TestGateShell(t *testing.T) {
	dir := t.TempDir()
	script := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	kept := script("kept-test.sh", "echo kept ran")
	evicted := script("evicted-test.sh", "echo evicted ran; exit 1")
	failing := script("failing-test.sh", "exit 3")
	rows := []row{{file: evicted, test: "evicted-test.sh", checks: "shell"}, {file: failing, test: "failing-test.sh", checks: "shell", security: true}}

	var out bytes.Buffer
	if err := gate(rows, []string{kept, evicted}, &out, &out); err != nil {
		t.Fatalf("gate: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "kept ran") || strings.Contains(out.String(), "evicted ran") || !strings.Contains(out.String(), "::notice::"+evicted+" is quarantined") {
		t.Errorf("want kept run and evicted passed over with a notice, got:\n%s", out.String())
	}
	out.Reset()
	if err := gate(rows, []string{failing, kept}, &out, &out); err == nil || strings.Contains(out.String(), "kept ran") {
		t.Errorf("a failing security shell test should fail the gate before the next runs, got %v:\n%s", err, out.String())
	}
}

// order is a module with a test whose result goes by the shuffle seed, failing on an odd one, the way an order-dependent test does, one that always fails, and one that always passes
const orderTest = `package order

import (
	"flag"
	"strconv"
	"testing"
)

func TestSteady(t *testing.T) {}

func TestBroken(t *testing.T) { t.Fatal("broken every run") }

func TestBySeed(t *testing.T) {
	seed, err := strconv.ParseInt(flag.Lookup("test.shuffle").Value.String(), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	if seed%2 == 1 {
		t.Fatal("odd seed")
	}
}
`

// check that twice runs the suite with a seed per run, lists the test whose result differs between seeds and the one failing every run, and leaves out the steady one
func TestTwice(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go on PATH")
	}
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "")
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "order"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"go.mod": "module example.com/shop\n\ngo 1.22\n", "order/order_test.go": orderTest} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var summary, log bytes.Buffer
	twice(root, nil, []string{"./..."}, 2, 4, time.Minute, "Same result twice", &summary, &log)
	got := summary.String()
	for _, line := range []string{
		"ran 2 times, shuffle seeds 4, 5,",
		"### Differ between runs: 1",
		"| `example.com/shop/order TestBySeed` | pass | fail |",
		"### Failed every run: 2",
		"- `example.com/shop/order TestBroken`",
		"- `example.com/shop/order (package)`",
	} {
		if !strings.Contains(got, line) {
			t.Errorf("the summary has no %q:\n%s", line, got)
		}
	}
	if strings.Contains(got, "TestSteady") {
		t.Errorf("the summary lists TestSteady, which passed both runs:\n%s", got)
	}
	if !strings.Contains(log.String(), "broken every run") {
		t.Errorf("the log doesn't have the failing test's output:\n%s", log.String())
	}
}

// repoRoot gives back the repo's root, three directories up
func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("no go.mod at %s: %v", root, err)
	}
	return root
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

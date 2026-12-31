// tests that scripts/ci-test.sh never skips a package a pull request's change can break, on a throwaway module with a git history

package testguard

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// selector makes a module with packages a, b importing a, and c importing nothing, commits it, applies change, commits again,
// and gives back what ci-test.sh printed for the change in pr mode, readers is the readers list
func selector(t *testing.T, readers, security string, change func(dir string)) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "ci-test.sh"))
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"go.mod":      "module example.com/m\n\ngo 1.22\n",
		"a/a.go":      "package a\n\nfunc A() int { return 1 }\n",
		"a/x.go":      "package a\n\nfunc X() int { return 2 }\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n",
		"b/b.go":      "package b\n\nimport \"example.com/m/a\"\n\nfunc B() int { return a.A() }\n",
		"b/b_test.go": "package b\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) {}\n",
		"c/c.go":      "package c\n\nfunc C() int { return 3 }\n",
		"c/c_test.go": "package c\n\nimport \"testing\"\n\nfunc TestC(t *testing.T) {}\n",
		readersList:   readers,
		securityList:  security,
	}
	for name, body := range files {
		write(t, filepath.Join(dir, name), body)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
		cmd.Dir = dir
		cmd.Env = env()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("add", "-A")
	git("commit", "-qm", "base")
	change(dir)
	git("add", "-A")
	git("commit", "-qm", "change")
	cmd := exec.Command("bash", script, "-run=^$", "./...")
	cmd.Dir = dir
	cmd.Env = append(env(), "TEST_MODE=pr", "TEST_TRACE=off", "TEST_BASE=HEAD~1", "GITHUB_STEP_SUMMARY=", "GOFLAGS=", "GOWORK=off")
	out, _ := cmd.CombinedOutput()
	return string(out)
}

// env is this process's environment without git's GIT_ variables, which a git hook running these tests sets
// with GIT_DIR set, git in the throwaway module would commit to the repo the hook runs in
func env() []string {
	var out []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			out = append(out, kv)
		}
	}
	return out
}

// write writes body to name, making its folder
func write(t *testing.T, name, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// check that each change runs the packages it can break, and every package when the selector can't tell
func TestSelectorEscapes(t *testing.T) {
	cases := []struct {
		name     string
		readers  string
		security string
		change   func(dir string)
		want     []string
	}{
		{"a change to a runs a and b, which imports it", "", "", func(dir string) {
			write(t, filepath.Join(dir, "a", "a.go"), "package a\n\nfunc A() int { return 4 }\n")
		}, []string{"2 of 3 packages picked", "example.com/m/a", "example.com/m/b"}},
		{"a test file that doesnt parse runs every package", "", "", func(dir string) {
			write(t, filepath.Join(dir, "a", "a_test.go"), "package a\n\nfunc TestA(t *testing.T) {\n")
		}, []string{"every package runs", "3 of 3 packages picked"}},
		{"a test file importing a missing package runs every package", "", "", func(dir string) {
			write(t, filepath.Join(dir, "c", "c_test.go"), "package c\n\nimport (\n\t\"testing\"\n\n\t\"example.com/m/nope\"\n)\n\nvar _ = nope.X\n\nfunc TestC(t *testing.T) {}\n")
		}, []string{"every package runs", "3 of 3 packages picked"}},
		{"a file renamed out of a runs a and b", "", "", func(dir string) {
			if err := os.Rename(filepath.Join(dir, "a", "x.go"), filepath.Join(dir, "c", "x.go")); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(dir, "c", "x.go"), "package c\n\nfunc X() int { return 2 }\n")
		}, []string{"example.com/m/a", "example.com/m/b", "3 of 3 packages picked"}},
		{"a change to a runs c too when the readers list names it", "c\n", "", func(dir string) {
			write(t, filepath.Join(dir, "a", "a.go"), "package a\n\nfunc A() int { return 4 }\n")
		}, []string{"3 of 3 packages picked", "example.com/m/c"}},
		{"a change to a runs c too when the security list names it", "", "c\n", func(dir string) {
			write(t, filepath.Join(dir, "a", "a.go"), "package a\n\nfunc A() int { return 4 }\n")
		}, []string{"3 of 3 packages picked", "example.com/m/c"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := selector(t, c.readers, c.security, c.change)
			for _, w := range c.want {
				found := false
				for _, alt := range strings.Split(w, "|") {
					found = found || strings.Contains(out, alt)
				}
				if !found {
					t.Errorf("want %q in what ci-test.sh printed:\n%s", w, out)
				}
			}
		})
	}
}

// readersList is where ci-test.sh and ci-readers.sh find the readers list, from the module root
const readersList = ".github/ci/readers"

// securityList is where ci-test.sh finds the security tests that run on every change
const securityList = ".github/ci/security"

// security are the secret-safety test packages a pull request never skips: redaction, the secret corpus, the leak fixtures,
// redaction parity and the gatekeeper contract, which holds gatekeeper parity
var security = []string{"internal/gatekeeper/contract", "internal/leakfixture", "internal/redactparity", "internal/secretbar", "pkg/redact"}

// check that the security list names every security package, and that each is a package with tests
func TestSecurityAlwaysRuns(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", securityList))
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			listed[l] = true
		}
	}
	for _, p := range security {
		if !listed[p] {
			t.Errorf("%s doesn't list %s, so a pull request could skip its tests", securityList, p)
		}
		tests, _ := filepath.Glob(filepath.Join("..", "..", p, "*_test.go"))
		if len(tests) == 0 {
			t.Errorf("%s has no tests", p)
		}
	}
}

// guard runs ci-readers.sh on one trace, a test of package own that opened each of opened, and gives back its output and exit error
func guard(t *testing.T, readers, own string, opened ...string) (string, error) {
	t.Helper()
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "ci-readers.sh"))
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"go.mod":          "module example.com/m\n\ngo 1.22\n",
		"a/a.go":          "package a\n",
		"a/sub/sub.go":    "package sub\n",
		"a/testdata/x.go": "package x\n",
		"b/b.go":          "package b\n",
		"notes/n.txt":     "notes\n",
		readersList:       readers,
	} {
		write(t, filepath.Join(dir, name), body)
	}
	traces := filepath.Join(dir, "traces")
	var lines []string
	for _, o := range opened {
		flag := "O_RDONLY|O_CLOEXEC"
		if strings.HasSuffix(o, "/") {
			o, flag = strings.TrimSuffix(o, "/"), "O_RDONLY|O_CLOEXEC|O_DIRECTORY"
		}
		path := o
		if !filepath.IsAbs(o) {
			path = filepath.Join(dir, o)
		}
		lines = append(lines, fmt.Sprintf(`7  openat(AT_FDCWD</x>, "%s", %s) = 3<%s>`, o, flag, path))
	}
	write(t, filepath.Join(traces, "7"), strings.Join(lines, "\n")+"\n")
	write(t, filepath.Join(traces, "7.dir"), filepath.Join(dir, own)+"\n")
	cmd := exec.Command("bash", script, traces, readersList)
	cmd.Dir = dir
	cmd.Env = append(env(), "GOFLAGS=", "GOWORK=off")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// check that the guard fails a test that reads another package's source or folder unless the readers list names its package,
// and lets its own files, its testdata, files that arent Go source and files outside the module through
func TestReaderGuard(t *testing.T) {
	cases := []struct {
		name    string
		readers string
		own     string
		opened  []string
		fail    bool
	}{
		{"reading another package's Go file fails", "", "a", []string{"b/b.go"}, true},
		{"listing another package's folder fails", "", "a", []string{"b/"}, true},
		{"reading a package inside its own folder fails", "", "a", []string{"a/sub/sub.go"}, true},
		{"a listed reader passes", "a\n", "a", []string{"b/b.go", "b/"}, false},
		{"its own source and testdata pass", "", "a", []string{"a/a.go", "a/", "a/testdata/x.go"}, false},
		{"files that arent Go source pass", "", "a", []string{"go.mod", "notes/n.txt", "notes/"}, false},
		{"files outside the module pass", "", "a", []string{"/etc/hosts"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := guard(t, c.readers, c.own, c.opened...)
			if c.fail && (err == nil || !strings.Contains(out, "example.com/m/a reads another package's source")) {
				t.Errorf("want a failure naming example.com/m/a, got %v:\n%s", err, out)
			}
			if !c.fail && err != nil {
				t.Errorf("want a pass, got %v:\n%s", err, out)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests that scripts/ci-test.sh never skips a package a pull request's change can break, on a throwaway module with a git history

package testguard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// selector makes a module with packages a, b importing a, and c importing nothing, commits it, applies change, commits again,
// and gives back what ci-test.sh printed for the change in pr mode
func selector(t *testing.T, change func(dir string)) string {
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
	}
	for name, body := range files {
		write(t, filepath.Join(dir, name), body)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
		cmd.Dir = dir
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
	cmd.Env = append(os.Environ(), "TEST_MODE=pr", "TEST_REUSE=false", "TEST_BASE=HEAD~1", "GITHUB_STEP_SUMMARY=", "GOFLAGS=", "GOWORK=off")
	out, _ := cmd.CombinedOutput()
	return string(out)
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
		name   string
		change func(dir string)
		want   []string
	}{
		{"a change to a runs a and b, which imports it", func(dir string) {
			write(t, filepath.Join(dir, "a", "a.go"), "package a\n\nfunc A() int { return 4 }\n")
		}, []string{"2 of 3 packages picked", "example.com/m/a", "example.com/m/b"}},
		{"a test file that doesnt parse runs every package", func(dir string) {
			write(t, filepath.Join(dir, "a", "a_test.go"), "package a\n\nfunc TestA(t *testing.T) {\n")
		}, []string{"every package runs", "3 of 3 packages picked"}},
		{"a test file importing a missing package runs every package", func(dir string) {
			write(t, filepath.Join(dir, "c", "c_test.go"), "package c\n\nimport (\n\t\"testing\"\n\n\t\"example.com/m/nope\"\n)\n\nvar _ = nope.X\n\nfunc TestC(t *testing.T) {}\n")
		}, []string{"every package runs", "3 of 3 packages picked"}},
		{"a file renamed out of a runs a and b", func(dir string) {
			if err := os.Rename(filepath.Join(dir, "a", "x.go"), filepath.Join(dir, "c", "x.go")); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(dir, "c", "x.go"), "package c\n\nfunc X() int { return 2 }\n")
		}, []string{"example.com/m/a", "example.com/m/b", "3 of 3 packages picked"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := selector(t, c.change)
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

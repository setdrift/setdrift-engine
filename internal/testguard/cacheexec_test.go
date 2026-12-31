// tests that a package whose tests run other programs takes its result from Go's test cache only when .github/ci/cacheable-exec names every call

package testguard

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// the calls that run another program, os/exec's, and the ones that run one without importing os/exec, which ci-test.sh's rule wouldn't see
var (
	execCall  = regexp.MustCompile(`exec\.Command(Context)?\(`)
	otherExec = regexp.MustCompile(`os\.StartProcess\(|syscall\.(Exec|ForkExec)\(`)
)

// check that every exec call in a listed package's tests is the one the list names, and that no test runs a program any other way
// ci-test.sh runs every other package importing os/exec with -count=1, so a call added to a listed package fails here until its line is reviewed
func TestCacheableExecListed(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, ".github", "ci", "cacheable-exec"))
	if err != nil {
		t.Fatal(err)
	}
	// the list, the calls it names for each file, and the packages it names
	listed := map[string]int{}
	pkgs := map[string]bool{}
	for i, l := range strings.Split(string(b), "\n") {
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		f := strings.Fields(l)
		if len(f) < 4 {
			t.Errorf("cacheable-exec line %d has no reason: %q", i+1, l)
			continue
		}
		n, err := strconv.Atoi(f[2])
		if err != nil || n < 1 {
			t.Errorf("cacheable-exec line %d: the call count %q isnt a number above 0", i+1, f[2])
			continue
		}
		listed[f[0]+"/"+f[1]] = n
		pkgs[f[0]] = true
	}
	if len(listed) == 0 {
		t.Fatal("cacheable-exec lists nothing, the parse is broken")
	}
	seen := map[string]bool{}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); p != root && (strings.HasPrefix(n, ".") || strings.HasPrefix(n, "_") || n == "testdata" || n == "vendor" || n == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if otherExec.Match(src) {
			t.Errorf("%s runs a program without os/exec, use exec.Command so ci-test.sh always runs it", rel)
		}
		n := len(execCall.FindAll(src, -1))
		if !pkgs[filepath.ToSlash(filepath.Dir(rel))] {
			return nil
		}
		seen[rel] = true
		// checking if the file's calls match its line, a listed package's file with calls and no line is a call nobody reviewed
		if want := listed[rel]; n != want {
			t.Errorf("%s makes %d exec calls, cacheable-exec names %d, review the new call and update its line, or take the package off the list", rel, n, want)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for f := range listed {
		if !seen[f] {
			t.Errorf("cacheable-exec names %s, which isnt a test file", f)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

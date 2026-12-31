// tests that every package .github/ci/hermetic lists still looks hermetic, so ci-test.sh never takes a result from the cache for a test that reads what Go's cache can't see

package testguard

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// what makes a test's result depend on something Go's test cache doesn't key it by, the network, other programs, a cluster, or files outside its package
var (
	// imports that reach the network, run programs or talk to docker, kind or a real cluster
	leakyImport = regexp.MustCompile(`^(os/exec|net|net/http|net/rpc|syscall|github\.com/docker/.*|github\.com/testcontainers/.*|sigs\.k8s\.io/kind(/.*)?|sigs\.k8s\.io/controller-runtime/pkg/envtest(/.*)?|k8s\.io/client-go/tools/clientcmd(/.*)?|k8s\.io/client-go/rest)$`)
	// paths outside the package, absolute or up a directory, the temp folder and the home folder
	leakyPath = regexp.MustCompile("\"/(tmp|etc|var|usr|home|root|opt|proc|sys|dev|Users|private)(/|\")|`/(tmp|etc|var|usr|home|root|opt|proc|sys|dev|Users|private)/|\"\\.\\.\"|\"\\.\\./|os\\.TempDir\\(|os\\.UserHomeDir\\(|os\\.Getwd\\(|KUBECONFIG|DOCKER_HOST")
)

// scan takes a package directory and gives back why its tests don't look hermetic, empty when they do
func scan(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var why []string
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`"([^"\s]+)"`).FindAllSubmatch(importBlock(b), -1) {
			if p, _ := strconv.Unquote(string(m[0])); leakyImport.MatchString(p) {
				why = append(why, fmt.Sprintf("%s imports %s", e.Name(), p))
			}
		}
		if m := leakyPath.Find(b); m != nil {
			why = append(why, fmt.Sprintf("%s names %s", e.Name(), m))
		}
	}
	return why
}

// importBlock takes a Go file and gives back its import declarations
func importBlock(b []byte) []byte {
	s := string(b)
	i := strings.Index(s, "\nimport")
	if i < 0 {
		return nil
	}
	s = s[i:]
	if j := strings.Index(s, ")\n"); strings.HasPrefix(s, "\nimport (") && j > 0 {
		return []byte(s[:j])
	}
	if j := strings.Index(s[1:], "\n"); j > 0 {
		return []byte(s[:j+1])
	}
	return []byte(s)
}

// check that every listed package's tests still look hermetic, and that the list names real packages, once each, sorted
// HERMETIC_CANDIDATES=1 prints every package whose tests look hermetic, the start of the sandbox run that builds the list, see .github/ci/hermetic
func TestHermeticList(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("HERMETIC_CANDIDATES") == "1" {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() {
				return nil
			}
			if n := d.Name(); p != root && (strings.HasPrefix(n, ".") || strings.HasPrefix(n, "_") || n == "testdata" || n == "vendor" || n == "node_modules") {
				return filepath.SkipDir
			}
			tests, _ := filepath.Glob(filepath.Join(p, "*_test.go"))
			if len(tests) == 0 {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			if why := scan(t, p); len(why) == 0 {
				fmt.Println("candidate", filepath.ToSlash(rel))
			} else {
				fmt.Println("leaky", filepath.ToSlash(rel), "|", strings.Join(why, "; "))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(filepath.Join(root, ".github", "ci", "hermetic"))
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, l := range strings.Split(string(b), "\n") {
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		listed = append(listed, l)
	}
	if !slices.IsSorted(listed) || len(slices.Compact(slices.Clone(listed))) != len(listed) {
		t.Error("the hermetic list isnt sorted, or names a package twice")
	}
	for _, p := range listed {
		tests, _ := filepath.Glob(filepath.Join(root, p, "*_test.go"))
		if len(tests) == 0 {
			t.Errorf("the hermetic list names %s, which has no tests", p)
			continue
		}
		if why := scan(t, filepath.Join(root, p)); len(why) > 0 {
			t.Errorf("%s is listed hermetic, but %s, take it off the list or make the test hermetic", p, strings.Join(why, "; "))
		}
	}
}

// check that the scan finds each thing it looks for, on made-up test files
func TestHermeticScanFinds(t *testing.T) {
	cases := map[string]bool{
		"package x\n\nimport (\n\t\"os/exec\"\n)\n":                                         true,
		"package x\n\nimport \"net/http\"\n":                                                true,
		"package x\n\nimport (\n\t\"sigs.k8s.io/kind/pkg/cluster\"\n)\n":                    true,
		"package x\n\nimport (\n\tk \"k8s.io/client-go/tools/clientcmd\"\n)\n":              true,
		"package x\n\nimport \"testing\"\n\nvar p = \"/tmp/x\"\n":                           true,
		"package x\n\nimport \"testing\"\n\nvar p = \"../../testdata\"\n":                   true,
		"package x\n\nimport \"testing\"\n\nvar p = os.TempDir()\n":                         true,
		"package x\n\nimport (\n\t\"testing\"\n\t\"k8s.io/client-go/kubernetes/fake\"\n)\n": false,
		"package x\n\nimport \"testing\"\n\nvar p = \"testdata/a.yaml\"\n":                  false,
	}
	for src, leaky := range cases {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "a_test.go"), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := len(scan(t, dir)) > 0; got != leaky {
			t.Errorf("scan of %q: leaky %v, want %v", src, got, leaky)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

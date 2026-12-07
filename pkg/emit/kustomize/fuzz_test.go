// fuzzes the names that become paths, so no cluster, kind or group name can make a path that leaves its directory

package kustomize

import (
	"path/filepath"
	"strings"
	"testing"
)

// one takes the function name, its input and the path it gave, and fails the test unless p is a single path element that names something inside its directory
func one(t *testing.T, fn, in, p string) {
	t.Helper()
	// checking if p is empty, a dot name or holds a separator, if so it could leave its directory
	if p == "" || p == "." || p == ".." || strings.ContainsAny(p, "/\\") || filepath.Base(p) != p {
		t.Fatalf("%s(%q) = %q: not one path element", fn, in, p)
	}
}

// check that SafeName, KindDir and ClusterDir always give one path element inside their directory, whatever the kind and group
func FuzzPathNames(f *testing.F) {
	// seeding the corpus with names that try to leave the directory
	for _, s := range []string{"", ".", "..", "../../x", "a/b", "C:\\x", "rbac:role", "...."} {
		f.Add(s, s)
	}
	f.Fuzz(func(t *testing.T, group, kind string) {
		// SafeName may give back "" or dots, but never a separator
		one(t, "SafeName", kind, "x"+SafeName(kind))
		one(t, "KindDir", kind, KindDir(group+"/v1", kind))
		one(t, "KindDir", kind, KindDir("v1", kind))
		root := filepath.Join("out", "clusters")
		dir := ClusterDir("out", kind)
		// checking if the cluster directory isnt directly under out/clusters, if so the name escaped it
		if filepath.Dir(dir) != root {
			t.Fatalf("ClusterDir(out, %q) = %q: not inside %s", kind, dir, root)
		}
		one(t, "ClusterDir", kind, filepath.Base(dir))
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

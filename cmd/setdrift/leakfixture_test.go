// tests end to end that what the second security gap hunt found leaking leaves no trace in an export, its files or its snapshots

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"setdrift.io/setdrift-engine/internal/leakfixture"
)

// check that no value of any gap hunt case survives export, in any file it writes or anything it prints, plain or under base64 and gzip
func TestGapHuntValuesDontSurviveExport(t *testing.T) {
	in, out := t.TempDir(), t.TempDir()
	cases := leakfixture.Cases()
	var values []string
	// writing each case to its own file
	for i, c := range cases {
		if err := os.WriteFile(filepath.Join(in, fmt.Sprintf("%02d.yaml", i)), c.YAML(), 0o600); err != nil {
			t.Fatal(err)
		}
		values = append(values, c.Values...)
	}
	// invoking runCmd to export the manifests, its defined in cmd_test.go
	stdout, stderr, err := runCmd(t, "export", "--from-dir", in, "--cluster-name", "leak", "-o", out)
	if err != nil {
		t.Fatalf("export: %v\n%s", err, stderr)
	}
	// check fails the test for each value found in text, naming the case it came from
	check := func(where, text string) {
		t.Helper()
		for _, v := range leakfixture.Holds(text, values) {
			for _, c := range cases {
				for _, cv := range c.Values {
					if cv == v {
						t.Errorf("%s holds a value of %s", where, c)
					}
				}
			}
		}
	}
	check("export's output", stdout+stderr)
	files := 0
	err = filepath.WalkDir(out, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path) // #nosec G304 -- a file the test's own export wrote
		if err != nil {
			return err
		}
		files++
		rel, _ := filepath.Rel(out, path)
		check(rel, string(b))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < len(cases) {
		t.Fatalf("export wrote %d files for %d objects", files, len(cases))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

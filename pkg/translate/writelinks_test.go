// tests that Write refuses a link in the translation's directory rather than writing through it out of the export

package translate

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that Write writes only regular files of its own, a link planted in a shared export's translation, or as the translations directory, could point outside the export
func TestWriteRefusesLinks(t *testing.T) {
	// checking if its windows, if so the test is skipped since a link needs privileges there
	if runtime.GOOS == "windows" {
		t.Skip("links need privileges on Windows")
	}
	// invoking translateObjs for a translation to write, its defined in misshapen_test.go
	r := translateObjs(t, platform.EKS, platform.AKS, nil, Source{}, "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: settings, namespace: shop}")
	// each case plants its link, given the export's root and a directory outside it, and gives back the file outside that must stay as it was
	cases := map[string]func(t *testing.T, root, outside string) string{
		"a file": func(t *testing.T, root, outside string) string {
			dir := filepath.Join(root, filepath.FromSlash(r.Dir))
			if err := os.MkdirAll(dir, 0o750); err != nil {
				t.Fatal(err)
			}
			// the stamp, so Write takes the directory as a translation
			if err := os.WriteFile(filepath.Join(dir, StampFile), []byte("code: "+r.Code+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			victim := filepath.Join(outside, "notes.md")
			if err := os.Symlink(victim, filepath.Join(dir, "README.md")); err != nil {
				t.Fatal(err)
			}
			return victim
		},
		"the translations directory": func(t *testing.T, root, outside string) string {
			if err := os.Symlink(outside, filepath.Join(root, "translations")); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(outside, filepath.Base(r.Dir), "README.md")
		},
	}
	// going through each case
	for name, plant := range cases {
		t.Run(name, func(t *testing.T) {
			root, outside := t.TempDir(), t.TempDir()
			victim := plant(t, root, outside)
			// checking if the victim is a file, if so it holds text Write mustnt replace
			if filepath.Dir(victim) == outside {
				if err := os.WriteFile(victim, []byte("the shop's notes\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// invoking Write, its defined in write.go
			err := Write(root, r, nil, "test", RestoreInfo{Cluster: "prod"})
			// checking if the link was refused
			if err == nil || !strings.Contains(err.Error(), "isn't followed") {
				t.Fatalf("got %v, want the link refused", err)
			}
			got, _ := os.ReadFile(victim)
			// checking if the file outside the export was written
			if strings.Contains(string(got), "translate") {
				t.Fatalf("the file outside the export was written: %q", got)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

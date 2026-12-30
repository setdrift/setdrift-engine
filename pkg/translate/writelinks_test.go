// tests that Write refuses a link in the translation's directory rather than writing through it out of the export

package translate

import (
	"errors"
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

// check that noLinkedDir refuses what is neither a link nor a directory where translations/ goes, like a Windows junction, a regular file stands in for one
func TestNoLinkedDirRefusesNonDirectories(t *testing.T) {
	file := filepath.Join(t.TempDir(), "translations")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// checking if it was passed, the translation's own directory is under the file, so only translations/ can refuse it
	if err := noLinkedDir(filepath.Join(file, "te2a")); err == nil || !strings.Contains(err.Error(), "isn't a directory") {
		t.Fatalf("got %v, want the file refused", err)
	}
}

// check that Write replaces a hardlink planted in a translation it wrote before, rather than writing through it to the file outside the export it shares data with
func TestWriteReplacesHardlinks(t *testing.T) {
	// invoking translateObjs for a translation to write, its defined in misshapen_test.go
	r := translateObjs(t, platform.EKS, platform.AKS, nil, Source{}, "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: settings, namespace: shop}")
	root, outside := t.TempDir(), t.TempDir()
	// invoking Write once, so the translation is there with its stamp
	if err := Write(root, r, nil, "test", RestoreInfo{Cluster: "prod"}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, filepath.FromSlash(r.Dir))
	victim := filepath.Join(outside, "notes.md")
	if err := os.WriteFile(victim, []byte("the shop's notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// planting the hardlink in place of each file Write writes
	for _, name := range []string{"README.md", "RESTORE.md", "kustomization.yaml", StampFile} {
		p := filepath.Join(dir, name)
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(victim, p); err != nil {
			t.Skipf("hardlinks arent supported here: %v", err)
		}
	}
	// invoking Write again, its defined in write.go
	if err := Write(root, r, nil, "test", RestoreInfo{Cluster: "prod"}); err != nil {
		t.Fatal(err)
	}
	// checking if the file outside the export was written
	if got, _ := os.ReadFile(victim); string(got) != "the shop's notes\n" {
		t.Fatalf("the file outside the export was written: %q", got)
	}
	// checking each file is the translation's own again, and no new file was left beside it
	readme, err := os.ReadFile(filepath.Join(dir, "README.md"))
	if err != nil || !strings.Contains(string(readme), "translate") {
		t.Errorf("README.md wasnt rewritten: %v %q", err, readme)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("a new file was left beside the translation: %s", e.Name())
		}
	}
}

// check that writeFile writes a name as long as a file system takes, keeps a replaced file's permissions, refuses a read-only file, and makes its new file beside the one it writes
func TestWriteFile(t *testing.T) {
	dir := t.TempDir()
	long := filepath.Join(dir, strings.Repeat("a", 250)+".yaml")
	// the system's temporary directory isnt there, so a new file made in it rather than beside the one written fails
	for _, k := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(k, filepath.Join(dir, "missing"))
	}
	// invoking writeFile, its defined in write.go, for a new file and again to replace it
	for _, text := range []string{"one", "two"} {
		if err := writeFile(long, []byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	// checking if its windows, if so the permissions below dont apply
	if runtime.GOOS == "windows" {
		return
	}
	p := filepath.Join(dir, "README.md")
	if err := os.WriteFile(p, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(p, []byte("two")); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("the rewritten file is %v %v, want 0644", fi.Mode(), err)
	}
	// checking if its root, who can write a read-only file
	if os.Getuid() == 0 {
		return
	}
	if err := os.Chmod(p, 0o400); err != nil {
		t.Fatal(err)
	}
	err := writeFile(p, []byte("three"))
	got, _ := os.ReadFile(p)
	if !errors.Is(err, os.ErrPermission) || string(got) != "two" {
		t.Errorf("a read-only file got %v and holds %q, want it refused", err, got)
	}
}

// check that new files a stopped run left dont make a translation's directory someone else's, and the next Write removes them
func TestWriteRemovesStaleTemps(t *testing.T) {
	// invoking translateObjs for a translation to write, its defined in misshapen_test.go
	r := translateObjs(t, platform.EKS, platform.AKS, nil, Source{}, "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: settings, namespace: shop}")
	const stale = tempPrefix + "123" + tempSuffix
	// each case is what the directory holds before Write, and whether Write takes it
	for name, c := range map[string]struct {
		files []string
		ok    bool
	}{
		"only a stale file":      {[]string{stale}, true},
		"the decisions":          {[]string{stale, DecisionsFile}, true},
		"a translation":          {[]string{stale, StampFile, "README.md"}, true},
		"someone else's":         {[]string{stale, "notes.md"}, false},
		"a name like a new file": {[]string{"notes" + tempSuffix}, false},
		"an empty directory":     {nil, false},
		"the prefix alone":       {[]string{tempPrefix + "notes.md"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, filepath.FromSlash(r.Dir))
			if err := os.MkdirAll(dir, 0o750); err != nil {
				t.Fatal(err)
			}
			for _, f := range c.files {
				if err := os.WriteFile(filepath.Join(dir, f), []byte("[]\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// invoking Write, its defined in write.go
			err := Write(root, r, nil, "test", RestoreInfo{Cluster: "prod"})
			if (err == nil) != c.ok {
				t.Fatalf("Write: %v, want ok %v", err, c.ok)
			}
			if len(c.files) == 0 || c.files[0] != stale {
				return
			}
			// checking the stale file is removed only from a directory Write takes
			if _, err := os.Stat(filepath.Join(dir, stale)); os.IsNotExist(err) != c.ok {
				t.Errorf("the stale file: %v, want it removed %v", err, c.ok)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

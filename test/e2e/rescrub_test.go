package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// check rescrub.sh rewrites only a run folder: it refuses a folder outside the cache or without the run's marker, a link to one too,
// follows a link inside the cache to a run folder, never touches .git, and fails when it finds no file
func TestRescrubOnlyARunFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the e2e scripts run on macOS and Linux")
	}
	script, err := filepath.Abs("rescrub.sh")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	cache := filepath.Join(tmp, "cache")
	secret := "greeting sd-fake-s3cr3t-Zq7Lm2Px9Wv4\n"
	png := "\x89PNG\r\n\x1a\n\x00\x00"
	write := func(p, s string) {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// a folder that isnt a run's, outside the cache, with what the round-2 review saw rewritten
	other := filepath.Join(tmp, "repo")
	write(filepath.Join(other, "values.yaml"), "shop:\n  greeting: sd-fake-s3cr3t-Zq7Lm2Px9Wv4\n")
	write(filepath.Join(other, "logo.png"), png)
	write(filepath.Join(other, ".git", "objects", "ab", "cdef"), "x\x00\x01")
	unmarked := filepath.Join(cache, "setdrift-e2e", "groundtruth-unmarked")
	write(filepath.Join(unmarked, "a.log"), secret)
	run := filepath.Join(cache, "setdrift-e2e", "groundtruth-run")
	write(filepath.Join(run, ".setdrift-e2e-run"), "")
	write(filepath.Join(run, "capture", "a.log"), secret)
	write(filepath.Join(run, ".git", "HEAD"), "ref: "+secret)
	empty := filepath.Join(cache, "setdrift-e2e", "groundtruth-empty")
	write(filepath.Join(empty, ".setdrift-e2e-run"), "")
	linkOut := filepath.Join(cache, "setdrift-e2e", "groundtruth-link-out")
	linkIn := filepath.Join(tmp, "link-in")
	if err := os.Symlink(other, linkOut); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(run, linkIn); err != nil {
		t.Fatal(err)
	}
	rescrub := func(dir string) (string, int) {
		cmd := exec.Command("/bin/bash", script, dir)
		cmd.Env = append(os.Environ(), "XDG_CACHE_HOME="+cache)
		out, err := cmd.CombinedOutput()
		if e, ok := err.(*exec.ExitError); ok {
			return string(out), e.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return string(out), 0
	}
	for _, dir := range []string{other, unmarked, linkOut, filepath.Join(run, "capture")} {
		if out, rc := rescrub(dir); rc != 2 || !strings.Contains(out, "REFUSED") {
			t.Errorf("%s: want it refused, exit 2, got %d:\n%s", dir, rc, out)
		}
	}
	for p, want := range map[string]string{filepath.Join(other, "values.yaml"): "sd-fake-s3cr3t", filepath.Join(other, "logo.png"): "PNG",
		filepath.Join(other, ".git", "objects", "ab", "cdef"): "x", filepath.Join(unmarked, "a.log"): "sd-fake-s3cr3t"} {
		if b, _ := os.ReadFile(p); !strings.Contains(string(b), want) {
			t.Errorf("a refused folder's %s was rewritten: %q", p, b)
		}
	}
	if out, rc := rescrub(empty); rc != 1 || !strings.Contains(out, "holds no file") {
		t.Errorf("want a folder with no file to fail, got %d:\n%s", rc, out)
	}
	if out, rc := rescrub(linkIn); rc != 0 || !strings.Contains(out, "of 1 files") {
		t.Errorf("want a link to a run folder followed, its one file, got %d:\n%s", rc, out)
	}
	if b, _ := os.ReadFile(filepath.Join(run, "capture", "a.log")); strings.Contains(string(b), "Zq7Lm2Px9Wv4") {
		t.Errorf("the run folder's file kept the secret: %s", b)
	}
	if b, _ := os.ReadFile(filepath.Join(run, ".git", "HEAD")); string(b) != "ref: "+secret {
		t.Errorf(".git was touched: %q", b)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

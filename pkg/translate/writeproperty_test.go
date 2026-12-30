// tests that writeFile ends as writing the file in place would, for every name length and every thing that can be there, except that it never writes through a link

package translate

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// check that for every name length and state, writeFile succeeds when os.WriteFile does and leaves the same contents and permissions
func TestWriteFileProperty(t *testing.T) {
	// checking if its windows, if so the test is skipped since permissions and links differ there
	if runtime.GOOS == "windows" {
		t.Skip("permissions and links differ on Windows")
	}
	// each state plants what is at p before the write, outside is a file in another directory
	chmod := func(mode os.FileMode) func(p, outside string) error {
		return func(p, _ string) error {
			if err := os.WriteFile(p, []byte("the old and longer contents"), 0o600); err != nil {
				return err
			}
			return os.Chmod(p, mode)
		}
	}
	states := map[string]func(p, outside string) error{
		"nothing":     func(_, _ string) error { return nil },
		"0200":        chmod(0o200),
		"0400":        chmod(0o400),
		"0444":        chmod(0o444),
		"0600":        chmod(0o600),
		"0640":        chmod(0o640),
		"0644":        chmod(0o644),
		"0666":        chmod(0o666),
		"0755":        chmod(0o755),
		"a directory": func(p, _ string) error { return os.Mkdir(p, 0o750) },
		"a hardlink":  func(p, outside string) error { return os.Link(outside, p) },
		"a symlink":   func(p, outside string) error { return os.Symlink(outside, p) },
	}
	n := 0
	for _, length := range []int{1, 16, 100, 200, 230, 239, 240, 241, 245, 250, 254, 255} {
		for state, plant := range states {
			n++
			name := strings.Repeat("a", length)
			// invoking run for one write, it gives back the error, what the file holds after, its permissions and what the file outside holds
			run := func(write func(string, []byte) error) (error, string, os.FileMode, string) {
				dir, outside := t.TempDir(), filepath.Join(t.TempDir(), "notes")
				if err := os.WriteFile(outside, []byte("the shop's notes"), 0o600); err != nil {
					t.Fatal(err)
				}
				p := filepath.Join(dir, name)
				if err := plant(p, outside); err != nil {
					t.Fatal(err)
				}
				err := write(p, []byte("new"))
				var mode os.FileMode
				if fi, serr := os.Stat(p); serr == nil {
					mode = fi.Mode()
					_ = os.Chmod(p, 0o700) //#nosec G302 -- making it readable to check it
				}
				got, _ := os.ReadFile(p)
				other, _ := os.ReadFile(outside)
				if entries, derr := os.ReadDir(dir); derr != nil || len(entries) > 1 {
					t.Errorf("%d bytes, %s: a new file was left: %v %v", length, state, entries, derr)
				}
				return err, string(got), mode, string(other)
			}
			err, got, mode, outside := run(writeFile)
			// checking if the file outside was written, it never is
			if outside != "the shop's notes" {
				t.Errorf("%d bytes, %s: the file outside was written: %q", length, state, outside)
			}
			switch state {
			case "a symlink":
				if err == nil {
					t.Errorf("%d bytes, %s: want it refused", length, state)
				}
			case "a hardlink":
				if err != nil || got != "new" {
					t.Errorf("%d bytes, %s: %v %q, want it replaced", length, state, err, got)
				}
			default:
				werr, wgot, wmode, _ := run(func(p string, b []byte) error { return os.WriteFile(p, b, 0o600) })
				if (err == nil) != (werr == nil) || got != wgot || mode != wmode {
					t.Errorf("%d bytes, %s: %v %q %v, writing in place gives %v %q %v", length, state, err, got, mode, werr, wgot, wmode)
				}
			}
		}
	}
	t.Logf("%d writes", n)
}

// check that the same write spelled other ways works too, a name of other characters or bytes, a path relative to where setdrift runs, and empty or no contents
func TestWriteFileSpellings(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("sub", 0o750); err != nil {
		t.Fatal(err)
	}
	names := []string{"a b", ".hidden", "-n", "a*[b]?", "caf\u00e9", strings.Repeat("\u00e9", 120), "README.md", "readme.MD", "x.tmp", "setdrift-x.tmp"}
	n := 0
	for _, name := range names {
		for _, dir := range []string{"", "./", "sub/", "./sub/", "sub//", "sub/../sub/"} {
			for _, b := range [][]byte{[]byte("new"), {}, nil} {
				n++
				p := dir + name
				if err := writeFile(p, b); err != nil {
					t.Fatalf("%q: %v", p, err)
				}
				if got, err := os.ReadFile(p); err != nil || string(got) != string(b) {
					t.Fatalf("%q holds %q %v, want %q", p, got, err, b)
				}
			}
		}
	}
	t.Logf("%d writes", n)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

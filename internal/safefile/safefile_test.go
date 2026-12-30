// tests that safefile writes and reads only regular files and directories, never through a link planted where it writes

package safefile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// skipWindows skips a test that plants a link, a link needs privileges on Windows
func skipWindows(t *testing.T) {
	t.Helper()
	// checking if its windows, if so the test is skipped
	if runtime.GOOS == "windows" {
		t.Skip("links need privileges on Windows")
	}
}

// check that WriteFile, WritePrivate, CreateFile and ReadFile refuse a link, to a file or to nothing, and leave what it points at as it was
func TestRefusesLinks(t *testing.T) {
	skipWindows(t)
	for name, do := range map[string]func(string) error{
		"WriteFile":    func(p string) error { return WriteFile(p, []byte("shop"), 0o644) },
		"WritePrivate": func(p string) error { return WritePrivate(p, []byte("shop")) },
		"CreateFile":   func(p string) error { _, err := CreateFile(p, []byte("shop"), 0o600); return err },
		"ReadFile":     func(p string) error { _, err := ReadFile(p); return err },
	} {
		for _, dangling := range []bool{false, true} {
			dir, outside := t.TempDir(), t.TempDir()
			target := filepath.Join(outside, "elsewhere")
			// checking if the link points at a file, if so the file is made
			if !dangling {
				if err := os.WriteFile(target, []byte("outside"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			p := filepath.Join(dir, "f")
			if err := os.Symlink(target, p); err != nil {
				t.Fatal(err)
			}
			// checking if the link was refused
			if err := do(p); err == nil || !strings.Contains(err.Error(), "isn't followed") {
				t.Errorf("%s, dangling %v: %v, want the link refused", name, dangling, err)
			}
			got, err := os.ReadFile(target)
			// checking if the file outside changed, or one was made where the link points to nothing
			if dangling && !errors.Is(err, os.ErrNotExist) || !dangling && string(got) != "outside" {
				t.Errorf("%s, dangling %v: outside = %q, %v", name, dangling, got, err)
			}
		}
	}
}

// check that WriteFile replaces a hardlink rather than writing through it, keeps a replaced file's mode, and that WritePrivate makes the file 0600 whatever it was
func TestReplaces(t *testing.T) {
	skipWindows(t)
	dir, outside := t.TempDir(), t.TempDir()
	target := filepath.Join(outside, "elsewhere")
	if err := os.WriteFile(target, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "f")
	if err := os.Link(target, p); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(p, []byte("shop"), 0o600); err != nil {
		t.Fatal(err)
	}
	// checking if the file outside kept its contents
	if got, _ := os.ReadFile(target); string(got) != "outside" {
		t.Errorf("outside = %q, written through the hardlink", got)
	}
	// checking if the replaced file kept its mode
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o640 {
		t.Errorf("mode %v, %v, want 0640", fi.Mode().Perm(), err)
	}
	if err := WritePrivate(p, []byte("shop")); err != nil {
		t.Fatal(err)
	}
	// checking if WritePrivate made it 0600
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, %v, want 0600", fi.Mode().Perm(), err)
	}
	// checking if a new file gets the mode asked for
	if err := WriteFile(filepath.Join(dir, "new"), []byte("shop"), 0o644); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "new")); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("new file mode %v, %v, want 0644", fi.Mode().Perm(), err)
	}
}

// check that CreateFile writes a new file, leaves an existing regular one as it is, and ReadFile reads a missing one as empty
func TestCreateFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".gitignore")
	if created, err := CreateFile(p, []byte("*\n"), 0o600); err != nil || !created {
		t.Fatalf("first: %v %v", created, err)
	}
	if err := os.WriteFile(p, []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// checking if a second call leaves the owner's file
	if created, err := CreateFile(p, []byte("*\n"), 0o600); err != nil || created {
		t.Fatalf("second: %v %v", created, err)
	}
	if got, _ := ReadFile(p); string(got) != "mine\n" {
		t.Errorf("got %q, want the owner's file", got)
	}
	if got, err := ReadFile(p + ".missing"); err != nil || got != nil {
		t.Errorf("missing: %q %v", got, err)
	}
}

// check that NotLinkedDir refuses anything but a directory where one goes and passes a directory or nothing
func TestNotLinkedDir(t *testing.T) {
	skipWindows(t)
	dir := t.TempDir()
	link := filepath.Join(dir, "verify")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	if err := NotLinkedDir(link); err == nil {
		t.Error("a linked directory was passed")
	}
	if err := NotLinkedDir(dir); err != nil {
		t.Error(err)
	}
	if err := NotLinkedDir(filepath.Join(dir, "none")); err != nil {
		t.Error(err)
	}
}

// check that NotLinkedDir refuses what is neither a link nor a directory, like a Windows junction, a regular file stands in for one
func TestNotLinkedDirRefusesNonDirectories(t *testing.T) {
	file := filepath.Join(t.TempDir(), "verify")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := NotLinkedDir(file); err == nil {
		t.Error("a file was passed as a directory")
	}
}

// check that only a regular file or a directory is plain, a Windows junction reads as irregular, and that CheckEntry refuses the rest
func TestCheckEntry(t *testing.T) {
	plain := map[fs.FileMode]bool{0: true, 0o600: true, fs.ModeDir: true, fs.ModeDir | 0o700: true,
		fs.ModeSymlink: false, fs.ModeIrregular: false, fs.ModeNamedPipe: false, fs.ModeSocket: false, fs.ModeDevice: false}
	// going through each mode
	for mode, want := range plain {
		if got := IsPlain(mode); got != want {
			t.Errorf("IsPlain(%v) = %v, want %v", mode, got, want)
		}
		if err := CheckEntry("verify", mode); (err == nil) != want {
			t.Errorf("CheckEntry(%v) = %v, want refused %v", mode, err, !want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

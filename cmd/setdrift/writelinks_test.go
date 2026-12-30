// tests that verify's reports and export's .gitignore and snapshots are never written through a link planted in a shared export

package main

import (
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// skipLinks skips a test that plants a link, a link needs privileges on Windows
func skipLinks(t *testing.T) {
	t.Helper()
	// checking if its windows, if so the test is skipped
	if goruntime.GOOS == "windows" {
		t.Skip("links need privileges on Windows")
	}
}

// mustSymlink plants a link at p pointing at target
func mustSymlink(t *testing.T, target, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
}

// check that writeVerifyReport refuses a linked verify/, a .gitignore link, to a file or to nothing, and a link where a report goes, writing nothing outside the export
func TestVerifyReportRefusesLinks(t *testing.T) {
	skipLinks(t)
	at := time.Date(2026, 11, 20, 19, 14, 2, 0, time.UTC)
	doc := verifyDocument{Cluster: "shop"}
	report := "2026-11-20T191402Z-shop-report"
	for name, plant := range map[string]func(dir, outside string){
		"verify dir": func(dir, outside string) { mustSymlink(t, outside, dir) },
		"gitignore": func(dir, outside string) {
			mustSymlink(t, filepath.Join(outside, "f"), filepath.Join(dir, ".gitignore"))
		},
		"dangling gitignore": func(dir, outside string) {
			mustSymlink(t, filepath.Join(outside, "none"), filepath.Join(dir, ".gitignore"))
		},
		"json report": func(dir, outside string) {
			mustSymlink(t, filepath.Join(outside, "f"), filepath.Join(dir, report+".json"))
		},
		"md report": func(dir, outside string) {
			mustSymlink(t, filepath.Join(outside, "f"), filepath.Join(dir, report+".md"))
		},
	} {
		dir, outside := filepath.Join(t.TempDir(), "verify"), t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "f"), []byte("outside"), 0o600); err != nil {
			t.Fatal(err)
		}
		plant(dir, outside)
		// invoking writeVerifyReport, its defined in verifyreport.go
		if _, err := writeVerifyReport(dir, doc, at, true); err == nil || !strings.Contains(err.Error(), "isn't followed") {
			t.Errorf("%s: %v, want the link refused", name, err)
		}
		entries, err := os.ReadDir(outside)
		// checking if anything outside changed, only f should be there, as it was
		if b, _ := os.ReadFile(filepath.Join(outside, "f")); err != nil || len(entries) != 1 || string(b) != "outside" {
			t.Errorf("%s: outside holds %d entries, f = %q, %v", name, len(entries), b, err)
		}
	}
}

// check that writeVerifyReport keeps an owner's .gitignore and makes a report 0600 even over a looser one
func TestVerifyReportKeepsGitignore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "verify")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	gi := filepath.Join(dir, ".gitignore")
	if err := os.WriteFile(gi, []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 20, 19, 14, 2, 0, time.UTC)
	md := filepath.Join(dir, "2026-11-20T191402Z-shop-report.md")
	if err := os.WriteFile(md, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := writeVerifyReport(dir, verifyDocument{Cluster: "shop"}, at, true); err != nil {
		t.Fatal(err)
	}
	// checking if the owner's .gitignore is as they made it
	if b, _ := os.ReadFile(gi); string(b) != "mine\n" {
		t.Errorf(".gitignore = %q, want the owner's", b)
	}
	// checking if its not windows, if so the report replaced must be its owner's alone
	if fi, err := os.Stat(md); goruntime.GOOS != "windows" && (err != nil || fi.Mode().Perm() != 0o600) {
		t.Errorf("report mode %v, %v, want 0600", fi.Mode().Perm(), err)
	}
}

// check that ignoreSnapshots refuses a .gitignore link, to a file or to nothing, and replaces a hardlink rather than appending through it
func TestIgnoreSnapshotsRefusesLinks(t *testing.T) {
	skipLinks(t)
	for _, dangling := range []bool{false, true} {
		out, outside := t.TempDir(), t.TempDir()
		target := filepath.Join(outside, "f")
		// checking if the link points at a file, if so the file is made
		if !dangling {
			if err := os.WriteFile(target, []byte("outside\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		mustSymlink(t, target, filepath.Join(out, ".gitignore"))
		// invoking ignoreSnapshots, its defined in export.go
		if err := ignoreSnapshots(out); err == nil || !strings.Contains(err.Error(), "isn't followed") {
			t.Errorf("dangling %v: %v, want the link refused", dangling, err)
		}
		b, err := os.ReadFile(target)
		// checking if the file outside is as it was, or still not there
		if dangling && err == nil || !dangling && string(b) != "outside\n" {
			t.Errorf("dangling %v: outside = %q, %v", dangling, b, err)
		}
	}
	out, outside := t.TempDir(), t.TempDir()
	target := filepath.Join(outside, "f")
	if err := os.WriteFile(target, []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gi := filepath.Join(out, ".gitignore")
	if err := os.Link(target, gi); err != nil {
		t.Fatal(err)
	}
	if err := ignoreSnapshots(out); err != nil {
		t.Fatal(err)
	}
	// checking if the line went into the export's .gitignore and not the file outside
	if b, _ := os.ReadFile(gi); !strings.Contains(string(b), "outside\n") || !strings.Contains(string(b), gitignoreLine) {
		t.Errorf(".gitignore = %q", b)
	}
	if b, _ := os.ReadFile(target); string(b) != "outside\n" {
		t.Errorf("outside = %q, appended through the hardlink", b)
	}
}

// check that writeSnapshots refuses the export's snapshots/ as a link, a cloned export could hold one pointing outside it
func TestWriteSnapshotsRefusesLinkedDir(t *testing.T) {
	skipLinks(t)
	out, outside := t.TempDir(), t.TempDir()
	mustSymlink(t, outside, filepath.Join(out, snapshotsDir))
	o := &exportOptions{output: out}
	// invoking writeSnapshots, its defined in export.go
	err := o.writeSnapshots(&snapshotv1alpha1.Snapshot{}, filepath.Join(out, snapshotsDir, "shop.pb"), "")
	if err == nil || !strings.Contains(err.Error(), "isn't followed") {
		t.Errorf("%v, want the link refused", err)
	}
	// checking if nothing was written outside
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("outside holds %d entries", len(entries))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

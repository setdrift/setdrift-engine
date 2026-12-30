// tests that translate refuses a link in cloud-resources/ rather than following it out of the export

package translate

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// check that translate reads only regular files from cloud-resources/, a link planted there, like in a shared export, could point at a file outside it
func TestHeldObjectsRefusesLinks(t *testing.T) {
	// checking if its windows, if so the test is skipped since a link needs privileges there
	if runtime.GOOS == "windows" {
		t.Skip("links need privileges on Windows")
	}
	root, outside := t.TempDir(), t.TempDir()
	// writing a file outside the export for the link to point at
	secret := filepath.Join(outside, "elsewhere.yaml")
	if err := os.WriteFile(secret, []byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: elsewhere}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "cloud-resources")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	// planting the link in cloud-resources/
	if err := os.Symlink(secret, filepath.Join(dir, "bucket.yaml")); err != nil {
		t.Fatal(err)
	}
	// invoking heldObjects to read cloud-resources/, its defined in exportsource.go
	objs, err := heldObjects(root)
	// checking if the link was refused, if not the file outside was read
	if err == nil || !strings.Contains(err.Error(), "isn't a regular file") {
		t.Fatalf("got %d objects and error %v, want the link refused", len(objs), err)
	}
}

// check that translate refuses cloud-resources/ itself as a link, rather than reading it as an export with nothing held
func TestHeldObjectsRefusesLinkedDirectory(t *testing.T) {
	// checking if its windows, if so the test is skipped since a link needs privileges there
	if runtime.GOOS == "windows" {
		t.Skip("links need privileges on Windows")
	}
	root := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "cloud-resources")); err != nil {
		t.Fatal(err)
	}
	// invoking heldObjects, its defined in exportsource.go
	if _, err := heldObjects(root); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("got %v, want the link refused", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests which files and directories snapshot scan reads, links, extensions in any case, other text and files it cant read, so nothing is skipped without saying so

package main

import (
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// scanSecret is a manifest with one value to find, under a secret-like name
const scanSecret = "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop}\ndata:\n  DB_PASSWORD: Hunter2Hunter2\n"

// writeFiles takes a directory and files by their path under it and writes each
func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// wantExit1 takes a scan's error and fails the test unless the scan ended with status 1, an exitError or an error
func wantExit1(t *testing.T, label string, err error) {
	t.Helper()
	var ee *exitError
	if err == nil || (errors.As(err, &ee) && ee.code != 1) {
		t.Errorf("%s: err = %v, want exit status 1", label, err)
	}
}

// noValue fails the test when the output holds the value
func noValue(t *testing.T, label string, out ...string) {
	t.Helper()
	if strings.Contains(strings.Join(out, ""), "Hunter2") {
		t.Errorf("%s: the output holds the value", label)
	}
}

// check that a root given as a link to a directory is walked, a link to a directory inside the tree is followed, and a loop of links ends
func TestSnapshotScanFollowsLinks(t *testing.T) {
	base := t.TempDir()
	writeFiles(t, base, map[string]string{"real/app.yaml": scanSecret, "tree/plain.yaml": "a: b\n"})
	// linking the root, a directory in the tree, and a loop back to the tree
	for link, target := range map[string]string{"root": "real", "tree/sub": "../real", "tree/loop": "."} {
		if err := os.Symlink(target, filepath.Join(base, link)); err != nil {
			t.Fatal(err)
		}
	}
	for name, path := range map[string]string{"root link": filepath.Join(base, "root"), "link in the tree": filepath.Join(base, "tree")} {
		stdout, stderr, err := runCmd(t, "snapshot", "scan", path)
		wantExit1(t, name, err)
		if !strings.Contains(stdout, "ConfigMap shop/app  data.DB_PASSWORD") {
			t.Errorf("%s: stdout = %q, stderr = %q", name, stdout, stderr)
		}
		if strings.Contains(stderr, "no value looks like a credential") {
			t.Errorf("%s: stderr = %q, said clean", name, stderr)
		}
		noValue(t, name, stdout, stderr)
	}
}

// check that a link to nothing is named as not scanned, never skipped
func TestSnapshotScanBrokenLink(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"a.yaml": "a: b\n"})
	if err := os.Symlink("missing.yaml", filepath.Join(dir, "gone.yaml")); err != nil {
		t.Fatal(err)
	}
	_, stderr, err := runCmd(t, "snapshot", "scan", dir)
	if err == nil || !strings.Contains(err.Error(), "gone.yaml") {
		t.Errorf("err = %v, want the link named", err)
	}
	if strings.Contains(stderr, "no value looks like a credential") {
		t.Errorf("stderr = %q, said clean", stderr)
	}
}

// gzipped takes text and gives it back compressed with gzip
func gzipped(t *testing.T, s string) string {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// check that an extension in upper case is read, a backup copy and other text files are read as text, and Markdown and compressed or binary files are listed as not scanned by path
func TestSnapshotScanFileKinds(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"cm.YAML":         scanSecret,
		"cm.yaml.bak":     scanSecret,
		"notes.txt":       "DB_PASS=Hunter2Hunter2\n",
		"env":             "PGPASSWORD=Hunter2Hunter2\n",
		"cm.yaml.gz":      gzipped(t, scanSecret),
		"cm.json.zst":     "\x28\xb5\x2f\xfd\x00\x00",
		"README.md":       "nothing here\n",
		"logo.png":        "\x89PNG\r\n\x1a\n\x00\x00",
		"Snap.JSON":       `{"kind":"ConfigMap","metadata":{"name":"s","namespace":"shop"},"data":{"token":"Hunter2Hunter2"}}`,
		"x.Yml":           scanSecret,
		"y.YAML.redacted": scanSecret,
	})
	stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
	wantExit1(t, "kinds", err)
	for _, want := range []string{"cm.YAML  ConfigMap shop/app", "cm.yaml.bak  line 5  read as text", "notes.txt  line 1  read as text", "env  line 1  read as text", "Snap.JSON  ConfigMap shop/s", "x.Yml  ConfigMap shop/app", "y.YAML.redacted  ConfigMap shop/app"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	// checking if each file it couldnt read is named, and the count says so
	for _, want := range []string{"4 paths skipped, not scanned", "README.md", "cm.yaml.gz", "cm.json.zst", "logo.png", "7 files scanned"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q: %q", want, stderr)
		}
	}
	noValue(t, "kinds", stdout, stderr)
}

// check that a scan that read no file is an error, an empty directory, one of only compressed files, and a compressed file named on its own
func TestSnapshotScanNothingScanned(t *testing.T) {
	empty := t.TempDir()
	gz := t.TempDir()
	writeFiles(t, gz, map[string]string{"cm.yaml.gz": gzipped(t, scanSecret)})
	for name, path := range map[string]string{"empty": empty, "only compressed": gz, "compressed named": filepath.Join(gz, "cm.yaml.gz")} {
		_, stderr, err := runCmd(t, "snapshot", "scan", path)
		wantExit1(t, name, err)
		if strings.Contains(stderr, "no value looks like a credential") {
			t.Errorf("%s: stderr = %q, said clean", name, stderr)
		}
	}
	// checking if a compressed file named on its own is an error that names it
	_, _, err := runCmd(t, "snapshot", "scan", filepath.Join(gz, "cm.yaml.gz"))
	if err == nil || !strings.Contains(err.Error(), "cm.yaml.gz") {
		t.Errorf("err = %v, want the file named", err)
	}
}

// check that a broken JSON file on one line, as a minifier writes it, is still read by its keys
func TestSnapshotScanMinifiedJSON(t *testing.T) {
	for name, body := range map[string]string{
		"key":      `{"kind":"ConfigMap","data":{"DB_PASSWORD":"Hunter2Hunter2"}`,
		"env var":  `{"env":[{"name":"PGPASSWORD","value":"Hunter2Hunter2"},{"name":"LOG","value":"info"}]`,
		"one key":  `"DB_PASSWORD":"Hunter2Hunter2",`,
		"no space": `"PGPASS":"Hunter2Hunter2",`,
	} {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{"min.json": body})
		stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
		wantExit1(t, name, err)
		if !strings.Contains(stdout, "min.json  line 1  read as text") {
			t.Errorf("%s: stdout = %q, stderr = %q", name, stdout, stderr)
		}
		// checking if a key with no space after its colon is read as the key, not only as text
		if name == "no space" && !strings.Contains(stdout, "secret-like key PGPASS") {
			t.Errorf("%s: stdout = %q, want the key's rule", name, stdout)
		}
		noValue(t, name, stdout, stderr, err.Error())
	}
}

// check that a checkout's .git directory is named as not scanned, never walked or skipped without saying so
func TestSnapshotScanGitDirectory(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"app.yaml": "a: b\n", ".git/config": "[core]\n"})
	_, stderr, err := runCmd(t, "snapshot", "scan", dir)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	for _, want := range []string{"1 path skipped, not scanned", filepath.Join(dir, ".git"), "1 file scanned, no value looks like a credential. 1 path skipped, not scanned, listed above"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q: %q", want, stderr)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

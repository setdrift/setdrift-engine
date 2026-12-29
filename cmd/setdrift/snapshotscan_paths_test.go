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

// check that an extension in upper case is read, a backup copy, Markdown and other text files are read as text, and the files it cant read are listed as not scanned by path and why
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
		"app.properties":  "password=Hunter2\xe9\n",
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
	// checking if each file it couldnt read is named with why, and the count says so
	for _, want := range []string{"4 paths skipped, not scanned", "cm.yaml.gz (compressed)", "cm.json.zst (compressed)", "logo.png (binary)", "app.properties (not UTF-8 text)", "8 files scanned"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q: %q", want, stderr)
		}
	}
	noValue(t, "kinds", stdout, stderr)
}

// check that only the README.md and RESTORE.md at an export's root are skipped, by name and as export writes them, and any other Markdown is read as text
func TestSnapshotScanMarkdown(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"export/.setdrift-export":   "cluster: prod\n",
		"export/README.md":          "DB_PASSWORD: Hunter2Hunter2\n",
		"export/RESTORE.md":         "DB_PASSWORD: Hunter2Hunter2\n",
		"export/notes.md":           "DB_PASSWORD: Hunter2Hunter2\n",
		"export/redacted/README.md": "DB_PASSWORD: Hunter2Hunter2\n",
		"other/README.md":           "DB_PASSWORD: Hunter2Hunter2\n",
		"other/RESTORE.markdown":    "DB_PASSWORD: Hunter2Hunter2\n",
	})
	stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
	wantExit1(t, "markdown", err)
	for _, want := range []string{"export/notes.md  line 1", "export/redacted/README.md  line 1", "other/README.md  line 1", "other/RESTORE.markdown  line 1"} {
		if !strings.Contains(stdout, filepath.FromSlash(want)) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	for _, want := range []string{"2 paths skipped, not scanned", filepath.Join("export", "README.md") + " (the README.md export writes", filepath.Join("export", "RESTORE.md") + " (the RESTORE.md export writes"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q: %q", want, stderr)
		}
	}
	if strings.Contains(stdout, filepath.Join("export", "README.md")+" ") {
		t.Errorf("stdout = %q, read the export's README.md", stdout)
	}
	noValue(t, "markdown", stdout, stderr)
}

// utf16 takes text and gives it back as UTF-16 with a byte order mark, little or big endian
func utf16Text(s string, little bool) string {
	b := []byte{0xfe, 0xff}
	if little {
		b = []byte{0xff, 0xfe}
	}
	for _, r := range s {
		if little {
			b = append(b, byte(r), byte(r>>8))
		} else {
			b = append(b, byte(r>>8), byte(r))
		}
	}
	return string(b)
}

// check that a UTF-16 file with a byte order mark is decoded and read, a manifest as a manifest and other text as text
func TestSnapshotScanUTF16(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"le.yaml": utf16Text(scanSecret, true), "be.txt": utf16Text("PGPASSWORD=Hunter2Hunter2\n", false)})
	stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
	wantExit1(t, "utf16", err)
	for _, want := range []string{"le.yaml  ConfigMap shop/app  data.DB_PASSWORD", "be.txt  line 1  read as text"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s\n%s", want, stdout, stderr)
		}
	}
	if !strings.Contains(stderr, "2 files scanned") {
		t.Errorf("stderr = %q", stderr)
	}
	noValue(t, "utf16", stdout, stderr)
}

// check that a link to a file is read by the file it links to, a link with no extension to a manifest is read as a manifest, and a .md link to an export's README.md is skipped as that README.md
func TestSnapshotScanLinkTarget(t *testing.T) {
	base := t.TempDir()
	writeFiles(t, base, map[string]string{"real/app.yaml": scanSecret, "export/.setdrift-export": "cluster: prod\n", "export/README.md": "DB_PASSWORD: Hunter2Hunter2\n", "tree/plain.yaml": "a: b\n"})
	for link, target := range map[string]string{"tree/linkfile": "../real/app.yaml", "tree/readme": "../export/README.md"} {
		if err := os.Symlink(target, filepath.Join(base, link)); err != nil {
			t.Fatal(err)
		}
	}
	stdout, stderr, err := runCmd(t, "snapshot", "scan", filepath.Join(base, "tree"))
	wantExit1(t, "link", err)
	if !strings.Contains(stdout, "linkfile  ConfigMap shop/app  data.DB_PASSWORD") {
		t.Errorf("stdout = %q, want the link read as a manifest", stdout)
	}
	if !strings.Contains(stderr, "readme (the README.md export writes") {
		t.Errorf("stderr = %q, want the link skipped as the README.md", stderr)
	}
	noValue(t, "link", stdout, stderr)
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
	for _, want := range []string{"1 path skipped, not scanned", filepath.Join(dir, ".git") + " (a Git directory", "1 file scanned, no value looks like a credential. 1 path skipped, not scanned, listed above"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q: %q", want, stderr)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

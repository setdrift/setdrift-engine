// tests snapshot scan, which lists values in files an export wrote that look like credentials, without printing them

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// check that an export this version wrote scans clean, the golden secrets case has a credential in a ConfigMap already replaced
func TestSnapshotScanCleanExport(t *testing.T) {
	_, stderr, err := runCmd(t, "snapshot", "scan", "../../testdata/corpus/secrets/expected")
	// checking if it found nothing and said so
	if err != nil {
		t.Fatalf("scan: %v, stderr %s", err, stderr)
	}
	if !strings.Contains(stderr, "no value looks like a credential") {
		t.Errorf("stderr = %q", stderr)
	}
}

// check that files an older version could have written are scanned, a manifest, a .redacted copy and a readable snapshot
// each hit is listed by rule with its file, object and path, the status is 1, and no value is printed
func TestSnapshotScanFindsOldValues(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"namespaces/shop/configmap/app.yaml":                    "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop}\ndata:\n  app.env: |\n    LOG_LEVEL=info\n    DB_PASS=Hunter2Hunter2\n",
		"redacted/namespaces/shop/deployment/api.yaml.redacted": "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: api, namespace: shop}\nspec:\n  template:\n    spec:\n      containers:\n      - name: api\n        image: acme/shop:1.0\n        env:\n        - {name: PGPASSWORD, value: Hunter2Hunter2}\n",
		"snapshots/old.json":                                    `{"id":"old","resources":[{"kind":"ConfigMap","manifest":{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"settings","namespace":"shop"},"data":{"settings.yaml":"database:\n  pass: Hunter2Hunter2\n"}}}]}`,
		"README.md":                                             "not scanned",
	}
	// writing each file
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
	var ee *exitError
	// checking if it ended with status 1
	if !errors.As(err, &ee) || ee.code != 1 {
		t.Fatalf("err = %v, want exit status 1", err)
	}
	// checking if each object and path is listed
	for _, want := range []string{"ConfigMap shop/app  data.app.env", "Deployment shop/api  spec.template.spec.containers[api].env[PGPASSWORD].value", "ConfigMap shop/settings  data.settings.yaml"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	// checking if the value appears anywhere
	if strings.Contains(stdout+stderr, "Hunter2") {
		t.Error("the output holds the value")
	}
	if !strings.Contains(stderr, "3 files scanned, 3 values look like credentials") {
		t.Errorf("stderr = %q", stderr)
	}
}

// check that one file and one value read in the singular, "1 file scanned", not "1 files scanned"
func TestSnapshotScanSingular(t *testing.T) {
	dir := t.TempDir()
	body := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop}\ndata:\n  app.env: |\n    DB_PASS=Hunter2Hunter2\n"
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, _ := runCmd(t, "snapshot", "scan", dir)
	if !strings.Contains(stderr, "1 file scanned, 1 value looks like a credential. It is in the files") {
		t.Errorf("stderr = %q", stderr)
	}
	// checking a clean file too
	clean := t.TempDir()
	if err := os.WriteFile(filepath.Join(clean, "app.yaml"), []byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, err := runCmd(t, "snapshot", "scan", clean)
	if err != nil || !strings.Contains(stderr, "1 file scanned, no value looks like a credential") {
		t.Errorf("err = %v, stderr = %q", err, stderr)
	}
}

// check that a file that doesnt parse, with a duplicate key or a tab in its indentation, is an error naming the file, never scanned and clean
// a valid YAML file that holds no object, like a list, is still read and clean
func TestSnapshotScanUnparseable(t *testing.T) {
	for name, body := range map[string]string{
		"duplicate key": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\ndata:\n  DB_PASSWORD: Hunter2Hunter2\n  DB_PASSWORD: x\n",
		"tab":           "apiVersion: v1\nkind: ConfigMap\nmetadata:\n\tname: app\n",
		"second doc":    "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: ok}\n---\nkind: [\n",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, stderr, err := runCmd(t, "snapshot", "scan", dir)
		// checking if its an error that names the file and says it wasnt scanned, and isnt called clean
		if err == nil || !strings.Contains(err.Error(), "app.yaml: can't be read as YAML or JSON, so it wasn't scanned") {
			t.Errorf("%s: err = %v, want the file named as unreadable", name, err)
		}
		if strings.Contains(stderr, "no value looks like a credential") {
			t.Errorf("%s: stderr = %q, said clean", name, stderr)
		}
		// checking if the error holds no value
		if err != nil && strings.Contains(err.Error(), "Hunter2Hunter2") {
			t.Errorf("%s: err = %v, printed the value", name, err)
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "list.yaml"), []byte("- a\n- b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := runCmd(t, "snapshot", "scan", dir); err != nil || !strings.Contains(stderr, "1 file scanned, no value looks like a credential") {
		t.Errorf("a list: err = %v, stderr = %q", err, stderr)
	}
}

// check that a document the parser quotes a value from is an error with the document and line only, never the value
// a null key, a list as a key and a value with the wrong tag each put the value in the parser's error
func TestSnapshotScanErrorLeavesValueOut(t *testing.T) {
	head := "apiVersion: v1\nkind: Secret\nmetadata: {name: db, namespace: shop}\n"
	for name, body := range map[string]string{
		"null key":   head + "stringData:\n  ~: hunter2-s3cr3t\n",
		"list key":   head + "stringData:\n  ? [hunter2-s3cr3t]\n  : x\n",
		"int tag":    head + "data:\n  p: !!int hunter2-s3cr3t\n",
		"float tag":  head + "data:\n  p: !!float hunter2-s3cr3t\n",
		"second doc": "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: ok}\n---\n" + head + "data:\n  p: !!int hunter2-s3cr3t\n",
		"separator":  "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: ok}\n--- hunter2-s3cr3t\n",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "db.yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
		// checking if its an error naming the file and its document
		if err == nil || !strings.Contains(err.Error(), "db.yaml: can't be read as YAML or JSON, so it wasn't scanned: document ") {
			t.Errorf("%s: err = %v, want the file and document named", name, err)
			continue
		}
		// checking if the value appears anywhere
		if strings.Contains(stdout+stderr+err.Error(), "hunter2") {
			t.Errorf("%s: err = %v, printed the value", name, err)
		}
	}
}

// check that valid YAML export reads is scanned, a document of only tabs and spaces, and a merge key a key of its own overrides
// a key given twice in one mapping is still an error, with its line
func TestSnapshotScanValidYAML(t *testing.T) {
	for name, body := range map[string]string{
		"blank doc": "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop}\n---\n\t\n  \n---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: b, namespace: shop}\n",
		"merge":     "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: api\n  namespace: shop\n  labels: &l {app: api, tier: web}\nspec:\n  selector:\n    matchLabels:\n      <<: *l\n      tier: api\n",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, stderr, err := runCmd(t, "snapshot", "scan", dir); err != nil || !strings.Contains(stderr, "1 file scanned, no value looks like a credential") {
			t.Errorf("%s: err = %v, stderr = %q", name, err, stderr)
		}
	}
	dir := t.TempDir()
	body := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app}\ndata:\n  <<: {a: b}\n  DB_PASSWORD: Hunter2Hunter2\n  DB_PASSWORD: x\n"
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := runCmd(t, "snapshot", "scan", dir)
	// checking if the duplicate is named by its line, not its key or value
	if err == nil || !strings.Contains(err.Error(), "document 1, line 7 has a key its mapping already has") || strings.Contains(err.Error(), "DB_PASSWORD") {
		t.Errorf("duplicate key: err = %v", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

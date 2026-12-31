// tests that snapshot scan flags a Secret whose values arent redacted, never shows the value, calls a redacted one clean, and that --strict fails a scan that skipped a file

package main

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// made-up values, put together so no scanner takes the source for a real one
var (
	secretPlain = "hunter2-" + "s3cr3t-" + "value"
	secretB64   = base64.StdEncoding.EncodeToString([]byte(secretPlain))
	redactedB64 = base64.StdEncoding.EncodeToString([]byte("SETDRIFT_" + "REDACTED"))
	dockerB64   = base64.StdEncoding.EncodeToString([]byte(`{"auths":{"SETDRIFT_REDACTED":{"auth":"U0VURFJJRlRfUkVEQUNURUQ="}}}`))
	secretHead  = "apiVersion: v1\nkind: Secret\nmetadata:\n  name: db\n  namespace: shop\n"
)

// check that a Secret holding a value that isnt the placeholder is a hit, by its path, and the value is never shown
func TestSnapshotScanSecretValues(t *testing.T) {
	for name, tc := range map[string]struct{ body, path string }{
		"data":           {secretHead + "data:\n  password: " + secretB64 + "\n", "data.password"},
		"stringData":     {secretHead + "stringData:\n  password: " + secretPlain + "\n", "stringData.password"},
		"plain in data":  {secretHead + "data:\n  password: " + secretPlain + "\n", "data.password"},
		"one of two":     {secretHead + "data:\n  user: " + redactedB64 + "\n  password: " + secretB64 + "\n", "data.password"},
		"number":         {secretHead + "stringData:\n  pin: 48213977\n", "stringData.pin"},
		"not a map":      {secretHead + "stringData: " + secretPlain + "\n", "stringData"},
		"in a List":      {"apiVersion: v1\nkind: List\nitems:\n- apiVersion: v1\n  kind: Secret\n  metadata: {name: db, namespace: shop}\n  data:\n    password: " + secretB64 + "\n", "data.password"},
		"json":           {`{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db","namespace":"shop"},"data":{"password":"` + secretB64 + `"}}`, "data.password"},
		"placeholder in": {secretHead + "stringData:\n  password: SETDRIFT_REDACTED" + secretPlain + "\n", "stringData.password"},
	} {
		ext := ".yaml"
		if name == "json" {
			ext = ".json"
		}
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{"db" + ext: tc.body})
		stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
		wantExit1(t, name, err)
		if !strings.Contains(stdout, "a Secret value that isn't redacted") || !strings.Contains(stdout, "Secret shop/db  "+tc.path+"\n") {
			t.Errorf("%s: stdout lacks the Secret's hit at %s:\n%s", name, tc.path, stdout)
		}
		noneOf(t, name, stdout+stderr, secretPlain, secretB64, "48213977")
	}
	// checking the same bytes on what the released v0.6.1 binary wrote, the export and snapshots of a kind cluster the planted values were applied to, not only shapes built here
	// v061Root and v061Kind are defined in oldfiles_test.go
	stdout, stderr, err := runCmd(t, "snapshot", "scan", filepath.Join(v061Root(t), "kind"))
	wantExit1(t, "v0.6.1 kind export", err)
	for _, v := range v061Kind {
		noneOf(t, "v0.6.1 kind export", stdout+stderr, v.shown...)
	}
}

// check that a Secret key that holds a credential isnt shown in the hit's path
func TestSnapshotScanSecretKeyHidden(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"db.yaml": secretHead + "stringData:\n  \"" + scanGitHub + "\": " + secretPlain + "\n"})
	stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
	wantExit1(t, "key", err)
	noneOf(t, "key", stdout+stderr, scanGitHub, secretPlain)
}

// check that a Secret's last-applied annotation is a hit, when its data is redacted, as the redactor always removes it, and the value is never shown
func TestSnapshotScanSecretLastApplied(t *testing.T) {
	last := `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db","namespace":"shop"},"stringData":{"password":"` + secretPlain + `"}}`
	lastData := `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db","namespace":"shop"},"data":{"password":"` + secretB64 + `"}}`
	dup := `{"kind":"Secret","stringData":{"password":"` + secretPlain + `"},"stringData":{"password":"SETDRIFT_REDACTED"}}`
	placeholder := `{"kind":"Secret","stringData":{"password":"SETDRIFT_REDACTED"}}`
	for name, l := range map[string]string{"stringData": last, "data": lastData, "not JSON": "password=" + secretPlain, "key twice": dup, "placeholder only": placeholder} {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{"db.yaml": "apiVersion: v1\nkind: Secret\nmetadata:\n  name: db\n  namespace: shop\n  annotations:\n    kubectl.kubernetes.io/last-applied-configuration: '" + l + "'\ndata:\n  password: " + redactedB64 + "\n"})
		stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
		wantExit1(t, name, err)
		if !strings.Contains(stdout, "Secret shop/db  metadata.annotations.kubectl.kubernetes.io/last-applied-configuration") {
			t.Errorf("%s: stdout lacks the annotation's hit:\n%s", name, stdout)
		}
		noneOf(t, name, stdout+stderr, secretPlain, secretB64)
	}
}

// check that a Secret whose values are all the placeholder scans clean, in YAML and in a snapshot, and so does one with no values
func TestSnapshotScanSecretRedactedClean(t *testing.T) {
	manifest := `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db","namespace":"shop"},"data":{"password":"` + redactedB64 + `"}}`
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"db.yaml":   secretHead + "data:\n  password: " + redactedB64 + "\n  .dockerconfigjson: " + dockerB64 + "\nstringData:\n  token: SETDRIFT_REDACTED\n",
		"sa.yaml":   secretHead + "type: kubernetes.io/service-account-token\n",
		"null.yaml": secretHead + "data:\n  empty: \"\"\n  none: null\n",
		"last.yaml": "apiVersion: v1\nkind: Secret\nmetadata:\n  name: db\n  namespace: shop\n  annotations:\n    kubectl.kubernetes.io/last-applied-configuration: \"\"\n",
		"s.pb":      pbFile(t, &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{{Kind: "Secret", ManifestJson: manifest}}}, false),
	})
	stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
	if err != nil || !strings.Contains(stderr, "5 files scanned, no value looks like a credential") {
		t.Errorf("err = %v, stdout = %q, stderr = %q", err, stdout, stderr)
	}
}

// check that a snapshot's Secret holding a value is a hit
func TestSnapshotScanSecretInSnapshot(t *testing.T) {
	manifest := `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db","namespace":"shop"},"data":{"password":"` + secretB64 + `"}}`
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"s.pb": pbFile(t, &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{{Kind: "Secret", ManifestJson: manifest}}}, false)})
	stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
	wantExit1(t, "snapshot", err)
	if !strings.Contains(stdout, "Secret shop/db  data.password") {
		t.Errorf("stdout lacks the hit:\n%s", stdout)
	}
	noneOf(t, "snapshot", stdout+stderr, secretPlain, secretB64)
}

// check that --strict ends with exit status 1 when a file under a directory was skipped, and without it the scan is clean
func TestSnapshotScanStrict(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"app.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop}\n"})
	if err := os.WriteFile(filepath.Join(dir, "blob.bin"), []byte{0x00, 0x01, 0x02}, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := runCmd(t, "snapshot", "scan", dir); err != nil {
		t.Errorf("without --strict: err = %v, stderr = %q", err, stderr)
	}
	_, stderr, err := runCmd(t, "snapshot", "scan", "--strict", dir)
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 1 {
		t.Errorf("with --strict: err = %v, want exit status 1, stderr = %q", err, stderr)
	}
	if !strings.Contains(stderr, "blob.bin") {
		t.Errorf("with --strict: stderr doesn't name the skipped file: %q", stderr)
	}
	// checking a .git directory is a skip too
	clean := t.TempDir()
	writeFiles(t, clean, map[string]string{"app.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app}\n", ".git/HEAD": "ref: refs/heads/main\n"})
	if _, _, err := runCmd(t, "snapshot", "scan", "--strict", clean); !errors.As(err, &ee) || ee.code != 1 {
		t.Errorf("with --strict and a .git directory: err = %v, want exit status 1", err)
	}
	// checking nothing skipped is clean with --strict
	only := t.TempDir()
	writeFiles(t, only, map[string]string{"app.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app}\n"})
	if _, stderr, err := runCmd(t, "snapshot", "scan", "--strict", only); err != nil {
		t.Errorf("with --strict and nothing skipped: err = %v, stderr = %q", err, stderr)
	}
}

// check that a Secret is a hit wherever it is in a file, inside a List in a List, in another object, in a top-level array, or with an items list of its own, from the #476 review
func TestSnapshotScanSecretNested(t *testing.T) {
	sec := `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db","namespace":"shop"},"data":{"password":"` + secretB64 + `"}}`
	for name, body := range map[string]string{
		"nested.yaml":   "apiVersion: v1\nkind: List\nitems:\n- apiVersion: v1\n  kind: List\n  items:\n  - " + sec + "\n",
		"template.yaml": "apiVersion: template.openshift.io/v1\nkind: Template\nmetadata: {name: shop}\nobjects:\n- " + sec + "\n",
		"array.json":    "[" + sec + "]",
		"items.yaml":    secretHead + "data:\n  password: " + secretB64 + "\nitems: []\n",
		"s.pb":          pbFile(t, &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{{Kind: "List", ManifestJson: `{"apiVersion":"v1","kind":"List","items":[` + sec + `]}`}}}, false),
	} {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{name: body})
		stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
		wantExit1(t, name, err)
		if !strings.Contains(stdout, "a Secret value that isn't redacted") {
			t.Errorf("%s: stdout lacks the Secret's hit:\n%s", name, stdout)
		}
		noneOf(t, name, stdout+stderr, secretPlain, secretB64)
	}
}

// check that a Secret's other annotations are judged as any object's are, a credential in one is a hit, from the #476 review
func TestSnapshotScanSecretAnnotations(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"db.yaml": "apiVersion: v1\nkind: Secret\nmetadata:\n  name: db\n  namespace: shop\n  annotations:\n    acme.com/note: " + scanAWS + "\ndata:\n  password: " + redactedB64 + "\n"})
	stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
	wantExit1(t, "annotation", err)
	if !strings.Contains(stdout, "Secret shop/db  metadata.annotations.acme.com/note") {
		t.Errorf("stdout lacks the annotation's hit:\n%s", stdout)
	}
	noneOf(t, "annotation", stdout+stderr, scanAWS)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests that snapshot scan never shows a credential joined to other text in a name, key or rule heading, finds one in every kind of comment, and never calls a UTF-7 file clean

package main

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// made-up values, put together so no scanner takes the source for a real one
var (
	scanRandom = "q7Xk2" + "LmP9vR4" + "tZ8wN3" + "bH6jC1yF5s"
	scanGitHub = "ghp_" + "aB3dE5gH7jK9mN1pQ3sT5vW7yZ9bC1dF3hJ5"
	scanAWS    = "AKIA" + "IOSFODNN7EXAMPLE"
)

// noneOf fails the test when the output holds any of the values
func noneOf(t *testing.T, label, out string, values ...string) {
	t.Helper()
	for _, v := range values {
		if strings.Contains(out, v) {
			t.Errorf("%s: the output holds %q:\n%s", label, v, out)
		}
	}
}

// check that a rule heading never shows a secret-like name or key that holds a credential in a part, for an env var and a binaryData key, and a flag never shows
func TestSnapshotScanHeadingParts(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"env.yaml": "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: api, namespace: shop}\nspec:\n  template:\n    spec:\n      containers:\n      - name: api\n        image: acme/shop:1.0\n" +
			"        args: [\"--db-password.old one." + scanRandom + "\", \"Hunter2Hunter2\"]\n" +
			"        env:\n        - {name: \"DB_PASSWORD.old one." + scanRandom + "\", value: Hunter2Hunter2}\n",
		"bin.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop}\nbinaryData:\n  \"db_password.old one." + scanRandom + "\": " + base64.StdEncoding.EncodeToString([]byte("Hunter2Hunter2")) + "\n",
	})
	stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
	wantExit1(t, "headings", err)
	for _, want := range []string{"secret-like name redacted-key", "secret-like key redacted-key"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	noneOf(t, "headings", stdout+stderr, scanRandom)
}

// check that a credential joined to other text by a space, comma, colon, @, tab or | in a kind, namespace, name, key or list item name is never shown
func TestSnapshotScanJoinedNames(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{}
	for i, sep := range []string{" ", ",", ":", "@", "\t", "|", "_"} {
		files[filepath.Join("j", string(rune('a'+i))+".yaml")] = "apiVersion: v1\nkind: \"Config" + sep + scanRandom + "\"\nmetadata: {name: \"shop" + sep + scanRandom + "\", namespace: \"ns" + sep + scanAWS + "\"}\ndata:\n" +
			"  \"db_password" + sep + scanRandom + "\": Hunter2Hunter2\n  \"x" + sep + scanAWS + "\": Hunter2Hunter2\n" +
			"list:\n- {name: \"web" + sep + scanRandom + "\", password: Hunter2Hunter2}\n"
	}
	writeFiles(t, dir, files)
	stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
	wantExit1(t, "joined", err)
	if !strings.Contains(stdout, "redacted-key") {
		t.Errorf("stdout has no stand-in:\n%s", stdout)
	}
	noneOf(t, "joined", stdout+stderr, scanRandom, scanAWS)
}

// check that a credential in a comment is found wherever the comment is, on a later --- line, after a ... and inside an empty or just-opened flow collection
func TestSnapshotScanCommentPlaces(t *testing.T) {
	cm := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop}\n"
	for name, body := range map[string]string{
		"separator.yaml": cm + "data: {a: b}\n--- # " + scanGitHub + "\n" + cm + "data: {c: d}\n",
		"end.yaml":       cm + "data: {a: b}\n... # " + scanGitHub + "\n",
		"empty.yaml":     cm + "data: { # " + scanGitHub + "\n}\n",
		"opened.yaml":    cm + "data: [ # " + scanGitHub + "\n  a ]\n",
		"tight.yaml":     cm + "data: {a: b}\n---#" + scanGitHub + "\n" + cm,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{name: body})
			stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
			// checking if it was called clean
			if strings.Contains(stderr, "no value looks like a credential") {
				t.Fatalf("called clean, stdout %s stderr %s", stdout, stderr)
			}
			wantExit1(t, name, err)
			if !strings.Contains(stdout, "a GitHub token") {
				t.Errorf("stdout lacks the token's rule:\n%s\nstderr %s", stdout, stderr)
			}
			noneOf(t, name, stdout+stderr, scanGitHub)
		})
	}
}

// check that a UTF-7 file, marked by its byte order mark, is never read as ASCII and called clean, its listed as not scanned, or an error for a manifest
func TestSnapshotScanUTF7(t *testing.T) {
	dir := t.TempDir()
	// "password: " then the value, its letters encoded in UTF-7 so no line reads as a credential
	body := "+/v8-password: +AEgAdQBuAHQAZQByADIASAB1AG4AdABlAHIAMg-\n"
	writeFiles(t, dir, map[string]string{"notes.txt": body})
	_, stderr, err := runCmd(t, "snapshot", "scan", dir)
	if strings.Contains(stderr, "no value looks like a credential") || !strings.Contains(stderr, "notes.txt (UTF-7") {
		t.Errorf("err %v, stderr = %q, want notes.txt listed as not scanned", err, stderr)
	}
	p := filepath.Join(dir, "cm.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCmd(t, "snapshot", "scan", p); err == nil || !strings.Contains(err.Error(), "UTF-7") {
		t.Errorf("err = %v, want a UTF-7 error", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

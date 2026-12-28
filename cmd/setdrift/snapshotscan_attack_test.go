// tests the ways an adversarial review got snapshot scan to miss a credential or show part of one, each must be found and never shown

package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// made-up values, put together so no scanner takes the source for a real one
var (
	attackHex  = "9f86d081884c7d65" + "9a2feaa0c55ad015"
	attackUUID = "3f2c9a1e-" + "7b4d-4e8a-9c61-" + "2d5f8e7a1b30"
	attackMix  = "zz63FfkC" + "zJr4i0B3"
)

// scanOne writes files to a new directory, scans it, and gives back stdout and stderr, failing the test when its called clean
func scanOne(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	writeFiles(t, dir, files)
	stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
	// checking if it was called clean
	if strings.Contains(stderr, "no value looks like a credential") {
		t.Fatalf("called clean, stdout %s stderr %s", stdout, stderr)
	}
	wantExit1(t, "scan", err)
	return stdout, stderr
}

// check that an env var commented out as a whole, its name and value on two comment lines, is found, in a manifest and a text file
func TestSnapshotScanCommentedEnv(t *testing.T) {
	env := "        # - name: DB_PASSWORD\n        #   value: Summer2024!shop\n"
	for name, body := range map[string]string{
		"e1.yaml": "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web}\nspec:\n  template:\n    spec:\n      containers:\n      - name: web\n        env:\n        - name: LOG_LEVEL\n          value: info\n" + env,
		"e2.txt":  env,
	} {
		t.Run(name, func(t *testing.T) {
			stdout, _ := scanOne(t, map[string]string{name: body})
			if !strings.Contains(stdout, "DB_PASSWORD") {
				t.Errorf("stdout = %s", stdout)
			}
		})
	}
}

// check that a text file with carriage return line endings keeps an env var's name with its value
func TestSnapshotScanCarriageReturns(t *testing.T) {
	scanOne(t, map[string]string{"c2.txt": "env:\r- name: DB_PASSWORD\r  value: " + scanRandom + "\r"})
}

// check that an annotation is read when another annotation isnt a string, and the rest of metadata is read too
func TestSnapshotScanMetadata(t *testing.T) {
	for name, body := range map[string]string{
		"a1.yaml": "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n  annotations:\n    prometheus.io/scrape: true\n    ci.example.com/token: " + scanGitHub + "\n",
		"a2.yaml": "kind: Component\nmetadata: {name: shop, password: " + scanRandom + "}\n",
		"a3.yaml": "kind: Component\nmetadata: {name: shop, labels: {k: " + scanGitHub + "}}\n",
		"a4.yaml": "kind: pipeline\nmetadata: " + scanGitHub + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			stdout, stderr := scanOne(t, map[string]string{name: body})
			noneOf(t, name, stdout+stderr, scanGitHub, scanRandom)
		})
	}
}

// check that a credential used as a key, a YAML tag or an anchor name is found, and not shown
func TestSnapshotScanKeysTagsAnchors(t *testing.T) {
	cm := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n"
	for name, body := range map[string]string{
		"key.yaml":    cm + "data: {" + scanGitHub + ": x}\n",
		"tag.yaml":    cm + "data: {x: !" + scanGitHub + " hello}\n",
		"anchor.yaml": cm + "data: {x: &" + scanGitHub + " hello}\n",
		"rest.yaml":   "settings: {" + scanGitHub + ": x}\n",
	} {
		t.Run(name, func(t *testing.T) {
			stdout, stderr := scanOne(t, map[string]string{name: body})
			noneOf(t, name, stdout+stderr, scanGitHub)
		})
	}
}

// check that a hex, UUID or short mixed credential joined to a secret-like word in a key or flag is never shown
func TestSnapshotScanIDShapedParts(t *testing.T) {
	for _, id := range []string{attackHex, attackUUID, attackMix} {
		inner, _ := json.Marshal(map[string]string{"token_" + id: "Summer2024!shop"})
		stdout, stderr := scanOne(t, map[string]string{
			"k.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\ndata:\n  \"password." + id + "\": \"Summer2024!shop\"\n  j.json: '" + string(inner) + "'\n",
			"f.yaml": "apiVersion: v1\nkind: Pod\nmetadata: {name: a}\nspec:\n  containers:\n  - name: a\n    image: acme/shop:1.0\n    args: [\"--token-" + id + "\", \"Summer2024!shop\"]\n",
		})
		noneOf(t, id, stdout+stderr, id, id[:8], id[len(id)-8:])
	}
}

// check that a readable snapshot whose resources hold manifestJson strings has each manifest scanned as an object
func TestSnapshotScanManifestJSON(t *testing.T) {
	m, _ := json.Marshal(`{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "a"}, "data": {"x": "` + scanRandom + `"}}`)
	stdout, _ := scanOne(t, map[string]string{"h1.json": `{"schemaVersion": "setdrift.snapshot.v1alpha1", "resources": [{"manifestJson": ` + string(m) + `}]}`})
	if !strings.Contains(stdout, "ConfigMap a  data.x") {
		t.Errorf("stdout = %s", stdout)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests that the secret #563's fake.sh plants, under secret-like and neutral keys, in a Secret, a ConfigMap's settings.ini, a PEM, a Pod's env and in base64, is in no file export writes, the snapshot's .json and .pb included

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// plantedObjects gives back the objects fake.sh plants, as JSON, the secret under secret-like and neutral keys, in base64, in a PEM, in a settings.ini and in a Pod's env
// theyre made when the test runs, so secret scanners dont flag the file
func plantedObjects(t *testing.T, secret string) []byte {
	t.Helper()
	b64 := base64.StdEncoding.EncodeToString([]byte(secret))
	pem := "-----BEGIN " + "PRIVATE KEY-----\nMIIEv" + b64 + "\nQ" + secret + "\n-----END " + "PRIVATE KEY-----\n"
	meta := map[string]any{"name": "sd-fake-planted", "namespace": "shop"}
	list := map[string]any{"apiVersion": "v1", "kind": "List", "items": []any{
		map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "shop"}},
		map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": meta, "stringData": map[string]any{
			"password": secret, "greeting": secret, "key.pem": pem,
			"config.json": "{\n  \"auths\": {\n    \"registry.shop.invalid\": {\"auth\": \"" + secret + "\"}\n  }\n}\n"}},
		map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "sd-fake-planted-tls", "namespace": "shop"}, "type": "Opaque", "data": map[string]any{"tls.key": b64}},
		map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta, "data": map[string]any{
			"app.conf": "password=" + secret, "notes": secret, "key.pem": pem,
			"settings.ini": "[shop]\ncolor = blue\ngreeting = " + secret + "\nport = 8080\n"}},
		map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": meta, "spec": map[string]any{"containers": []any{map[string]any{
			"name": "shop", "image": "alpine:3.22",
			"env":     []any{map[string]any{"name": "GREETING", "value": secret}, map[string]any{"name": "KEY", "value": pem}},
			"command": []any{"sh", "-c", `echo "starting with greeting $GREETING"; exec sleep 86400`}}}}},
	}}
	b, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// check that export writes the planted secret, as it is or in base64, in no file
func TestPlantedSecretHidden(t *testing.T) {
	setClock(t, time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC))
	const planted = "sd-fake-s3cr3t-" + "Zq7Lm2Px9Wv4"
	in, out := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(in, "all.json"), plantedObjects(t, planted), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := runCmd(t, "export", "--from-dir", in, "--cluster-name", "prod", "-o", out); err != nil {
		t.Fatalf("export: %v\n%s", err, stderr)
	}
	files := 0
	err := filepath.WalkDir(out, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		b, err := os.ReadFile(p) // #nosec G304 -- a file the test's own export wrote
		if err != nil {
			return err
		}
		for _, form := range []string{planted, base64.StdEncoding.EncodeToString([]byte(planted))} {
			if bytes.Contains(b, []byte(form)) {
				rel, _ := filepath.Rel(out, p)
				t.Errorf("%s holds the planted secret", rel)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 5 {
		t.Fatalf("only %d files written, the test shows little", files)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

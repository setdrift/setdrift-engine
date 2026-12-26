// tests that a workload whose redacted values move into a Secret never carries the value anywhere the export writes

package pipeline_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// check that the secrets case, whose api Deployment and documentdb StatefulSet read their passwords from new Secrets, writes the password in no file
// the Deployment and StatefulSet are applied, their Secrets are in redacted/, and the probe's Cookie header stays as it was
func TestMovedSecretsNeverWriteValue(t *testing.T) {
	out := t.TempDir()
	// invoking run to capture and emit the secrets case, its defined in golden_test.go
	run(t, filepath.Join(corpusDir, "secrets", "input"), out)
	// the password the input holds in plain text, in an env var, a flag and a ConfigMap
	const value = "hunter2hunter2"
	files := map[string]string{}
	// reading every file the export and the snapshot wrote
	err := filepath.WalkDir(out, func(path string, d fs.DirEntry, err error) error {
		// checking if the walk failed or its a directory
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		rel, _ := filepath.Rel(out, path)
		files[filepath.ToSlash(rel)] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	// checking that no file holds the value, the name of a file that does is enough to report
	for name, b := range files {
		if strings.Contains(b, value) {
			t.Errorf("%s holds the secret value", name)
		}
	}
	root := "repo/clusters/golden/"
	// checking the workloads are applied, reading their values from the new Secrets, and the Secrets are reference-only
	for _, want := range []struct{ file, has string }{
		{"namespaces/shop/deployment.apps/api.yaml", "name: api-deployment-secrets"},
		{"namespaces/shop/statefulset.apps/documentdb.yaml", "$(SETDRIFT_ARGS_3)"},
		{"namespaces/shop/deployment.apps/frontend.yaml", "shop_session-id=x-readiness-probe"},
		{"namespaces/shop/kustomization.yaml", "deployment.apps/api.yaml"},
		{"redacted/namespaces/shop/secret/api-deployment-secrets.yaml.redacted", "DB_PASSWORD:"},
		{"redacted/namespaces/shop/secret/documentdb-statefulset-secrets.yaml.redacted", "documentdb.args.3:"},
	} {
		// checking if the file was written with what it should hold
		if !strings.Contains(files[root+want.file], want.has) {
			t.Errorf("%s doesn't hold %q", want.file, want.has)
		}
	}
	// checking the moved Secrets aren't applied
	if strings.Contains(files[root+"namespaces/shop/kustomization.yaml"], "deployment-secrets") {
		t.Error("a moved Secret is in the applied kustomization")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

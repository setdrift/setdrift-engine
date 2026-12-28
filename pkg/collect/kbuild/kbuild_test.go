// tests kbuild's build errors, which never carry kustomize's own text
package kbuild

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// check that a Kustomization kustomize panics on is refused with a fixed reason, not a crash or the panic's text, which can quote a value
func TestBuildPanicHidesValues(t *testing.T) {
	// split so the scanners dont read it as a real token
	v := "ghp_" + "Zx9Qk2Lm" + "Wv7Rt4Np" + "Ys3Hd8Fb" + "Jc6Ue1Ga"
	dir := t.TempDir()
	files := map[string]string{
		"kustomization.yaml": "resources: [c.yaml]\n",
		"c.yaml":             "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: c\n  annotations:\n  - " + v + "\n",
	}
	// writing each file of the directory
	for f, body := range files {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// invoking Build, its defined in kbuild.go
	_, err := Build(dir, []string{filepath.Join(dir, "kustomization.yaml")})
	if err == nil || strings.Contains(err.Error(), v[4:12]) || !strings.Contains(err.Error(), "crashed") {
		t.Errorf("got %v, want a fixed reason without the content", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

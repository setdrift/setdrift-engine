// tests kbuild's build errors, which never carry kustomize's own text
package kbuild

import (
	"bytes"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

// check that kustomize's own log lines, which quote a Secret's values or a label's, never reach stderr, even when the build succeeds
// the standard logger is pointed at a buffer for the test, as Build sends it nowhere and gives back what it had
func TestBuildLogHidesValues(t *testing.T) {
	// split so the scanners dont read it as a real token
	v := "ghp_" + "Zx9Qk2Lm" + "Wv7Rt4Np" + "Ys3Hd8Fb" + "Jc6Ue1Ga"
	cases := map[string]map[string]string{
		"vars": {
			"kustomization.yaml": "resources: [s.yaml, p.yaml]\nvars:\n- name: V\n  objref: {kind: Secret, name: db, apiVersion: v1}\n  fieldref: {fieldpath: stringData}\n",
			"s.yaml":             "apiVersion: v1\nkind: Secret\nmetadata: {name: db, namespace: default}\nstringData:\n  password: " + v + "\n",
			"p.yaml":             "apiVersion: v1\nkind: Pod\nmetadata: {name: p, namespace: default}\nspec:\n  containers:\n  - name: c\n    image: x\n    args: [\"$(V)\"]\n",
		},
		"label selector": {
			"kustomization.yaml": "resources: [c.yaml]\npatches:\n- target: {labelSelector: \"tier>5\"}\n  patch: |\n    - op: add\n      path: /data\n      value: {}\n",
			"c.yaml":             "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: c, namespace: default, labels: {tier: " + v + "}}\n",
		},
	}
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			buf.Reset()
			dir := t.TempDir()
			// writing each file of the directory
			for f, body := range files {
				if err := os.WriteFile(filepath.Join(dir, f), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// building it a few times at once, as the read does, so the logger is sent nowhere and given back safely
			var wg sync.WaitGroup
			for range 4 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					// invoking Build, its defined in kbuild.go
					_, _ = Build(dir, []string{filepath.Join(dir, "kustomization.yaml")})
				}()
			}
			wg.Wait()
			if strings.Contains(buf.String(), v[4:12]) {
				t.Errorf("kustomize logged the value: %q", buf.String())
			}
		})
	}
	// checking that the logger is given back once the builds are done
	if log.Writer() != io.Writer(&buf) {
		t.Errorf("the standard logger wasn't given back")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

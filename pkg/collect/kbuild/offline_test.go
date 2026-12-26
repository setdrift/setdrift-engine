// tests the network backstop from the inside, building trees the checks before a build would refuse, so only offline stands between kustomize and the network
package kbuild

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"sigs.k8s.io/kustomize/kyaml/filesys"

	"setdrift.io/setdrift-engine/pkg/collect"
)

// check that a build whose Kustomization or plugin config names a url, built without copyTree's checks, is refused with zero requests reaching the server, git included, and http.DefaultTransport is put back
func TestOfflineBackstop(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: fetched, namespace: shop}\n"))
	}))
	defer srv.Close()
	u := srv.URL
	configMap := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: settings, namespace: shop}\n"
	// each tree, its files by their path under the Kustomization's directory, none of them checked before the build
	for name, files := range map[string]map[string]string{
		"generator files key=url": {"kustomization.yaml": "resources: [settings.yaml]\nconfigMapGenerator:\n- name: db\n  files: [k=" + u + "/acme/a.env]\n"},
		"plugin config file": {"kustomization.yaml": "resources: [settings.yaml]\ngenerators: [gen.yaml]\n",
			"gen.yaml": "apiVersion: builtin\nkind: ConfigMapGenerator\nmetadata: {name: db}\nfiles: [k=" + u + "/acme/b.env]\n"},
		"patch transformer path": {"kustomization.yaml": "resources: [settings.yaml]\ntransformers: [t.yaml]\n",
			"t.yaml": "apiVersion: builtin\nkind: PatchTransformer\nmetadata: {name: p}\npath: " + u + "/acme/patch.yaml\ntarget: {kind: ConfigMap}\n"},
		"resource url, which kustomize would try as a git repository next": {"kustomization.yaml": "resources: [settings.yaml, " + u + "/acme/shop]\n"},
		"openapi path": {"kustomization.yaml": "resources: [settings.yaml]\nopenapi:\n  path: " + u + "/acme/schema.json\n"},
	} {
		t.Run(name, func(t *testing.T) {
			before := hits.Load()
			orig := http.DefaultTransport
			fSys := filesys.MakeFsInMemory()
			files["settings.yaml"] = configMap
			for p, body := range files {
				if err := fSys.WriteFile(filepath.Join(copyRoot, "app", p), []byte(body)); err != nil {
					t.Fatal(err)
				}
			}
			dir := t.TempDir()
			// invoking buildOne straight, so copyTree's checks never run, its defined in kbuild.go
			_, err := buildOne(fSys, dir, filepath.Join(dir, "app", "kustomization.yaml"))
			if n := hits.Load() - before; n != 0 {
				t.Fatalf("the server got %d requests, want none", n)
			}
			var kerr *collect.KustomizeError
			if !errors.As(err, &kerr) || !strings.Contains(kerr.Reason, "tried to download") {
				t.Fatalf("buildOne error = %v, want the backstop's refusal", err)
			}
			// checking the message never shows the url, the backstop names none
			if strings.Contains(err.Error(), u) {
				t.Errorf("the refusal shows the url: %v", err)
			}
			if http.DefaultTransport != orig {
				t.Error("http.DefaultTransport wasnt put back after the build")
			}
		})
	}
}

// check that the refusal matches kustomize's ErrHTTP by its text, which is what stops kustomize trying a refused url as a git repository
func TestOfflineErrorIsHTTP(t *testing.T) {
	if !errors.Is(errOffline, errors.New("HTTP Error")) {
		t.Error("errOffline doesnt match an HTTP Error")
	}
	if errors.Is(errOffline, errors.New("something else")) {
		t.Error("errOffline matches any error")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

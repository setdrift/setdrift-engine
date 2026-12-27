// tests the network backstop from the inside, building trees the checks before a build would refuse, so only offline stands between kustomize and the network
package kbuild

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"sigs.k8s.io/kustomize/kyaml/filesys"

	"setdrift.io/setdrift-engine/pkg/collect"
)

// check that a build whose Kustomization or plugin config names a url, built without copyTree's checks, is refused with zero requests reaching the server, and http.DefaultTransport is put back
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
			_, err := buildOne(fSys, &aliasCount{}, dir, filepath.Join(dir, "app", "kustomization.yaml"))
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

// check that a build naming a git repository, built without copyTree's checks, is refused without git running, with a fake git first on PATH that leaves a marker file when run, and PATH is put back
func TestOfflineNoGit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake git is a shell script")
	}
	bin := t.TempDir()
	marker := filepath.Join(bin, "ran")
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\ntouch "+marker+"\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	path := os.Getenv("PATH")
	configMap := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: settings, namespace: shop}\n"
	// each Kustomization, none of them checked before the build
	for name, k := range map[string]string{
		"github.com resource": "resources: [settings.yaml, github.com/acme/shop]\n",
		"ssh resource":        "resources: [settings.yaml, ssh://git@example.com/acme/shop]\n",
		"http component":      "resources: [settings.yaml]\ncomponents: [http://example.com/acme/shop//c]\n",
	} {
		t.Run(name, func(t *testing.T) {
			fSys := filesys.MakeFsInMemory()
			for p, body := range map[string]string{"kustomization.yaml": k, "settings.yaml": configMap} {
				if err := fSys.WriteFile(filepath.Join(copyRoot, "app", p), []byte(body)); err != nil {
					t.Fatal(err)
				}
			}
			dir := t.TempDir()
			// invoking buildOne straight, so copyTree's checks never run, its defined in kbuild.go
			_, err := buildOne(fSys, &aliasCount{}, dir, filepath.Join(dir, "app", "kustomization.yaml"))
			if _, statErr := os.Stat(marker); statErr == nil {
				t.Fatal("git ran during the build")
			}
			var kerr *collect.KustomizeError
			if !errors.As(err, &kerr) || !strings.Contains(kerr.Reason, "never runs git") {
				t.Fatalf("buildOne error = %v, want the backstop's refusal", err)
			}
			// checking the message never shows the repository
			if strings.Contains(err.Error(), "acme/shop") {
				t.Errorf("the refusal shows the repository: %v", err)
			}
			if os.Getenv("PATH") != path {
				t.Error("PATH wasnt put back after the build")
			}
		})
	}
}

// check that PATH and http.DefaultTransport are put back and the lock let go when a build panics
func TestOfflinePanicRestores(t *testing.T) {
	path := os.Getenv("PATH")
	orig := http.DefaultTransport
	func() {
		defer func() { _ = recover() }()
		_, _ = offline(func() error { panic("boom") })
	}()
	if os.Getenv("PATH") != path || http.DefaultTransport != orig {
		t.Fatal("PATH or http.DefaultTransport wasnt put back after a panic")
	}
	// checking the lock was let go, a second build runs
	if _, err := offline(func() error { return nil }); err != nil {
		t.Fatal(err)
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

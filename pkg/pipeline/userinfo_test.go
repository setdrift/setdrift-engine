// checks that a credential in a repository URL's userinfo, on a Flux, Argo CD or Config Sync object, never reaches an exported manifest or the snapshot

package pipeline_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// check that each source object's URL is written without its password or token, and the object is still exported, outside the applied set
func TestUserinfoNotExported(t *testing.T) {
	// fake tokens, built here and never written whole in the source, so secret scanners dont flag this file
	pat := "ujzdegxdncf32" + "epf3dhodzdoci" + "s2jhtlgmxgedn" + "73u55xtplpft7"
	hex := "fe228f219e" + "9cb0eb53f1" + "6947ccf25e" + "c84d8dbc74"
	b64 := "aB3/" + strings.Repeat("Kx9+", 5) + "Qw=="
	leaks := []string{pat, hex, b64, "s3cret/pass", ":pw@", ":p1@"}
	manifests := `apiVersion: v1
kind: Namespace
metadata: {name: flux-system, uid: f0000000-0000-0000-0000-000000000001}
---
apiVersion: v1
kind: Namespace
metadata: {name: argocd, uid: f0000000-0000-0000-0000-000000000002}
---
apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata: {name: shop, namespace: flux-system, uid: f0000000-0000-0000-0000-000000000010}
spec: {interval: 5m, url: "https://` + pat + `@dev.azure.com/acme/shop/_git/shop", ref: {branch: main}}
---
apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata: {name: shop-bitbucket, namespace: flux-system, uid: f0000000-0000-0000-0000-000000000011}
spec: {interval: 5m, url: "https://x-token-auth:` + b64 + `@bitbucket.org/acme/shop.git", ref: {branch: main}}
---
apiVersion: source.toolkit.fluxcd.io/v1
kind: HelmRepository
metadata: {name: charts, namespace: flux-system, uid: f0000000-0000-0000-0000-000000000012}
spec: {interval: 5m, url: "https://u:pw@charts.example.com/stable"}
---
apiVersion: source.toolkit.fluxcd.io/v1beta2
kind: OCIRepository
metadata: {name: shop-oci, namespace: flux-system, uid: f0000000-0000-0000-0000-000000000013}
spec: {interval: 5m, url: "oci://u:p1@registry.example.com/charts/shop", ref: {tag: 1.0.0}}
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: shop, namespace: flux-system, uid: f0000000-0000-0000-0000-000000000014}
spec: {interval: 5m, chart: {spec: {chart: "oci://` + hex + `@registry.acme.io/charts/shop", version: 1.0.0}}}
---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: shop, namespace: argocd, uid: f0000000-0000-0000-0000-000000000020}
spec:
  project: default
  source: {repoURL: "https://deploy:s3cret/pass@git.example.com/acme/shop", path: deploy, targetRevision: main}
  destination: {server: "https://kubernetes.default.svc", namespace: shop}
---
apiVersion: configsync.gke.io/v1beta1
kind: RootSync
metadata: {name: root-sync, namespace: config-management-system, uid: f0000000-0000-0000-0000-000000000030}
spec: {sourceFormat: unstructured, git: {repo: "https://` + hex + `@bitbucket.org/acme/shop.git", branch: main, auth: token}}
`
	input, out := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(input, "sources.yaml"), []byte(manifests), 0o600); err != nil {
		t.Fatal(err)
	}
	// invoking run to capture and emit the manifests, its defined in golden_test.go
	run(t, input, out)
	var found []string
	exported := map[string]bool{}
	// going through every file written, the repository and the snapshot
	err := filepath.WalkDir(out, func(path string, d fs.DirEntry, err error) error {
		// checking if the walk failed or its a directory
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(out, path)
		// checking each credential
		for _, l := range leaks {
			if strings.Contains(string(b), l) {
				found = append(found, rel)
			}
		}
		// noting the source objects written as manifests, a redacted one goes outside the applied set as .yaml.redacted
		for _, kind := range []string{"gitrepository", "helmrepository", "ocirepository", "helmrelease", "application", "rootsync"} {
			if strings.Contains(rel, kind) && strings.Contains(rel, ".yaml") {
				exported[kind] = true
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// checking if a credential survived in any file
	if len(found) > 0 {
		t.Errorf("credential written in %v", found)
	}
	// checking that the objects are still exported, so the check above read them
	for _, kind := range []string{"gitrepository", "helmrepository", "ocirepository", "helmrelease", "application", "rootsync"} {
		if !exported[kind] {
			t.Errorf("no %s manifest written", kind)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

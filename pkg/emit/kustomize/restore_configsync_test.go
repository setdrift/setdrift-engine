// tests RESTORE.md's Config Sync note

package kustomize

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/redact"
	pkgresource "setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that RESTORE.md names the repository of the fleet's RootSync, which is left out of the export, says Config Sync syncs the rest again, and counts what names a sync thats gone
func TestConfigSyncRestore(t *testing.T) {
	// res builds a resource with a manifest and a provenance
	res := func(apiVersion, kind, ns, name, manifest string, src snapshotv1alpha1.Source, manager string) *snapshotv1alpha1.Resource {
		return &snapshotv1alpha1.Resource{ApiVersion: apiVersion, Kind: kind, Namespace: ns, Name: name, ManifestJson: manifest,
			Provenance: &snapshotv1alpha1.Provenance{Source: src, Manager: manager}}
	}
	cm := func(name, manager string) *snapshotv1alpha1.Resource {
		return res("v1", "ConfigMap", "shop", name,
			`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"`+name+`","namespace":"shop","annotations":{"configsync.gke.io/git-context":"{\"repo\":\"https://github.com/acme/shop-apps\",\"branch\":\"dev\",\"rev\":\"HEAD\"}"}}}`,
			snapshotv1alpha1.Source_SOURCE_CONFIG_SYNC, manager)
	}
	s := &snapshotv1alpha1.Snapshot{
		Cluster:  &snapshotv1alpha1.Cluster{Name: "prod"},
		Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Resources: []*snapshotv1alpha1.Resource{
			res("configsync.gke.io/v1beta1", "RootSync", "config-management-system", "root-sync",
				`{"apiVersion":"configsync.gke.io/v1beta1","kind":"RootSync","metadata":{"name":"root-sync","namespace":"config-management-system"},"spec":{"sourceType":"git","git":{"repo":"https://github.com/acme/shop","branch":"main","dir":"clusters/prod"}}}`,
				snapshotv1alpha1.Source_SOURCE_PLATFORM, "gke"),
			res("configsync.gke.io/v1beta1", "RepoSync", "shop", "repo-sync",
				`{"apiVersion":"configsync.gke.io/v1beta1","kind":"RepoSync","metadata":{"name":"repo-sync","namespace":"shop"},"spec":{"git":{"repo":"https://github.com/acme/shop-apps","revision":"v1.2.0","dir":"apps"}}}`,
				snapshotv1alpha1.Source_SOURCE_CONFIG_SYNC, "config-management-system/root-sync"),
			cm("web", "config-management-system/root-sync"),
			cm("cart", "shop/repo-sync"),
			cm("stock", "shop/gone-sync"),
			cm("orders", ""),
		},
	}
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	md := string(mustRead(t, filepath.Join(ClusterDir(dir, "prod"), "RESTORE.md")))
	for _, want := range []string{
		"**Config Sync.** 4 objects are synced from Git by Config Sync.",
		"| RootSync config-management-system/root-sync | https://github.com/acme/shop | main | clusters/prod | 2 | no, the platform's |",
		"| RepoSync shop/repo-sync | https://github.com/acme/shop-apps | v1.2.0 | apps | 1 | yes |",
		"| RepoSync shop/gone-sync | https://github.com/acme/shop-apps | dev | unknown | 1 | no, not in the snapshot |",
		"The platform created RootSync config-management-system/root-sync, so it's not in this export.",
		"1 object carries Config Sync's markers",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("RESTORE.md lacks %q:\n%s", want, md)
		}
	}
}

// check that a credential in a sync's source never reaches RESTORE.md, from a git repo, an OCI image, a Helm repo or the git-context annotation
func TestConfigSyncRestoreCredentials(t *testing.T) {
	sync := func(kind, ns, name, spec string) *snapshotv1alpha1.Resource {
		return &snapshotv1alpha1.Resource{ApiVersion: "configsync.gke.io/v1beta1", Kind: kind, Namespace: ns, Name: name,
			ManifestJson: `{"apiVersion":"configsync.gke.io/v1beta1","kind":"` + kind + `","metadata":{"name":"` + name + `","namespace":"` + ns + `"},"spec":` + spec + `}`,
			Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "gke"}}
	}
	s := &snapshotv1alpha1.Snapshot{
		Cluster:  &snapshotv1alpha1.Cluster{Name: "prod"},
		Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Resources: []*snapshotv1alpha1.Resource{
			sync("RootSync", "config-management-system", "root-sync", `{"git":{"repo":"https://ci:tok3n-value@github.com/acme/shop.git?private_token=tok3n-value","branch":"main"}}`),
			sync("RepoSync", "shop", "oci", `{"sourceType":"oci","oci":{"image":"https://ci:tok3n-value@registry.example.com/acme/shop/config"}}`),
			sync("RepoSync", "cart", "helm", `{"sourceType":"helm","helm":{"repo":"https://ci:tok3n-value@charts.example.com","chart":"cart"}}`),
			{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "stock", Name: "web",
				ManifestJson: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"web","namespace":"stock","annotations":{"configsync.gke.io/git-context":"{\"repo\":\"https://ci:tok3n-value@github.com/acme/stock\",\"branch\":\"main\"}"}}}`,
				Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_CONFIG_SYNC, Manager: "stock/repo-sync"}},
			sync("RepoSync", "orders", "scp", `{"git":{"repo":"deploy@github.com:acme/orders.git"}}`),
		},
	}
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	md := string(mustRead(t, filepath.Join(ClusterDir(dir, "prod"), "RESTORE.md")))
	if strings.Contains(md, "tok3n") || strings.Contains(md, "ci:") || strings.Contains(md, "deploy@") {
		t.Errorf("RESTORE.md shows a credential:\n%s", md)
	}
	for _, want := range []string{"| https://github.com/acme/shop.git |", "| https://registry.example.com/acme/shop/config |", "| https://charts.example.com cart |", "| https://github.com/acme/stock |", "| github.com:acme/orders.git |"} {
		if !strings.Contains(md, want) {
			t.Errorf("RESTORE.md lacks %q:\n%s", want, md)
		}
	}
}

// check that RESTORE.md shows a digest-pinned OCI image and an SSH git repo as written, with the git user the clone needs
func TestConfigSyncRestoreSources(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	sync := func(ns, name, spec string) *snapshotv1alpha1.Resource {
		return &snapshotv1alpha1.Resource{ApiVersion: "configsync.gke.io/v1beta1", Kind: "RepoSync", Namespace: ns, Name: name,
			ManifestJson: `{"apiVersion":"configsync.gke.io/v1beta1","kind":"RepoSync","metadata":{"name":"` + name + `","namespace":"` + ns + `"},"spec":` + spec + `}`,
			Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "gke"}}
	}
	s := &snapshotv1alpha1.Snapshot{
		Cluster:  &snapshotv1alpha1.Cluster{Name: "prod"},
		Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Resources: []*snapshotv1alpha1.Resource{
			sync("shop", "oci", `{"sourceType":"oci","oci":{"image":"us-docker.pkg.dev/acme/shop/config@`+digest+`"}}`),
			sync("cart", "scp", `{"git":{"repo":"git@github.com:acme/cart.git"}}`),
			sync("stock", "ssh", `{"git":{"repo":"ssh://git@github.com/acme/stock.git"}}`),
		},
	}
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	md := string(mustRead(t, filepath.Join(ClusterDir(dir, "prod"), "RESTORE.md")))
	for _, want := range []string{"| us-docker.pkg.dev/acme/shop/config@" + digest + " |", "| git@github.com:acme/cart.git |", "| ssh://git@github.com/acme/stock.git |"} {
		if !strings.Contains(md, want) {
			t.Errorf("RESTORE.md lacks %q:\n%s", want, md)
		}
	}
}

// fake tokens for the tests below, split so no scanner takes them for real ones
var (
	fakeGitHubToken = "ghp_" + "Ab3dEf5hIj7lMn9pQr1tUv3xYz5bCd7fGh9j"
	fakeGitLabToken = "glpat-" + "Xy7Kq2Lm9Pn4Rs6Tv8Wz"
)

// fieldSyncs gives back a RepoSync per field a credential can hide in, each manifest as given, and the ConfigMap whose git-context annotation names a branch
func fieldSyncs(manifest func(string) string) []*snapshotv1alpha1.Resource {
	specs := map[string]string{
		"git-revision": `{"git":{"repo":"https://github.com/acme/shop","revision":"` + fakeGitHubToken + `"}}`,
		"git-branch":   `{"git":{"repo":"https://github.com/acme/shop","branch":"` + fakeGitHubToken + `"}}`,
		"git-dir":      `{"git":{"repo":"https://github.com/acme/shop","dir":"x?token=` + fakeGitLabToken + `"}}`,
		"git-dir-url":  `{"git":{"repo":"https://github.com/acme/shop","dir":"https://u:pw@` + `x/y"}}`,
		"oci-dir":      `{"sourceType":"oci","oci":{"image":"us-docker.pkg.dev/acme/shop/config","dir":"x?token=` + fakeGitLabToken + `"}}`,
		"helm-chart":   `{"sourceType":"helm","helm":{"repo":"https://charts.acme.io","chart":"https://u:pw@` + `c.acme.io/cart"}}`,
		"helm-version": `{"sourceType":"helm","helm":{"repo":"https://charts.acme.io","chart":"cart","version":"` + fakeGitHubToken + `"}}`,
	}
	var rs []*snapshotv1alpha1.Resource
	for _, name := range sortedMapKeys(specs) {
		rs = append(rs, &snapshotv1alpha1.Resource{ApiVersion: "configsync.gke.io/v1beta1", Kind: "RepoSync", Namespace: "shop", Name: name,
			ManifestJson: manifest(`{"apiVersion":"configsync.gke.io/v1beta1","kind":"RepoSync","metadata":{"name":"` + name + `","namespace":"shop"},"spec":` + specs[name] + `}`),
			Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "gke"}})
	}
	ctx, _ := json.Marshal(map[string]string{"repo": "https://github.com/acme/stock", "branch": fakeGitHubToken})
	cm, _ := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "web", "namespace": "stock", "annotations": map[string]any{"configsync.gke.io/git-context": string(ctx)}}})
	return append(rs, &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "stock", Name: "web", ManifestJson: manifest(string(cm)),
		Provenance: &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_CONFIG_SYNC, Manager: "stock/repo-sync"}})
}

// syncRestore emits the resources and gives back RESTORE.md
func syncRestore(t *testing.T, rs []*snapshotv1alpha1.Resource) string {
	t.Helper()
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}, Producer: &snapshotv1alpha1.Producer{Version: "test"}, Resources: rs}
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	return string(mustRead(t, filepath.Join(ClusterDir(dir, "prod"), "RESTORE.md")))
}

// leaked tells which part of a credential the fields above hold shows in RESTORE.md
func leaked(md string) []string {
	var out []string
	for _, s := range []string{fakeGitHubToken, fakeGitLabToken, "u:pw", "token="} {
		if strings.Contains(md, s) {
			out = append(out, s)
		}
	}
	return out
}

// check that a credential in a sync's revision, branch, directory, chart or version, or the annotation's branch, never reaches RESTORE.md once collected, as the redactor runs on each object first
func TestConfigSyncRestoreCollectedFields(t *testing.T) {
	collected := func(m string) string {
		u := &unstructured.Unstructured{}
		if err := json.Unmarshal([]byte(m), &u.Object); err != nil {
			t.Fatal(err)
		}
		o := pkgresource.New(u)
		// invoking redact.Object as the collector does on each object, its defined in pkg/redact/redact.go
		redact.Object(o)
		b, err := json.Marshal(o.Object)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	md := syncRestore(t, fieldSyncs(collected))
	if l := leaked(md); l != nil {
		t.Errorf("RESTORE.md shows %q:\n%s", l, md)
	}
	// the redactor replaces a chart URL with a password whole, so the placeholder shows where it was
	if !strings.Contains(md, "| https://charts.acme.io SETDRIFT_REDACTED |") {
		t.Errorf("RESTORE.md lacks the chart without its credential:\n%s", md)
	}
}

// check that RESTORE.md hides a credential in those fields even in a snapshot the redactor didnt see, and shows a usual revision, branch, directory and version as written
func TestConfigSyncRestoreFields(t *testing.T) {
	md := syncRestore(t, fieldSyncs(func(m string) string { return m }))
	if l := leaked(md); l != nil {
		t.Errorf("RESTORE.md shows %q:\n%s", l, md)
	}
	sha := strings.Repeat("0123456789", 4)
	sync := func(name, spec string) *snapshotv1alpha1.Resource {
		return &snapshotv1alpha1.Resource{ApiVersion: "configsync.gke.io/v1beta1", Kind: "RepoSync", Namespace: "shop", Name: name,
			ManifestJson: `{"apiVersion":"configsync.gke.io/v1beta1","kind":"RepoSync","metadata":{"name":"` + name + `","namespace":"shop"},"spec":` + spec + `}`,
			Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "gke"}}
	}
	md = syncRestore(t, []*snapshotv1alpha1.Resource{
		sync("branch", `{"git":{"repo":"https://github.com/acme/shop","branch":"main","dir":"clusters/prod"}}`),
		sync("tag", `{"git":{"repo":"https://github.com/acme/shop","revision":"v1.2.3"}}`),
		sync("sha", `{"git":{"repo":"https://github.com/acme/shop","revision":"`+sha+`"}}`),
		sync("oci", `{"sourceType":"oci","oci":{"image":"us-docker.pkg.dev/acme/shop/config","dir":"clusters/prod"}}`),
		sync("helm", `{"sourceType":"helm","helm":{"repo":"https://charts.acme.io","chart":"cart","version":"1.4.0"}}`),
		sync("ref", `{"git":{"repo":"https://github.com/acme/shop","revision":"refs/heads/release-1.2"}}`),
	})
	for _, want := range []string{
		"| https://github.com/acme/shop | main | clusters/prod |",
		"| https://github.com/acme/shop | v1.2.3 | unknown |",
		"| https://github.com/acme/shop | " + sha + " | unknown |",
		"| us-docker.pkg.dev/acme/shop/config | unknown | clusters/prod |",
		"| https://charts.acme.io cart | 1.4.0 | unknown |",
		"| https://github.com/acme/shop | refs/heads/release-1.2 | unknown |",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("RESTORE.md lacks %q:\n%s", want, md)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

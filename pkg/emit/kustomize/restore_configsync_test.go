// tests RESTORE.md's Config Sync note

package kustomize

import (
	"path/filepath"
	"strings"
	"testing"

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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

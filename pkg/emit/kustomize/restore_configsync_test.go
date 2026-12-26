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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

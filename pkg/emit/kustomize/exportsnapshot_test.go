// checks ExportSnapshot finds the export's own snapshot, never another cluster's taken in the same second, the chaos hunt's CH-5

package kustomize

import (
	"os"
	"path/filepath"
	"testing"

	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// writeSnap writes a snapshot of cluster with id as name in root's snapshots/
func writeSnap(t *testing.T, root, name, cluster, id string) {
	t.Helper()
	b, err := snapshot.Marshal(&snapshotv1alpha1.Snapshot{SchemaVersion: snapshot.SchemaVersion, Id: id, Cluster: &snapshotv1alpha1.Cluster{Name: cluster}})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, SnapshotsDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// check that an export from before the name was recorded still gets its own cluster's snapshot, when another cluster's sorts first in the same second
// the repro was two clusters exported to one root in one second, translate read aaa's snapshot for kind-gaphunt-chaos and dropped its pod range decision
func TestExportSnapshotSameSecond(t *testing.T) {
	root := t.TempDir()
	writeSnap(t, root, "2026-12-29T205427Z-aaa.pb", "aaa", "1111")
	writeSnap(t, root, "2026-12-29T205427Z-kind-gaphunt-chaos.pb", "kind-gaphunt-chaos", "2222")
	old := &ExportInfo{Cluster: "kind-gaphunt-chaos", ExportedAt: "2026-12-29T20:54:27Z"}
	// checking the earlier export, which records only the time, gets its own
	if path, s := ExportSnapshot(root, old); filepath.Base(path) != "2026-12-29T205427Z-kind-gaphunt-chaos.pb" || s.GetId() != "2222" {
		t.Errorf("earlier export: got %s (id %s)", path, s.GetId())
	}
	// checking an export that records the name and id gets exactly that file
	writeSnap(t, root, "2026-12-29T205427Z-kind-gaphunt-chaos-120-3333.pb", "kind-gaphunt-chaos", "3333")
	named := &ExportInfo{Cluster: "kind-gaphunt-chaos", ExportedAt: "2026-12-29T20:54:27Z", Snapshot: "2026-12-29T205427Z-kind-gaphunt-chaos-120-3333.pb", SnapshotID: "3333"}
	if path, s := ExportSnapshot(root, named); filepath.Base(path) != named.Snapshot || s.GetId() != "3333" {
		t.Errorf("named: got %s (id %s)", path, s.GetId())
	}
	// checking a named file that holds another snapshot is refused, not read as the export's
	named.SnapshotID = "4444"
	if path, s := ExportSnapshot(root, named); path != "" || s != nil {
		t.Errorf("a file holding another id: got %s", path)
	}
	// checking two of the export's cluster in one second, without a recorded name, gives neither, since its unclear which
	writeSnap(t, root, "2026-12-29T205427Z-kind-gaphunt-chaos-x.pb", "kind-gaphunt-chaos", "5555")
	if path, _ := ExportSnapshot(root, old); path != "" {
		t.Errorf("two of the cluster's own in one second: got %s", path)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

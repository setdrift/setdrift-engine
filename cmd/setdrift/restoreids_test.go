// tests the restore guard, a cluster whose keys, claims and annotations hold UUIDs, a secret-looking hex key, ARM IDs and AWS IDs keeps every path and name in its RESTORE.md as on disk, through export and translate
// a KeyHider that rewrote inside a command once named restore/volumes/shop/data-redacted-key-N.yaml while the file on disk was data-<uuid>.yaml, and restore broke

package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// restoreCluster is the guard's cluster, ConfigMap keys a UUID and a secret-looking hex, data-<id> claims, ARM IDs and AWS IDs, SUB is the subscription, put in when the test runs, so secret scanners dont flag the file
const restoreCluster = `apiVersion: v1
kind: Namespace
metadata: {name: shop}
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: web
  namespace: shop
  annotations:
    acme.com/disk: /subscriptions/SUB/resourceGroups/MC_shop_shop_eastus/providers/Microsoft.Compute/disks/pvc-SUB
  labels:
    acme.com/instance: i-0123456789abcdef0
    acme.com/subnet: subnet-0123456789abcdef0
data:
  7c1e9b2a-4d3f-4a5b-9c8d-1e2f3a4b5c6d: "a"
  9f86d081884c7d659a2feaa0c55ad015a3bf4f1b: "b"
---
apiVersion: v1
kind: PersistentVolume
metadata:
  name: pvc-7c1e9b2a-4d3f-4a5b-9c8d-1e2f3a4b5c6d
  annotations:
    pv.kubernetes.io/provisioned-by: disk.csi.azure.com
spec:
  capacity: {storage: 1Gi}
  accessModes: [ReadWriteOnce]
  persistentVolumeReclaimPolicy: Retain
  storageClassName: managed-csi
  claimRef: {namespace: shop, name: data-7c1e9b2a-4d3f-4a5b-9c8d-1e2f3a4b5c6d}
  csi:
    driver: disk.csi.azure.com
    volumeHandle: /subscriptions/SUB/resourceGroups/MC_shop_shop_eastus/providers/Microsoft.Compute/disks/pvc-7c1e9b2a-4d3f-4a5b-9c8d-1e2f3a4b5c6d
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: data-7c1e9b2a-4d3f-4a5b-9c8d-1e2f3a4b5c6d
  namespace: shop
spec:
  accessModes: [ReadWriteOnce]
  storageClassName: managed-csi
  volumeName: pvc-7c1e9b2a-4d3f-4a5b-9c8d-1e2f3a4b5c6d
  resources: {requests: {storage: 1Gi}}
status: {phase: Bound}
---
apiVersion: v1
kind: PersistentVolume
metadata:
  name: pvc-9f86d081884c7d659a2feaa0c55ad015a3bf4f1b
spec:
  capacity: {storage: 1Gi}
  accessModes: [ReadWriteOnce]
  persistentVolumeReclaimPolicy: Retain
  storageClassName: managed-csi
  claimRef: {namespace: shop, name: data-9f86d081884c7d659a2feaa0c55ad015a3bf4f1b}
  csi:
    driver: disk.csi.azure.com
    volumeHandle: /subscriptions/SUB/resourceGroups/MC_shop_shop_eastus/providers/Microsoft.Compute/disks/pvc-9f86d081884c7d659a2feaa0c55ad015a3bf4f1b
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: data-9f86d081884c7d659a2feaa0c55ad015a3bf4f1b
  namespace: shop
spec:
  accessModes: [ReadWriteOnce]
  storageClassName: managed-csi
  volumeName: pvc-9f86d081884c7d659a2feaa0c55ad015a3bf4f1b
  resources: {requests: {storage: 1Gi}}
status: {phase: Bound}
`

// restoreSub is the made-up subscription the cluster's ARM IDs hold
const restoreSub = "0f8e2c4a-1b3d-" + "4e5f-8a9b-0c1d2e3f4a5b"

// restorePath matches a file a RESTORE.md names, under the export's own directories
var restorePath = regexp.MustCompile(`(?:restore|namespaces|cluster-scoped)/[A-Za-z0-9._/-]+\.yaml`)

// check that every file a RESTORE.md names exists, every claim and disk it names is the cluster's, and no stand-in is in a command or a path, for the export and each translation
func TestRestoreKeepsIDs(t *testing.T) {
	setClock(t, time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC))
	in, out := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(in, "all.yaml"), []byte(strings.ReplaceAll(restoreCluster, "SUB", restoreSub)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := runCmd(t, "export", "--from-dir", in, "--cluster-name", "prod", "-o", out); err != nil {
		t.Fatalf("export: %v\n%s", err, stderr)
	}
	cluster := filepath.Join(out, "clusters", "prod")
	for _, to := range []string{"eks", "gke"} {
		if _, stderr, err := runCmd(t, "translate", cluster, "--to", to, "--unmatched", "leave-out"); err != nil {
			// a translation that stops for decisions still writes its RESTORE.md, which is checked as well
			t.Logf("translate --to %s: %v\n%s", to, err, stderr)
		}
	}
	playbooks := 0
	err := filepath.WalkDir(out, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "RESTORE.md" {
			return err
		}
		playbooks++
		b, err := os.ReadFile(p) // #nosec G304 -- a file the test's own export wrote
		if err != nil {
			return err
		}
		text := string(b)
		rel, _ := filepath.Rel(out, p)
		// the export's paths are relative to the cluster's directory, a translation's to its own or the cluster's
		for _, f := range restorePath.FindAllString(text, -1) {
			if !fileThere(filepath.Join(cluster, f)) && !fileThere(filepath.Join(filepath.Dir(p), f)) {
				t.Errorf("%s names %s, no such file", rel, f)
			}
		}
		if filepath.ToSlash(rel) == "clusters/prod/RESTORE.md" {
			for _, name := range []string{"data-7c1e9b2a-4d3f-4a5b-9c8d-1e2f3a4b5c6d", "data-9f86d081884c7d659a2feaa0c55ad015a3bf4f1b", "/subscriptions/" + restoreSub + "/resourceGroups/MC_shop_shop_eastus"} {
				if !strings.Contains(text, name) {
					t.Errorf("%s doesnt name %s as the cluster does", rel, name)
				}
			}
		}
		if strings.Contains(text, "redacted-key") {
			t.Errorf("%s holds a stand-in, a command or a path named apart from disk:\n%s", rel, text)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if playbooks < 2 {
		t.Fatalf("only %d RESTORE.md written, the test shows little", playbooks)
	}
}

// fileThere tells if a file is there
func fileThere(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests the file names restore/volumes/ gives each claim

package kustomize

import (
	"path"
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check a claim keeps its name as its file name, a long one is cut and ends in a hash, and two that share a long start or that SafeName makes equal get files of their own
func TestVolumeFileNames(t *testing.T) {
	long := strings.Repeat("a", 240)
	vol := func(ns, claim string) *snapshotv1alpha1.Volume {
		return &snapshotv1alpha1.Volume{Namespace: ns, Claim: claim}
	}
	// invoking volumeFile and snapshotFile, theyre defined in restore_disks.go and restore_volumes.go
	if got := volumeFile(vol("shop", "data-db-0")); got != "restore/volumes/shop/data-db-0.yaml" {
		t.Errorf("short claim: got %q", got)
	}
	if got := snapshotFile(vol("shop", "data-db-0")); got != "restore/volumes/shop/data-db-0.snapshot" {
		t.Errorf("short claim snapshot: got %q", got)
	}
	seen := map[string]string{}
	// going through claims that would share a file if only cut or only made safe
	for _, claim := range []string{long + "-0", long + "-1", "data:db", "data_db"} {
		for _, f := range []string{volumeFile(vol("shop", claim)), snapshotFile(vol("shop", claim))} {
			// checking the file name fits in 255 bytes with room to spare
			if n := len(path.Base(f)); n > maxFileName+len("-12345678.snapshot") {
				t.Errorf("%q: file name is %d bytes", claim, n)
			}
			// checking no two claims share a file
			if other, ok := seen[f]; ok {
				t.Errorf("%q and %q share %s", claim, other, f)
			}
			seen[f] = claim
		}
	}
	// checking a namespace of only dots never names a directory above restore/volumes/
	if got := volumeFile(vol("..", "data")); !strings.HasPrefix(got, "restore/volumes/__/data-") {
		t.Errorf("dot namespace: got %q", got)
	}
	// checking that SafeName's a b and a_b, the same directory, get files of their own for the same claim
	if a, b := volumeFile(vol("a b", "data")), volumeFile(vol("a_b", "data")); a == b {
		t.Errorf("namespaces a b and a_b share %s", a)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

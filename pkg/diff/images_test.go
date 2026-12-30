// tests comparing the digests each workload's Pods run, and saying how images were compared

package diff

import (
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that two live snapshots with one tag running two digests differ, the same digest doesnt, and a side with no running digests compares references only and says so
func TestRunningDigests(t *testing.T) {
	const web = `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"web","namespace":"shop"},"spec":{"template":{"spec":{"containers":[{"name":"web","image":"acme/web:v1.4.2"}]}}}}`
	live := func(name string, digests ...string) *snapshotv1alpha1.Snapshot {
		s := snap(name, "", "", res("apps/v1", "Deployment", "shop", "web", web, unmanaged, ""))
		s.Scope = &snapshotv1alpha1.ReadScope{Mode: "cluster"}
		if len(digests) > 0 {
			s.Inventory = &snapshotv1alpha1.Inventory{RunningImages: []*snapshotv1alpha1.RunningImage{
				{Namespace: "shop", Group: "apps", Kind: "Deployment", Name: "web", Container: "web", Digests: digests}}}
		}
		return s
	}
	// checking if the same tag running two digests is a difference, compared by digest
	r, err := Compare(live("prod-east", "sha256:aaa"), live("prod-west", "sha256:bbb"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Images.By != ImagesByDigest || len(r.Changed) != 1 || r.Same() || r.Changed[0].Fields[0].Path != "running image digest of container web" ||
		r.Changed[0].Fields[0].A != "sha256:aaa" || r.Changed[0].Fields[0].B != "sha256:bbb" {
		t.Fatalf("images %+v changed %+v", r.Images, r.Changed)
	}
	// checking if the same digest is no difference
	if r, _ = Compare(live("prod-east", "sha256:aaa"), live("prod-west", "sha256:aaa"), Options{}); r.Images.By != ImagesByDigest || !r.Same() || r.Identical != 1 {
		t.Errorf("same digest: images %+v changed %+v", r.Images, r.Changed)
	}
	// checking if a side with no running digests compares by reference, says which side and why, and the tags match
	r, _ = Compare(live("prod-east", "sha256:aaa"), live("prod-west"), Options{})
	if r.Images.By != ImagesByReference || !strings.Contains(r.Images.Why, "prod-west recorded no running digests (export --full-list records them)") || !r.Same() {
		t.Errorf("one side: images %+v changed %+v", r.Images, r.Changed)
	}
	// checking if a snapshot read from files compares by reference
	files := live("local", "sha256:bbb")
	files.Scope.Mode = "files"
	if r, _ = Compare(live("prod-east", "sha256:aaa"), files, Options{}); r.Images.By != ImagesByReference || !strings.Contains(r.Images.Why, "local was read from files") || !r.Same() {
		t.Errorf("files: images %+v changed %+v", r.Images, r.Changed)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

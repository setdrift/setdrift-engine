// tests the record earlier versions kept on a translated class, setdrift.io/source-class: a translation removes it unread, and a target profile never reads it

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// a GKE class an earlier version translated from EKS gp3 at 6000 IOPS, with its record
const recorded = `apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: tuned
  annotations:
    setdrift.io/source-class: '{"platform":"eks","provisioner":"ebs.csi.eks.amazonaws.com","parameters":{"iops":"6000","throughput":"250","type":"gp3"}}'
provisioner: pd.csi.storage.gke.io
parameters: {type: pd-balanced}`

// check that a translation goes from the class as it is and removes an old record, it no longer restores from it
func TestOldRecordRemoved(t *testing.T) {
	r, err := Translate([]*unstructured.Unstructured{u(t, recorded)}, platform.GKE, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "StorageClass", "tuned")
	if p == nil || opAt(p, "/metadata/annotations/setdrift.io~1source-class") == nil || !strings.Contains(strings.Join(p.Why, " "), "is removed, unread") {
		t.Fatalf("tuned: %+v", p)
	}
	// checking the class is GKE's pd-balanced translated, not the recorded gp3 at 6000 IOPS
	if op := opAt(p, "/parameters"); op == nil || op.Value.(map[string]any)["iops"] != nil {
		t.Errorf("parameters: %+v", op)
	}
}

// check that a profile never reads an earlier version's record, for the recorded platform or any other, and that RecordedClasses names the classes carrying one, for target-profile's note
func TestProfileIgnoresRecords(t *testing.T) {
	objs := []*unstructured.Unstructured{u(t, recorded)}
	for _, d := range []platform.Distribution{platform.EKS, platform.AKS} {
		p, err := ProfileFor(objs, platform.GKE, d, "home", "", load(t))
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Objects) != 0 {
			t.Errorf("%s profile read the record: %+v", d, p.Objects)
		}
	}
	if got := RecordedClasses(objs); len(got) != 1 || got[0] != "StorageClass/tuned" {
		t.Errorf("recorded: %v", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

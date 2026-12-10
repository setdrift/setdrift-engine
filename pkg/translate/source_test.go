// tests the record earlier versions kept on a translated class, setdrift.io/source-class: a translation removes it, and a target profile reads it once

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
	if p == nil || opAt(p, "/metadata/annotations/setdrift.io~1source-class") == nil || !strings.Contains(strings.Join(p.Why, " "), "setdrift target-profile reads the record") {
		t.Fatalf("tuned: %+v", p)
	}
	// checking the class is GKE's pd-balanced translated, not the recorded gp3 at 6000 IOPS
	if op := opAt(p, "/parameters"); op == nil || op.Value.(map[string]any)["iops"] != nil {
		t.Errorf("parameters: %+v", op)
	}
}

// check that a profile for the recorded platform takes the class's driver and parameters from the record, and one for another platform doesnt
func TestProfileFromRecords(t *testing.T) {
	objs := []*unstructured.Unstructured{u(t, recorded)}
	p, err := ProfileFor(objs, platform.GKE, platform.EKS, "home", "", load(t))
	if err != nil {
		t.Fatal(err)
	}
	set := p.Objects["StorageClass/tuned"].Set
	if set["provisioner"] != "ebs.csi.eks.amazonaws.com" || set["parameters"].(map[string]any)["iops"] != "6000" {
		t.Errorf("objects: %+v", p.Objects)
	}
	if p, _ := ProfileFor(objs, platform.GKE, platform.AKS, "home", "", load(t)); len(p.Objects) != 0 {
		t.Errorf("AKS profile: %+v", p.Objects)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

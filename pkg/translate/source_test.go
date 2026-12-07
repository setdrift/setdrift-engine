// tests the record a class keeps of its original, through a chain of translations and in the format older translations wrote

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that a class going on to a third platform starts from the original, not the middle one's translation of it
// GKE's db_password is renamed db-password for Azure Key Vault, and EKS, which takes either, gets db_password back, with the snapshot class's original parameters still recorded
func TestThirdStopStartsFromTheOriginal(t *testing.T) {
	objs := []*unstructured.Unstructured{}
	// taking the secret provider and snapshot classes from GKE's round-trip cluster
	for _, o := range cluster(t, platform.GKE) {
		// checking if its one of the two classes
		if k := o.GetKind(); k == "SecretProviderClass" || k == "VolumeSnapshotClass" {
			objs = append(objs, o)
		}
	}
	// invoking translated from GKE to AKS, its defined in roundtrip_test.go
	onAKS := translated(t, objs, platform.GKE, platform.AKS)
	// checking if the secret was renamed for Azure Key Vault
	if got := find(onAKS, "SecretProviderClass", "db").Object["spec"].(map[string]any)["parameters"].(map[string]any)["objects"]; !strings.Contains(got.(string), "db-password") {
		t.Fatalf("on AKS: %v", got)
	}
	// translating on from AKS to EKS
	onEKS := translated(t, onAKS, platform.AKS, platform.EKS)
	spc := find(onEKS, "SecretProviderClass", "db")
	// checking if EKS got GKE's original name back
	if got := spc.Object["spec"].(map[string]any)["parameters"].(map[string]any)["objects"].(string); !strings.Contains(got, "db_password") {
		t.Errorf("on EKS the secret is %q, want GKE's db_password", got)
	}
	rec := spc.GetAnnotations()[capability.SourceClassAnnotation]
	// checking if the record still names GKE
	if !strings.Contains(rec, `"platform":"gke"`) {
		t.Errorf("the record is %s, want GKE's original", rec)
	}
	snap := find(onEKS, "VolumeSnapshotClass", "snaps").GetAnnotations()[capability.SourceClassAnnotation]
	// checking if the snapshot class's record still holds GKE's parameters
	if !strings.Contains(snap, `"storage-locations":"us-central1"`) {
		t.Errorf("the snapshot class's record is %s, want GKE's parameters", snap)
	}
}

// check that a StorageClass's record reads as it always has, in the order platform, provisioner, parameters, so translations made before still restore
func TestSourceRecordFormat(t *testing.T) {
	old := `{"platform":"eks","provisioner":"ebs.csi.eks.amazonaws.com","parameters":{"type":"gp3"}}`
	// invoking sourceOf to read a record in the old format, its defined in source.go
	rec, ok := sourceOf(map[string]any{capability.SourceClassAnnotation: old}, "provisioner")
	// checking if every part was read
	if !ok || rec.Platform != "eks" || rec.Value != "ebs.csi.eks.amazonaws.com" || rec.Parameters["type"] != "gp3" {
		t.Fatalf("%+v %v", rec, ok)
	}
	tr := &translator{from: platform.EKS, to: platform.GKE}
	p := &Patch{}
	// invoking source to write the record again, its defined in source.go
	tr.source(p, nil, "provisioner", rec.Value, rec.Parameters)
	// checking if the record written is the same text
	if got := p.Ops[0].Value.(map[string]any)[capability.SourceClassAnnotation]; got != old {
		t.Errorf("wrote %s, want %s", got, old)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

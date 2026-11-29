package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// a class going on to a third platform starts from the original, not the middle one's translation of it
// GKE's db_password is renamed db-password for Azure Key Vault, and EKS, which takes either, gets db_password back, with the snapshot class's original parameters still recorded
func TestThirdStopStartsFromTheOriginal(t *testing.T) {
	objs := []*unstructured.Unstructured{}
	for _, o := range cluster(t, platform.GKE) {
		if k := o.GetKind(); k == "SecretProviderClass" || k == "VolumeSnapshotClass" {
			objs = append(objs, o)
		}
	}
	onAKS := translated(t, objs, platform.GKE, platform.AKS)
	if got := find(onAKS, "SecretProviderClass", "db").Object["spec"].(map[string]any)["parameters"].(map[string]any)["objects"]; !strings.Contains(got.(string), "db-password") {
		t.Fatalf("on AKS: %v", got)
	}
	onEKS := translated(t, onAKS, platform.AKS, platform.EKS)
	spc := find(onEKS, "SecretProviderClass", "db")
	if got := spc.Object["spec"].(map[string]any)["parameters"].(map[string]any)["objects"].(string); !strings.Contains(got, "db_password") {
		t.Errorf("on EKS the secret is %q, want GKE's db_password", got)
	}
	rec := spc.GetAnnotations()[capability.SourceClassAnnotation]
	if !strings.Contains(rec, `"platform":"gke"`) {
		t.Errorf("the record is %s, want GKE's original", rec)
	}
	snap := find(onEKS, "VolumeSnapshotClass", "snaps").GetAnnotations()[capability.SourceClassAnnotation]
	if !strings.Contains(snap, `"storage-locations":"us-central1"`) {
		t.Errorf("the snapshot class's record is %s, want GKE's parameters", snap)
	}
}

// a StorageClass's record reads as it always has, in the order platform, provisioner, parameters, so translations made before still restore
func TestSourceRecordFormat(t *testing.T) {
	old := `{"platform":"eks","provisioner":"ebs.csi.eks.amazonaws.com","parameters":{"type":"gp3"}}`
	rec, ok := sourceOf(map[string]any{capability.SourceClassAnnotation: old}, "provisioner")
	if !ok || rec.Platform != "eks" || rec.Value != "ebs.csi.eks.amazonaws.com" || rec.Parameters["type"] != "gp3" {
		t.Fatalf("%+v %v", rec, ok)
	}
	tr := &translator{from: platform.EKS, to: platform.GKE}
	p := &Patch{}
	tr.source(p, nil, "provisioner", rec.Value, rec.Parameters)
	if got := p.Ops[0].Value.(map[string]any)[capability.SourceClassAnnotation]; got != old {
		t.Errorf("wrote %s, want %s", got, old)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

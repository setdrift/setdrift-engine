// tests that a stored AKS snapshot gets AKS's own unmarked objects marked as the platform's, the same ones the stage marks on a live run

package provenance

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that AKS's managed autoscaler's status ConfigMap in kube-system moves to the platform's, but only on AKS, and not once anyone else wrote it
func TestMarkPlatformOwnedAutoscalerStatus(t *testing.T) {
	status := func(managers ...string) *snapshotv1alpha1.Resource {
		r := &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "kube-system", Name: "cluster-autoscaler-status",
			Provenance: &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED}}
		for _, m := range managers {
			r.FieldManagers = append(r.FieldManagers, &snapshotv1alpha1.FieldManager{Manager: m, Operation: "Update"})
		}
		return r
	}
	snap := func(platform string, r ...*snapshotv1alpha1.Resource) *snapshotv1alpha1.Snapshot {
		return &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Platform: platform}, Resources: r}
	}
	aks, edited, unwritten := status("cluster-autoscaler"), status("cluster-autoscaler", "kubectl-edit"), status()
	shop := &snapshotv1alpha1.Resource{Kind: "ConfigMap", Namespace: "shop", Name: "cluster-autoscaler-status",
		Provenance:    &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
		FieldManagers: []*snapshotv1alpha1.FieldManager{{Manager: "cluster-autoscaler"}}}
	MarkPlatformOwned(snap("AKS", aks, edited, unwritten, shop))
	if p := aks.GetProvenance(); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || p.GetManager() != "aks" {
		t.Errorf("AKS's autoscaler status is %v, want AKS's own", p)
	}
	for _, r := range []*snapshotv1alpha1.Resource{edited, unwritten, shop} {
		if r.GetProvenance().GetSource() != snapshotv1alpha1.Source_SOURCE_UNMANAGED {
			t.Errorf("%s/%s with managers %v moved to the platform's", r.GetNamespace(), r.GetName(), r.GetFieldManagers())
		}
	}
	eks := status("cluster-autoscaler")
	MarkPlatformOwned(snap("eks", eks))
	if eks.GetProvenance().GetSource() != snapshotv1alpha1.Source_SOURCE_UNMANAGED {
		t.Error("an EKS cluster's own autoscaler status moved to the platform's")
	}
	// a snapshot without a cluster is left alone
	MarkPlatformOwned(&snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{status("cluster-autoscaler")}})
}

// check that the stage marks each of aksOwned the platform's on a live AKS run, so a stored snapshot marked by MarkPlatformOwned reads as a new one does
func TestMarkPlatformOwnedMatchesStage(t *testing.T) {
	aks := &platform.Stage{Result: &platform.Classification{Distribution: platform.AKS, Confidence: platform.HighConfidence}}
	for key, manager := range aksOwned {
		// the key is namespace/kind/name
		parts := strings.Split(key, "/")
		ns, kind, name := parts[0], parts[1], parts[2]
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": kind}}
		u.SetNamespace(ns)
		u.SetName(name)
		u.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: manager, Operation: metav1.ManagedFieldsOperationUpdate}})
		// invoking Classify as the stage does, its defined in provenance.go
		p := LabelClassifier{Platform: aks}.Classify(resource.New(u))
		if p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || p.GetManager() != "aks" {
			t.Errorf("%s written by %s is %v on AKS, want AKS's own", key, manager, p)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

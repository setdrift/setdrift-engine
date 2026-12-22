// tests that an object no marker names is told from who wrote it, SetDrift's agent from its labels and Argo CD from its field managers

package provenance

import (
	"encoding/json"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// write is one managedFields entry, a manager and the subresource it wrote
type write struct{ manager, subresource string }

// check that the classifier and Resolve agree on each mix of labels, markers and writers
func TestByWriter(t *testing.T) {
	agent := map[string]string{managedByLabel: SetDriftAgent, agentNameLabel: SetDriftAgent}
	// going over each object and the manager it should get
	for _, tc := range []struct {
		name        string
		kind        string
		labels, ann map[string]string
		writes      []write
		want        snapshotv1alpha1.Source
		manager     string
	}{
		{name: "argo cd's createnamespace", kind: "Namespace", writes: []write{{"argocd-controller", ""}},
			want: snapshotv1alpha1.Source_SOURCE_ARGO_CD},
		{name: "a crd argo cd and the api server wrote", kind: "CustomResourceDefinition",
			writes: []write{{"argocd-controller", ""}, {"kube-apiserver", "status"}, {"kube-apiserver", ""}},
			want:   snapshotv1alpha1.Source_SOURCE_ARGO_CD},
		{name: "argo cd's client-side apply", kind: "Namespace",
			writes: []write{{"argocd-application-controller", ""}, {"argocd-controller", ""}}, want: snapshotv1alpha1.Source_SOURCE_ARGO_CD},
		{name: "a cluster controller doesnt count", kind: "Namespace",
			writes: []write{{"argocd-controller", ""}, {"kube-controller-manager", ""}}, want: snapshotv1alpha1.Source_SOURCE_ARGO_CD},
		{name: "a kubectl edit leaves it unmanaged", kind: "Namespace",
			writes: []write{{"argocd-controller", ""}, {"kubectl-edit", ""}}, want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
		{name: "a status write by someone else still counts as argo cd's", kind: "Namespace",
			writes: []write{{"argocd-controller", ""}, {"some-controller", "status"}}, want: snapshotv1alpha1.Source_SOURCE_ARGO_CD},
		{name: "no writer at all", kind: "Namespace", want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
		{name: "only the cluster wrote it", kind: "Namespace", writes: []write{{"kube-apiserver", ""}},
			want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
		{name: "flux isnt inferred", kind: "Namespace", writes: []write{{"kustomize-controller", ""}},
			want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
		{name: "a marker wins over the writer", kind: "Namespace", ann: map[string]string{helmReleaseName: "web", helmReleaseNS: "shop"},
			writes: []write{{"argocd-controller", ""}}, want: snapshotv1alpha1.Source_SOURCE_HELM, manager: "shop/web"},
		{name: "a pipeline's annotations win over the writer", kind: "Namespace",
			ann:    map[string]string{SourceRepoAnnotation: "https://github.com/acme/shop"},
			writes: []write{{"argocd-controller", ""}}, want: snapshotv1alpha1.Source_SOURCE_CI_CD, manager: "https://github.com/acme/shop"},
		{name: "setdrift's agent key", kind: "Secret", labels: agent, writes: []write{{SetDriftAgent, ""}},
			want: snapshotv1alpha1.Source_SOURCE_OPERATOR, manager: SetDriftAgent},
		{name: "setdrift's agent key after a kubectl edit", kind: "Secret", labels: agent,
			writes: []write{{SetDriftAgent, ""}, {"kubectl-edit", ""}}, want: snapshotv1alpha1.Source_SOURCE_OPERATOR, manager: SetDriftAgent},
		{name: "only the chart's name label isnt the agent's", kind: "Secret",
			labels: map[string]string{agentNameLabel: SetDriftAgent, managedByLabel: "Helm"}, writes: []write{{"kubectl-create", ""}},
			want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := object("v1", tc.kind, "", "acme", tc.labels, tc.ann)
			var mf []metav1.ManagedFieldsEntry
			var fms []*snapshotv1alpha1.FieldManager
			// writing the managedFields entries, and the snapshot's field managers for Resolve
			for _, w := range tc.writes {
				mf = append(mf, metav1.ManagedFieldsEntry{Manager: w.manager, Subresource: w.subresource})
				fms = append(fms, &snapshotv1alpha1.FieldManager{Manager: w.manager, Subresource: w.subresource})
			}
			o.SetManagedFields(mf)
			// invoking Classify, its defined in provenance.go
			got := LabelClassifier{}.Classify(o)
			// checking if the classifier gave the expected source and manager
			if got.Source != tc.want || got.Manager != tc.manager {
				t.Fatalf("Classify = %s %q, want %s %q", got.Source, got.Manager, tc.want, tc.manager)
			}
			// checking if an inferred Argo CD manager says so in its evidence
			if inferred := got.Evidence[InferredEvidence] == "writer"; inferred != (tc.want == snapshotv1alpha1.Source_SOURCE_ARGO_CD) {
				t.Errorf("evidence %v, inferred %v", got.Evidence, inferred)
			}
			// checking that IsSetDriftOwn names exactly the agent's objects
			if own := IsSetDriftOwn(got); own != (tc.manager == SetDriftAgent) {
				t.Errorf("IsSetDriftOwn = %v", own)
			}
			// a snapshot from before these rules has the markers' provenance, Resolve should reach the same answer
			stored := LabelClassifier{}.pipeline(o, LabelClassifier{}.fromMarkers(o, nil))
			manifest, err := json.Marshal(o.Object)
			if err != nil {
				t.Fatal(err)
			}
			r := &snapshotv1alpha1.Resource{Kind: tc.kind, Name: "acme", ManifestJson: string(manifest), FieldManagers: fms, Provenance: stored}
			// invoking Resolve, its defined in writer.go
			if res := Resolve(r); res.Source != got.Source || res.Manager != got.Manager {
				t.Errorf("Resolve = %s %q, Classify %s %q", res.Source, res.Manager, got.Source, got.Manager)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

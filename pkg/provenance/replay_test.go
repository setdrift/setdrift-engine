// tests that the markers a snapshot keeps as evidence give the same owner when theyre put back on the stripped object

package provenance

import (
	"maps"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that each tool's object, classified, stripped of its markers as normalize does, and given them back from its evidence, is classified the same again
// and that evidence that isnt a marker, like a platform's field managers, isnt put on the object
func TestRestoreMarkers(t *testing.T) {
	const argoLabel = "shop.acme.io/app"
	// going over an object of each tool and the labels and annotations normalize strips from it
	for _, tc := range []struct {
		name                 string
		apiVersion, kind, ns string
		labels, ann          map[string]string
	}{
		{name: "Helm, cluster-scoped, release in another namespace", apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRole",
			labels: map[string]string{managedByLabel: "Helm"}, ann: map[string]string{helmReleaseName: "web", helmReleaseNS: "shop"}},
		{name: "Flux Kustomization in another namespace", kind: "ConfigMap", ns: "shop",
			labels: map[string]string{fluxKustomizeName: "apps", fluxKustomizeNS: "flux-system"}},
		{name: "Flux HelmRelease", kind: "ConfigMap", ns: "shop",
			labels: map[string]string{fluxHelmName: "web", fluxHelmNS: "flux-system"}, ann: map[string]string{helmReleaseName: "shop-web", helmReleaseNS: "shop"}},
		{name: "Argo CD tracking id", kind: "ConfigMap", ns: "shop",
			ann: map[string]string{argoTrackingID: "web:/ConfigMap:shop/settings"}},
		{name: "Argo CD custom instance label", kind: "ConfigMap", ns: "shop",
			labels: map[string]string{argoLabel: "web"}},
		{name: "CI/CD source", kind: "ConfigMap", ns: "shop",
			ann: map[string]string{SourceRepoAnnotation: "https://github.com/acme/shop", SourcePathAnnotation: "deploy/prod"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := LabelClassifier{ArgoInstanceLabel: argoLabel}
			// checking if the case names no API version, if so its a core one
			if tc.apiVersion == "" {
				tc.apiVersion = "v1"
			}
			want := c.Classify(object(tc.apiVersion, tc.kind, tc.ns, "settings", maps.Clone(tc.labels), maps.Clone(tc.ann)))
			// checking if the live object has a tool as its owner, if not the case proves nothing
			if want.GetSource() == snapshotv1alpha1.Source_SOURCE_UNMANAGED {
				t.Fatalf("live object unmanaged, want a tool's")
			}
			// stripping the markers, as normalize does, only the managed-by label stays
			stripped := object(tc.apiVersion, tc.kind, tc.ns, "settings", nil, nil)
			if v := tc.labels[managedByLabel]; v != "" {
				stripped.SetLabels(map[string]string{managedByLabel: v})
			}
			c.RestoreMarkers(stripped, want)
			got := c.Classify(stripped)
			if got.GetSource() != want.GetSource() || got.GetManager() != want.GetManager() {
				t.Errorf("replayed as %v %q, live %v %q", got.GetSource(), got.GetManager(), want.GetSource(), want.GetManager())
			}
			// checking if the object got back exactly its markers
			if l := stripped.GetLabels(); !maps.Equal(l, tc.labels) && (len(l) > 0 || len(tc.labels) > 0) {
				t.Errorf("labels = %v, want %v", l, tc.labels)
			}
			if a := stripped.GetAnnotations(); !maps.Equal(a, tc.ann) && (len(a) > 0 || len(tc.ann) > 0) {
				t.Errorf("annotations = %v, want %v", a, tc.ann)
			}
		})
	}
	// checking that a tool's markers already on the object win, its set isnt mixed with the evidence's into an owner that never existed, and other tools' sets still go back
	mine := object("v1", "ConfigMap", "shop", "settings", map[string]string{fluxKustomizeName: "mine"}, map[string]string{helmReleaseName: "own"})
	(LabelClassifier{}).RestoreMarkers(mine, &snapshotv1alpha1.Provenance{Evidence: map[string]string{
		fluxKustomizeName: "apps", fluxKustomizeNS: "flux-system", helmReleaseName: "web", helmReleaseNS: "shop", argoTrackingID: "web:/ConfigMap:shop/settings",
	}})
	if want := map[string]string{fluxKustomizeName: "mine"}; !maps.Equal(mine.GetLabels(), want) {
		t.Errorf("labels = %v, want %v", mine.GetLabels(), want)
	}
	if want := map[string]string{helmReleaseName: "own", argoTrackingID: "web:/ConfigMap:shop/settings"}; !maps.Equal(mine.GetAnnotations(), want) {
		t.Errorf("annotations = %v, want %v", mine.GetAnnotations(), want)
	}
	// checking that evidence thats no marker, and an empty evidence, put nothing on the object
	o := object("v1", "ConfigMap", "kube-system", "settings", nil, nil)
	c := LabelClassifier{}
	c.RestoreMarkers(o, &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "eks", Evidence: map[string]string{"fieldManager": "eks", "ownerReference": "x"}})
	c.RestoreMarkers(o, nil)
	if len(o.GetLabels()) > 0 || len(o.GetAnnotations()) > 0 {
		t.Errorf("labels %v and annotations %v, want none", o.GetLabels(), o.GetAnnotations())
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

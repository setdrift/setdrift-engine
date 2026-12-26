// puts the tool markers a snapshot kept as evidence back on its objects, so ownership can be replayed from a stored snapshot offline

package provenance

import (
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// markerLabels and markerAnnotations are the Flux, Argo CD, Helm and CI/CD markers fromMarkers and pipeline read that normalize removes from the manifest
// the snapshot keeps the ones that decided an object's owner as its evidence, only those keys, never a whole label or annotation map, and after redaction ran
var (
	markerLabels      = []string{fluxKustomizeName, fluxKustomizeNS, fluxHelmName, fluxHelmNS}
	markerAnnotations = append([]string{argoTrackingID, helmReleaseName, helmReleaseNS}, SourceAnnotations...)
)

// RestoreMarkers takes an object rebuilt from a snapshot's manifest and the provenance stored with it, and puts the markers the evidence kept back on the object
// classifying the objects again then gives the same Helm, Flux, Argo CD and CI/CD owners as the live run, the custom Argo CD instance label is c.ArgoInstanceLabel
// evidence keys that arent markers, like a platform's field managers, are left out, and a marker already on the object is kept as it is
func (c LabelClassifier) RestoreMarkers(o *resource.Object, p *snapshotv1alpha1.Provenance) {
	ev := p.GetEvidence()
	// checking if theres no evidence, if so theres nothing to put back
	if len(ev) == 0 {
		return
	}
	labels := markerLabels
	// checking if a custom Argo CD instance label is set, if so its a marker too, normalize removes it like the others
	if c.ArgoInstanceLabel != "" && c.ArgoInstanceLabel != DefaultArgoInstanceLabel {
		labels = append(labels[:len(labels):len(labels)], c.ArgoInstanceLabel)
	}
	// invoking restore to put the labels and then the annotations back, its defined below
	if l := restore(o.GetLabels(), ev, labels); l != nil {
		o.SetLabels(l)
	}
	if a := restore(o.GetAnnotations(), ev, markerAnnotations); a != nil {
		o.SetAnnotations(a)
	}
}

// restore takes an object's labels or annotations, the evidence and the marker keys, and gives back the map with the evidence's markers added, or nil when none were added
func restore(m, ev map[string]string, keys []string) map[string]string {
	added := false
	// going through the marker keys to add the ones the evidence kept
	for _, k := range keys {
		v, ok := ev[k]
		// checking if the evidence kept the key and the object doesnt have it, if so its added
		if !ok || v == "" || m[k] != "" {
			continue
		}
		// checking if the object has no map yet, if so one is made
		if m == nil {
			m = map[string]string{}
		}
		m[k] = v
		added = true
	}
	// checking if nothing was added, if so the object is left as is
	if !added {
		return nil
	}
	return m
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

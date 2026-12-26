// puts the tool markers a snapshot kept as evidence back on its objects, so ownership can be replayed from a stored snapshot offline

package provenance

import (
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// markerSet is one tool's markers that fromMarkers or pipeline read and normalize removes from the manifest, put back all together or not at all
type markerSet struct {
	// whether the keys are labels, otherwise theyre annotations
	labels bool
	keys   []string
}

// markerSets are the Flux, Argo CD, Helm and CI/CD markers, one set per tool
// the snapshot keeps the ones that decided an object's owner as its evidence, only those keys, never a whole label or annotation map, and after redaction ran
var markerSets = []markerSet{
	{labels: true, keys: []string{fluxKustomizeName, fluxKustomizeNS}},
	{labels: true, keys: []string{fluxHelmName, fluxHelmNS}},
	{keys: []string{argoTrackingID}},
	{keys: []string{helmReleaseName, helmReleaseNS}},
	{keys: SourceAnnotations},
}

// RestoreMarkers takes an object rebuilt from a snapshot's manifest and the provenance stored with it, and puts the markers the evidence kept back on the object
// classifying the objects again then gives the same Helm, Flux, Argo CD and CI/CD owners as the live run
// each tool's markers go back all together or not at all, a tool's set with any key already on the object is left as it is, so a replay never mixes two owners into one that never existed
// evidence keys that arent markers, like a platform's field managers, are left out
// it changes o, so it must run on a copy rebuilt from the snapshot, never on objects that go on to an emitter, the markers would end up in the export
// the custom Argo CD instance label isnt recorded in the snapshot, so the caller must carry it, as c.ArgoInstanceLabel, from the run that took the snapshot
// a replay through Process flags MANAGER_NOT_FOUND on Helm objects wrongly, since Helm's release records are dropped before the snapshot is built, so a caller must skip or suppress that finding
func (c LabelClassifier) RestoreMarkers(o *resource.Object, p *snapshotv1alpha1.Provenance) {
	ev := p.GetEvidence()
	// checking if theres no evidence, if so theres nothing to put back
	if len(ev) == 0 {
		return
	}
	sets := markerSets
	// checking if a custom Argo CD instance label is set, if so its a marker set too, normalize removes it like the others
	if c.ArgoInstanceLabel != "" && c.ArgoInstanceLabel != DefaultArgoInstanceLabel {
		sets = append(sets[:len(sets):len(sets)], markerSet{labels: true, keys: []string{c.ArgoInstanceLabel}})
	}
	labels, ann := o.GetLabels(), o.GetAnnotations()
	changedLabels, changedAnn := false, false
	// going through each tool's set to put it back
	for _, s := range sets {
		m := &ann
		if s.labels {
			m = &labels
		}
		// invoking restore to add the set, its defined below
		if restore(m, ev, s.keys) {
			if s.labels {
				changedLabels = true
			} else {
				changedAnn = true
			}
		}
	}
	// checking if labels or annotations were added, if so theyre written back
	if changedLabels {
		o.SetLabels(labels)
	}
	if changedAnn {
		o.SetAnnotations(ann)
	}
}

// restore takes an object's labels or annotations, the evidence and one tool's marker keys, and adds the keys the evidence kept, and tells if it added any
// when any key of the set is already on the object nothing is added, the object's own markers win
func restore(m *map[string]string, ev map[string]string, keys []string) bool {
	// checking if the object already carries any of the set, if so the set is left alone
	for _, k := range keys {
		if (*m)[k] != "" {
			return false
		}
	}
	added := false
	// going through the keys to add the ones the evidence kept
	for _, k := range keys {
		// checking if the evidence kept the key, if not its skipped
		v := ev[k]
		if v == "" {
			continue
		}
		// checking if the object has no map yet, if so one is made
		if *m == nil {
			*m = map[string]string{}
		}
		(*m)[k] = v
		added = true
	}
	return added
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

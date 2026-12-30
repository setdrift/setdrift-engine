// compares the image digests each workload's Pods run, when both snapshots recorded them, so one tag pointing at two images is a difference

package diff

import (
	"fmt"
	"slices"
	"strings"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// runningImages are a side's running digests, by workload key and then container
type runningImages map[Key]map[string][]string

// readRunning takes a snapshot and the namespace map turned around, and gives back its running digests keyed as the comparison keys its resources
func readRunning(s *snapshotv1alpha1.Snapshot, back map[string]string) runningImages {
	out := runningImages{}
	for _, ri := range s.GetInventory().GetRunningImages() {
		ns := ri.GetNamespace()
		// checking if the namespace is mapped from the first side's, if so its keyed by that name
		if from, ok := back[ns]; ok {
			ns = from
		}
		k := Key{Group: ri.GetGroup(), Kind: ri.GetKind(), Namespace: ns, Name: ri.GetName()}
		if out[k] == nil {
			out[k] = map[string][]string{}
		}
		out[k][ri.GetContainer()] = ri.GetDigests()
	}
	return out
}

// compareImagesBy takes both snapshots, the namespace map turned around and the sides' labels, and says how images are compared, with each side's running digests
// digests are compared only when both sides are snapshots of a live cluster that recorded them, from Pods listed in full with export --full-list
func compareImagesBy(a, b *snapshotv1alpha1.Snapshot, back map[string]string, la, lb string) (ImageComparison, runningImages, runningImages) {
	var missing []string
	for _, sd := range []struct {
		s     *snapshotv1alpha1.Snapshot
		label string
	}{{a, la}, {b, lb}} {
		switch {
		// checking if its read from files, which hold no Pod status
		case sd.s.GetScope().GetMode() == "files":
			missing = append(missing, sd.label+" was read from files, which hold no running Pods")
		// checking if it recorded no running digests, its Pods were listed metadata-only, as by default, or it ran none
		case len(sd.s.GetInventory().GetRunningImages()) == 0:
			missing = append(missing, sd.label+" recorded no running digests (export --full-list records them)")
		}
	}
	if len(missing) > 0 {
		return ImageComparison{By: ImagesByReference, Why: strings.Join(missing, "; ")}, nil, nil
	}
	return ImageComparison{By: ImagesByDigest, Why: "both snapshots recorded the digests their Pods run, from status.containerStatuses[].imageID"},
		readRunning(a, nil), readRunning(b, back)
}

// digestFields takes a resource's key and both sides' running digests, and gives back a field for each container whose digests differ
// a container that runs on one side only, or a workload with no running Pods on a side, isnt compared, theres nothing running to compare it with
func digestFields(k Key, ra, rb runningImages) []Field {
	ca, cb := ra[k], rb[k]
	if ca == nil || cb == nil {
		return nil
	}
	var out []Field
	for _, c := range slices.Sorted(func(yield func(string) bool) {
		for c := range ca {
			if !yield(c) {
				return
			}
		}
	}) {
		da, db := ca[c], cb[c]
		// checking if the other side runs the container too and its digests differ
		if db == nil || slices.Equal(da, db) {
			continue
		}
		out = append(out, Field{Path: fmt.Sprintf("running image digest of container %s", c), A: strings.Join(da, ", "), B: strings.Join(db, ", ")})
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

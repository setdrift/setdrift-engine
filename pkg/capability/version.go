// checks the version gates of features.yaml's gaps, so a gap can be said only for the versions of its component it's about

package capability

import (
	"fmt"
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/internal/imageref"
)

// saidAt takes the source's version of the feature's component, empty when its unknown, and tells if the gap is said for it
// a version that doesnt read as one counts as unknown, so the gap is said as it was before it had a gate
func (g Gap) saidAt(version string) bool {
	v, ok := imageref.ParseVersion(version)
	if !ok {
		return true
	}
	// checking each gate the gap has, the table's own were checked when it was read, so they parse
	if below, ok := imageref.ParseVersion(g.SourceBelow); ok && compareVersions(v, below) >= 0 {
		return false
	}
	if atLeast, ok := imageref.ParseVersion(g.SourceAtLeast); ok && compareVersions(v, atLeast) < 0 {
		return false
	}
	return true
}

// checkGate gives back what's wrong with the gap's version gate, empty when nothing is
// each gate is a plain version, like 0.22, and with both the range they make has versions in it
func (g Gap) checkGate() string {
	var below, atLeast [3]int
	for _, f := range []struct {
		name, value string
		into        *[3]int
	}{{"sourceBelow", g.SourceBelow, &below}, {"sourceAtLeast", g.SourceAtLeast, &atLeast}} {
		if f.value == "" {
			continue
		}
		v, ok := imageref.ParseVersion(f.value)
		// checking if its written as a plain version, an image or a tag with more after it isnt one a contributor means
		if !ok || strings.ContainsAny(f.value, "/:@-+vV") {
			return fmt.Sprintf("a lost entry's %s is %q, which must be a version like 0.22", f.name, f.value)
		}
		*f.into = v
	}
	if g.SourceBelow != "" && g.SourceAtLeast != "" && compareVersions(atLeast, below) >= 0 {
		return fmt.Sprintf("a lost entry's sourceAtLeast %s must be below its sourceBelow %s", g.SourceAtLeast, g.SourceBelow)
	}
	return ""
}

// compareVersions gives back -1, 0 or 1 as a is below, the same as or above b
func compareVersions(a, b [3]int) int {
	return slices.Compare(a[:], b[:])
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// reads component versions, like v0.21.0 or registry.k8s.io/external-dns/external-dns:v0.22.0-rc.1, so a gap of features.yaml can be said only for the versions it's about

package capability

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"setdrift.io/setdrift-engine/internal/imageref"
)

// saidAt takes the source's version of the feature's component, empty when its unknown, and tells if the gap is said for it
// a version that doesnt read as one counts as unknown, so the gap is said as it was before it had a gate
func (g Gap) saidAt(version string) bool {
	v, ok := parseVersion(version)
	if !ok {
		return true
	}
	// checking each gate the gap has, the table's own were checked when it was read, so they parse
	if below, ok := parseVersion(g.SourceBelow); ok && compareVersions(v, below) >= 0 {
		return false
	}
	if atLeast, ok := parseVersion(g.SourceAtLeast); ok && compareVersions(v, atLeast) < 0 {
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
		v, ok := parseVersion(f.value)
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

// parseVersion takes a version, an image tag or a whole image and gives back its major, minor and patch, false when it doesnt read as a version
// a v before it is dropped, a missing patch is 0, and what comes after the numbers, like -rc.1 or -debian-12-r3, is left out
// so a pre-release counts as its release, v0.22.0-rc.1 as 0.22.0, a limit that holds when a release's changes are already in its candidates, as ExternalDNS's 0.22 ones are
// a tag without a minor, like latest or 20231201, isnt a version
func parseVersion(s string) ([3]int, bool) {
	var out [3]int
	s = strings.TrimSpace(s)
	// checking if its an image, if so its tag is the version, invoking imageref.Split, its defined in internal/imageref/imageref.go
	if strings.ContainsAny(s, "/:@") {
		_, s = imageref.Split(s)
	}
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	// the numbers end at a pre-release or build suffix
	core := s
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		core = s[:i]
	}
	parts := strings.Split(core, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		// checking if its a plain number, Atoi takes a sign, which a version doesnt have
		if err != nil || n < 0 || strings.ContainsAny(p, "+-") {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// compareVersions gives back -1, 0 or 1 as a is below, the same as or above b
func compareVersions(a, b [3]int) int {
	return slices.Compare(a[:], b[:])
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

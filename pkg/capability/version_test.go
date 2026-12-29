package capability

import (
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that a gated gap is said below, at and above its gate as it says, for an unknown version, and that a gap without a gate is said at every version
func TestGapsForVersion(t *testing.T) {
	e := Equivalent{Lost: []Gap{{What: "always"}, {What: "below", SourceBelow: "0.22"}, {What: "at least", SourceAtLeast: "0.22"}, {What: "between", SourceAtLeast: "0.20", SourceBelow: "0.22"}}}
	cases := []struct {
		version string
		want    []string
	}{
		{"v0.19.0", []string{"always", "below"}},
		{"v0.21.0", []string{"always", "below", "between"}},
		{"v0.22.0", []string{"always", "at least"}},
		{"v0.22.0-rc.1", []string{"always", "at least"}},
		{"0.23.1", []string{"always", "at least"}},
		{"registry.k8s.io/external-dns/external-dns:v0.21.0", []string{"always", "below", "between"}},
		{"", []string{"always", "below", "at least", "between"}},
		{"latest", []string{"always", "below", "at least", "between"}},
	}
	for _, c := range cases {
		if got := e.GapsFor(nil, c.version); !slices.Equal(got, c.want) {
			t.Errorf("version %q: gaps %q, want %q", c.version, got, c.want)
		}
	}
}

// check that the table's ExternalDNS --policy gap is gated below 0.22 on every target, and its annotation prefix gap isnt gated
func TestExternalDNSGates(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	f := m.Feature("external-dns")
	if f == nil {
		t.Fatal("no external-dns row")
	}
	for _, d := range []platform.Distribution{platform.EKS, platform.AKS, platform.GKE} {
		var policy, prefix int
		for _, g := range f.For(d).Lost {
			switch {
			case strings.Contains(g.What, "won't start without `--policy`"):
				policy++
				if g.SourceBelow != "0.22" || g.SourceAtLeast != "" {
					t.Errorf("%s: --policy gap gated %q to %q, want below 0.22", d, g.SourceAtLeast, g.SourceBelow)
				}
			case strings.Contains(g.What, "--annotation-prefix"):
				prefix++
				if g.SourceBelow != "" || g.SourceAtLeast != "" {
					t.Errorf("%s: annotation prefix gap is gated, the target's version is unknown", d)
				}
			}
		}
		if policy != 1 || prefix != 1 {
			t.Errorf("%s: %d --policy and %d prefix gaps, want one each", d, policy, prefix)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// pairs the mesh, monitoring, ingress, load balancing, GitOps, backup, DNS, registry, storage, policy, security and identity features of two clusters on different clouds, from the feature table, so a feature and its counterpart on the other cloud arent a difference
// a feature with no counterpart on the other side is a difference, counted when a snapshot always shows each of its counterparts, else shown and not counted

package diff

import (
	"regexp"
	"slices"
	"strconv"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// FeatureGap is a feature one side runs whose counterpart the other side doesnt show, from the feature table
type FeatureGap struct {
	// Side is the label of the side that runs it
	Side string `json:"side"`
	// Feature names it, as the cluster profile and the feature table do, like gke-managed-prometheus
	Feature string `json:"feature"`
	// Title is how its written for people, like Google Cloud Managed Service for Prometheus
	Title string `json:"title"`
	// Other is the label of the side without its counterpart
	Other string `json:"other"`
	// Platform is the other side's platform, like aks
	Platform string `json:"platform"`
	// Counterparts are the features that would stand for it there, by name, empty when the table names none
	Counterparts []string `json:"counterparts,omitempty"`
	// Equivalent is the other platform's managed feature in its place, empty when it has none
	Equivalent string `json:"equivalent,omitempty"`
	// Instead says what to run there when theres no equivalent
	Instead string `json:"instead,omitempty"`
	// Lost is what doesnt carry over to the equivalent, for the kinds the side has
	Lost []string `json:"lost,omitempty"`
	// Why says why its not counted, for a gap the snapshots cant confirm, empty for a counted one
	Why string `json:"why,omitempty"`
}

// featuresSince is the last release whose snapshots record no mesh, monitoring, ingress or load balancing features, a snapshot of it or before is left out of the pairing
var featuresSince = [3]int{0, 6, 1}

// release matches a semantic version, like v0.6.1, with an optional pre-release after a - and build metadata after a +
// git describe's v0.6.1-12-gabc1234 and make build's -dirty read as pre-releases, which come before the release they name
var release = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)

// pastTag matches the pre-release git describe adds to a build commits past its tag, like -12-gabc1234, with make build's -dirty after it
var pastTag = regexp.MustCompile(`^-([0-9]+)-g[0-9a-f]+(-dirty)?$`)

// pairing is what comparing the two sides' features gives back
type pairing struct {
	// the gaps the snapshots confirm, counted, and those they cant, shown and not counted
	gaps, unknown []FeatureGap
	// the feature names the profile's components line leaves out, every one of the table's, since the pairing says each one
	leaveOut map[string]bool
}

// compareFeatures takes both snapshots, their labels, the kinds each one has and whether the comparison left anything unread, and pairs the features of two clusters on different clouds
// its empty unless both platforms are known with confidence, differ, are clouds the table speaks for, and both snapshots record features
//
//revive:disable-next-line:argument-limit the two sides' snapshot, label and kinds, kept apart for the loop over both directions
func compareFeatures(m *capability.Map, a, b *snapshotv1alpha1.Snapshot, la, lb string, ka, kb map[string]bool, limited bool) pairing {
	var p pairing
	// checking if theres no feature table, if so nothing is paired
	if m == nil {
		return p
	}
	// invoking cloudOf for each side's platform, its defined below
	pa, pb := cloudOf(a), cloudOf(b)
	// checking if both are clouds the table speaks for and they differ, two clusters on one cloud name their features the same
	if pa == "" || pb == "" || pa == pb {
		return p
	}
	// invoking recordsFeatures for each side, a snapshot from before features were recorded would show every feature as missing, its defined below
	if !recordsFeatures(a) || !recordsFeatures(b) {
		return p
	}
	p.leaveOut = map[string]bool{}
	// invoking featureNames for the features each side runs, its defined below
	fa, fb := featureNames(m, a, p.leaveOut), featureNames(m, b, p.leaveOut)
	// going through both directions, each side's features against the other side's
	for _, d := range []struct {
		label, other string
		from, to     platform.Distribution
		has, there   []string
		kinds        map[string]bool
	}{{la, lb, pa, pb, fa, fb, ka}, {lb, la, pb, pa, fb, fa, kb}} {
		there := map[string]bool{}
		for _, n := range d.there {
			there[n] = true
		}
		for _, name := range d.has {
			f := m.Feature(name)
			// checking if the other side runs the same feature, like IRSA kept on AKS by keep-source, if so its no difference
			if there[name] {
				continue
			}
			// checking if its another platform's own feature, if so its not what moves, the won't work check speaks for its objects
			if f.Platform != capability.AnyPlatform && f.Platform != string(d.from) {
				continue
			}
			// invoking Counterparts for the rows that stand for it on the other side, its defined in pkg/capability/features.go
			cs := m.Counterparts(f, d.from, d.to)
			seen, always := false, len(cs) > 0
			var names []string
			// going through the counterparts, looking for one the other side runs
			for _, c := range cs {
				names = append(names, c.Name)
				seen = seen || there[c.Name]
				always = always && c.AlwaysSeen
			}
			// checking if the other side runs one, if so the two are a pair and no difference
			if seen {
				continue
			}
			g := FeatureGap{Side: d.label, Feature: f.Name, Title: f.Title, Other: d.other, Platform: string(d.to), Counterparts: names}
			// invoking For for its entry on the other platform, its defined in pkg/capability/features.go
			// diff doesnt gate gaps on a version, it passes none so every gap is said, since the other side has no counterpart whose version would settle it
			if e := f.For(d.to); e != nil {
				g.Equivalent, g.Instead, g.Lost = e.Equivalent, e.Instead, e.GapsFor(d.kinds, "")
			}
			// sorting the gap by whether the snapshots confirm it
			switch {
			case !always:
				g.Why = "a snapshot doesn't always show its counterpart, so it can't tell " + d.other + " doesn't run one"
				p.unknown = append(p.unknown, g)
			case limited:
				g.Why = "a side read only some of the cluster, so its counterpart may be in what wasn't read"
				p.unknown = append(p.unknown, g)
			default:
				p.gaps = append(p.gaps, g)
			}
		}
	}
	return p
}

// cloudOf gives back the cloud a snapshot's cluster runs on, known with confidence and one the feature table speaks for, empty when it isnt
func cloudOf(s *snapshotv1alpha1.Snapshot) platform.Distribution {
	// invoking platform.FromProto to read the classification, its defined in pkg/platform/probe.go
	cls := platform.FromProto(s.GetCluster().GetClassification())
	// checking if its known with confidence, a guess would pair the wrong features
	if !cls.Is(cls.Distribution) {
		return ""
	}
	switch cls.Distribution {
	case platform.EKS, platform.AKS, platform.GKE:
		return cls.Distribution
	}
	return ""
}

// recordsFeatures tells if a snapshot was taken by a version that records the features, any after featuresSince, a build past featuresSince's tag, or a build with no semantic version, like dev
// featuresSince itself, its pre-releases and builds past an earlier tag record none, semver puts v0.6.1-rc.1 before v0.6.1
// a build past featuresSince's tag, like v0.6.1-57-g1234abc, counts as recording them, since every main build since the release reports one
// the snapshot keeps only the version, so whether the build holds the commits that record the features cant be checked, and a build of a branch cut before them shows them as missing
func recordsFeatures(s *snapshotv1alpha1.Snapshot) bool {
	v := release.FindStringSubmatch(s.GetProducer().GetVersion())
	// checking if its not a semantic version, if so its a build that records them
	if v == nil {
		return true
	}
	// comparing major, minor and patch with featuresSince part by part, the same three with a pre-release come before featuresSince, so neither records them
	for i := range featuresSince {
		n, _ := strconv.Atoi(v[i+1])
		// checking if this part settles it
		if n != featuresSince[i] {
			return n > featuresSince[i]
		}
	}
	// checking if git describe says its a build past featuresSince's tag, if so it records them, git describe never adds build metadata
	if m := pastTag.FindStringSubmatch(v[4]); m != nil && v[5] == "" {
		n, _ := strconv.Atoi(m[1])
		return n > 0
	}
	return false
}

// featureNames gives back the features a snapshot's profile lists, by the table's names in the profile's order, and adds each to leaveOut
// its components first, then the rows its workload identities show, which the workload identity line keeps
func featureNames(m *capability.Map, s *snapshotv1alpha1.Snapshot, leaveOut map[string]bool) []string {
	var out []string
	// going through the profile's components, keeping those the table has a row for
	for _, c := range s.GetInventory().GetProfile().GetComponents() {
		// checking if the table has it and it wasnt kept already
		if m.Feature(c.GetName()) != nil && !slices.Contains(out, c.GetName()) {
			out = append(out, c.GetName())
			leaveOut[c.GetName()] = true
		}
	}
	// going through the profile's workload identities, keeping the rows they show, invoking IdentityFeature, its defined in pkg/capability/features.go
	for _, w := range s.GetInventory().GetProfile().GetWorkloadIdentity() {
		// checking if the table has a row for it and it wasnt kept already
		if f := m.IdentityFeature(w); f != nil && !slices.Contains(out, f.Name) {
			out = append(out, f.Name)
		}
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

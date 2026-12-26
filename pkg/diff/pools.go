// compares the node pools of two cluster profiles, the pools on each side and each pool's taints, labels and pod ranges
// a pool's labels are the ones people set, so theyre compared across clouds too, for pools of one name, and only when both snapshots read them
// across clouds the pod ranges differ by design and only the taints are compared, a pool named differently but with the same taints as one on the other side is paired with it
// across clouds a taint the capability map says marks spot or GPU nodes compares as what it marks, so AKS's spot taint matches GKE's
// and a pool whose nodes all carry a spot label is spot with or without the taint, since EKS labels its spot nodes and taints none
// whether a pool is spot is compared on one cloud too, so a node group moved from spot to on-demand shows, unless its spot varies as a Karpenter NodePool's does

package diff

import (
	"slices"
	"strings"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// comparePools takes two profiles and lists how their node pools differ, nothing when either side recorded none
// a snapshot from before node pools were read has none, and a cluster whose nodes have no pool label has none either
// meaning says what a taint marks on any platform, spot or gpu, nil when theres no capability map, its used for spot on one cloud and for all marks across clouds
func comparePools(a, b *snapshotv1alpha1.Profile, meaning func(string) string) []NodeChange {
	pa, pb := a.GetNodePools(), b.GetNodePools()
	// checking if either side recorded no pools, if so theyre not compared
	if len(pa) == 0 || len(pb) == 0 {
		return nil
	}
	cross := a.GetCloud().GetProvider() != b.GetCloud().GetProvider()
	// marked renders a pool's taints across clouds, each one a platform names as GPU standing as what it marks, and tells if the pool is spot and if thats known
	// a pool is spot by its label or by a taint a platform names as spot, the spot taint is left out of the taints so a pool spot by label alone matches
	// its known when the snapshot recorded the label or a taint says spot, a snapshot from before spot labels were read records none
	marked := func(p *snapshotv1alpha1.ProfileNodePool) (string, bool, bool) {
		spot, known := p.GetSpot(), p.Spot != nil
		var out []string
		// going through the taints, putting the ones a platform names in as what they mark
		for _, t := range p.GetTaints() {
			var m string
			// checking if theres a map, if so it says what the taint marks
			if meaning != nil {
				m = meaning(t)
			}
			// checking if it marks spot, if so its said by spot instead, a key can't start with =, so a GPU one matches no taint
			if m == "spot" {
				spot, known = true, true
				continue
			} else if m != "" {
				t = "=" + m
			}
			out = append(out, t)
		}
		return sorted(out), spot, known
	}
	// byLabel tells if a pool is spot by its label alone, no taint saying so
	byLabel := func(p *snapshotv1alpha1.ProfileNodePool) bool {
		_, spot, _ := marked(&snapshotv1alpha1.ProfileNodePool{Taints: p.GetTaints()})
		return p.GetSpot() && !spot
	}
	// taints renders a pool's taints for comparing, on one cloud as they are, across clouds as marked with spot as a mark of its own, for pairing
	taints := func(p *snapshotv1alpha1.ProfileNodePool) string {
		// checking if the clusters are on one cloud, if so the taints are compared as they are
		if !cross {
			return sorted(p.GetTaints())
		}
		t, spot, _ := marked(p)
		// checking if the pool is spot, if so its marked so only spot pools pair with each other
		if spot {
			t += "\n=spot"
		}
		return t
	}
	byA, byB := poolsByName(pa), poolsByName(pb)
	var out, pairs []NodeChange
	var paired []string
	// checking if the clusters are on two clouds, if so pools named differently are paired by their taints
	if cross {
		pairs = pairByTaints(byA, byB, taints)
		// going through the pairs, naming the ones a spot label paired and taking both pools out of the name comparison
		for i, p := range pairs {
			// checking if either pool is spot by its label alone, if so the label paired them, not the taints
			if byLabel(byA[p.A]) || byLabel(byB[p.B]) {
				pairs[i].What = "node pool paired by spot label"
			}
			paired = append(paired, p.A)
			delete(byB, p.B)
		}
	}
	var namesA, namesB []string
	// collecting side A's pool names, less the ones paired by taints
	for n := range byA {
		// checking if its paired, if so its left out
		if !slices.Contains(paired, n) {
			namesA = append(namesA, n)
		}
	}
	// collecting side B's pool names
	for n := range byB {
		namesB = append(namesB, n)
	}
	// invoking sorted to render each side's names, its defined in diff.go
	if x, y := sorted(namesA), sorted(namesB); x != y {
		out = append(out, NodeChange{What: "node pools", A: orDash(x), B: orDash(y)})
	}
	out = append(out, pairs...)
	slices.Sort(namesA)
	// going through the pools on both sides by name, comparing their taints and labels, and their pod ranges on one cloud
	for _, n := range namesA {
		p, q := byA[n], byB[n]
		// checking if side B has a pool by this name
		if q == nil {
			continue
		}
		ta, sa, ka := marked(p)
		tb, sb, kb := marked(q)
		// checking if both sides know whether the pool is spot and one is and the other isnt, on one cloud or two
		// on one cloud a pool whose spot varies, like a Karpenter NodePool, isnt compared, as its nodes change kind with no change to the pool
		if ka && kb && sa != sb && (cross || !p.GetSpotVaries() && !q.GetSpotVaries()) {
			out = append(out, NodeChange{What: "node pool " + n + " spot", A: yesNo(sa), B: yesNo(sb)})
		}
		// checking if the pools taints differ, on one cloud as they are, across clouds less what the spot row says, if so theyre shown as they are
		if !cross && taints(p) != taints(q) || cross && ta != tb {
			out = append(out, NodeChange{What: "node pool " + n + " taints", A: orDash(sorted(p.GetTaints())), B: orDash(sorted(q.GetTaints()))})
		}
		// checking if both sides read the pools labels and theyre not the same, on one cloud or two, as the platform's own are left out and the ones people set carry over
		if x, y := sorted(p.GetLabels()), sorted(q.GetLabels()); p.GetLabelsRead() && q.GetLabelsRead() && x != y {
			out = append(out, NodeChange{What: "node pool " + n + " labels", A: orDash(x), B: orDash(y)})
		}
		// checking if the clusters are on one cloud and the pools pod ranges differ
		if x, y := sorted(p.GetPodCidrs()), sorted(q.GetPodCidrs()); !cross && x != y {
			out = append(out, NodeChange{What: "node pool " + n + " pod ranges", A: orDash(x), B: orDash(y)})
		}
	}
	return out
}

// yesNo says a bool as yes or no
func yesNo(b bool) string {
	// checking if its true
	if b {
		return "yes"
	}
	return "no"
}

// poolsByName keys a profile's node pools by name
func poolsByName(ps []*snapshotv1alpha1.ProfileNodePool) map[string]*snapshotv1alpha1.ProfileNodePool {
	m := make(map[string]*snapshotv1alpha1.ProfileNodePool, len(ps))
	// going through the pools, keying each by its name
	for _, p := range ps {
		m[p.GetName()] = p
	}
	return m
}

// pairByTaints takes two sides' pools by name and how to render a pool's taints, and pairs the ones whose name isnt on the other side by their taints, one row per pair
// a pair is made only when exactly one such pool on each side has the taints, so two untainted pools on each side stay unpaired rather than paired by guess
func pairByTaints(a, b map[string]*snapshotv1alpha1.ProfileNodePool, taints func(*snapshotv1alpha1.ProfileNodePool) string) []NodeChange {
	// unmatched lists one side's pools by their taints, the ones whose name the other side lacks
	unmatched := func(m, other map[string]*snapshotv1alpha1.ProfileNodePool) map[string][]string {
		out := map[string][]string{}
		// going through the pools, keying the ones the other side lacks by their taints
		for n, p := range m {
			// checking if the other side has a pool by this name, if so its paired by name
			if other[n] == nil {
				t := taints(p)
				out[t] = append(out[t], n)
			}
		}
		return out
	}
	ua, ub := unmatched(a, b), unmatched(b, a)
	var out []NodeChange
	// going through side A's taint sets, pairing the ones held by one pool on each side
	for t, na := range ua {
		// checking if one pool on each side holds these taints
		if nb := ub[t]; len(na) == 1 && len(nb) == 1 {
			out = append(out, NodeChange{What: "node pool paired by taints", A: na[0], B: nb[0]})
		}
	}
	slices.SortFunc(out, func(x, y NodeChange) int { return strings.Compare(x.A, y.A) })
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

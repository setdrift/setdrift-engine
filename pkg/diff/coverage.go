// what each side's read scope says it listed, was refused or left out on purpose, so a lost permission or a -n read isnt taken for deleted resources

package diff

import (
	"fmt"
	"sort"
	"strings"

	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// Type is a resource type, its API group and kind
type Type struct {
	// the API group, empty for the core group
	Group string `json:"group,omitempty"`
	// the kind, like ClusterRole
	Kind string `json:"kind"`
}

// LostAccess is a type the earlier side listed and the later side was refused, so its resources werent compared rather than shown as deleted
type LostAccess struct {
	// Side is the label of the side that was refused, the later one
	Side string `json:"side"`
	// Listed is the label of the side that listed it, the earlier one
	Listed string `json:"listed"`
	// the type refused
	Type Type `json:"type"`
	// Namespace is the namespace that refused it, by the first snapshot's name, empty when it was refused in all
	Namespace string `json:"namespace,omitempty"`
	// Objects counts the resources of the type the earlier side had there, left out of the comparison
	Objects int `json:"objects"`
}

// maxNotCompared is how many types the not compared note names before it counts the rest
const maxNotCompared = 10

// lostAccess takes both snapshots and gives back the types the later one was refused that the earlier one listed, by capture time, the second side counting as later when the times dont tell
// a snapshot from before types were recorded as listed gives none, so it compares as before
func lostAccess(a, b *snapshotv1alpha1.Snapshot, back map[string]string, la, lb string) []LostAccess {
	early, late, le, ll, lateIsB := a, b, la, lb, true
	// checking if the first snapshot was taken after the second, if so its the later one
	if ta, tb := a.GetCapturedAt(), b.GetCapturedAt(); ta != nil && tb != nil && ta.AsTime().After(tb.AsTime()) {
		early, late, le, ll, lateIsB = b, a, lb, la, false
	}
	es := early.GetScope()
	listed := map[Type]bool{}
	// recording each type the earlier side listed
	for _, t := range es.GetListed() {
		listed[Type{t.GetGroup(), t.GetKind()}] = true
	}
	// checking if the earlier side recorded no listed type, an older snapshot, if so theres no lost access to tell
	if len(listed) == 0 {
		return nil
	}
	// name gives an unread entry's namespace by the first snapshot's name, mapped when its from the second side
	name := func(u *snapshotv1alpha1.Unread, fromB bool) string {
		// checking if its the second side's and the namespace is mapped
		if from, ok := back[u.GetNamespace()]; fromB && ok {
			return from
		}
		return u.GetNamespace()
	}
	// unreadEarly tells if the earlier side couldnt list the type in ns either, or ns at all
	unreadEarly := func(t Type, ns string) bool {
		// going through what the earlier side couldnt list
		for _, u := range es.GetUnread() {
			n := name(u, !lateIsB)
			// checking if it covers the type there, the type everywhere, or the whole namespace
			if (u.GetGroup() == t.Group && u.GetKind() == t.Kind && (n == "" || n == ns)) || (ns != "" && n == ns && u.GetKind() == snapshot.UnreadAllKinds) {
				return true
			}
		}
		return false
	}
	// invoking readNamespaces to tell which namespaces the earlier side read, nil for all, its defined in diff.go
	// the earlier side's namespaces go through the map only when its the second side
	var eback map[string]string
	if !lateIsB {
		eback = back
	}
	read := readNamespaces(es, eback)
	var out []LostAccess
	// going through what the later side couldnt list, keeping the refusals of types the earlier side listed
	for _, u := range late.GetScope().GetUnread() {
		t := Type{u.GetGroup(), u.GetKind()}
		ns := name(u, lateIsB)
		// checking if it was refused, listed before, and read there before
		if u.GetReason() != snapshotv1alpha1.UnreadReason_UNREAD_REASON_FORBIDDEN || !listed[t] || unreadEarly(t, ns) || (ns != "" && read != nil && !read[ns]) {
			continue
		}
		out = append(out, LostAccess{Side: ll, Listed: le, Type: t, Namespace: ns})
	}
	sort.Slice(out, func(i, j int) bool {
		x, y := out[i], out[j]
		// sorting by kind, then group, then namespace
		if x.Type.Kind != y.Type.Kind {
			return x.Type.Kind < y.Type.Kind
		}
		if x.Type.Group != y.Type.Group {
			return x.Type.Group < y.Type.Group
		}
		return x.Namespace < y.Namespace
	})
	return out
}

// countLost takes the lost access list and a resource left out, and counts the resource in the entry covering it, telling if one does
func countLost(lost []LostAccess, k Key) bool {
	// going through each lost access, by index so its count is kept
	for i := range lost {
		l := &lost[i]
		// checking if it covers this resource's type, everywhere or in its namespace
		if l.Type.Group == k.Group && l.Type.Kind == k.Kind && (l.Namespace == "" || l.Namespace == k.Namespace) {
			l.Objects++
			return true
		}
	}
	return false
}

// pruneSkipped takes both read scopes and both sides' entries and deletes from as and bs the cluster-scoped resources of a type either side skipped for reading only some namespaces
// it gives back those types and a note naming them, empty when neither side skipped one, as in a snapshot from before skipped types were recorded
func pruneSkipped(sa, sb *snapshotv1alpha1.ReadScope, la, lb string, as, bs map[Key]entry) ([]Type, string) {
	types := map[Type]bool{}
	// the reason each side that skipped some gives, like read with -n
	var why []string
	var labels []string
	// going through both sides, recording what each skipped as cluster-scoped
	for _, side := range []struct {
		label string
		sc    *snapshotv1alpha1.ReadScope
	}{{la, sa}, {lb, sb}} {
		some := false
		// going through what this side skipped on purpose
		for _, s := range side.sc.GetSkipped() {
			// checking if it was skipped as cluster-scoped
			if s.GetReason() == snapshotv1alpha1.SkipReason_SKIP_REASON_CLUSTER_SCOPED {
				types[Type{s.GetGroup(), s.GetKind()}] = true
				some = true
			}
		}
		// checking if this side skipped some, if so its why goes in the note
		if some {
			w := "read only some namespaces"
			// checking if it was -n, if so the note says so
			if side.sc.GetMode() == snapshot.ScopeNamespaces {
				w = "read with -n"
			}
			why = append(why, w)
			labels = append(labels, side.label)
		}
	}
	// checking if neither side skipped a cluster-scoped type, if so theres nothing to leave out
	if len(types) == 0 {
		return nil, ""
	}
	// deleting from both sides the cluster-scoped resources of the skipped types
	for _, m := range []map[Key]entry{as, bs} {
		// going through each resource of this side
		for k := range m {
			// checking if its cluster-scoped and of a skipped type
			if k.Namespace == "" && types[Type{k.Group, k.Kind}] {
				delete(m, k)
			}
		}
	}
	out := make([]Type, 0, len(types))
	// listing the skipped types
	for t := range types {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		// sorting by kind, then group
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Group < out[j].Group
	})
	var kinds []string
	// naming the first few kinds, counting the rest
	for i, t := range out {
		// checking if the note named enough, if so the rest are counted
		if i == maxNotCompared {
			kinds = append(kinds, fmt.Sprintf("and %d more", len(out)-i))
			break
		}
		kinds = append(kinds, t.Kind)
	}
	// saying why, the reason alone when both sides give the same one, otherwise each side with its own
	var each []string
	// pairing each side's label with its reason
	for i := range why {
		each = append(each, labels[i]+" "+why[i])
	}
	reason := strings.Join(each, " and ")
	// checking if both sides give the same reason, if so its said once
	if len(why) == 2 && why[0] == why[1] {
		reason = "both " + why[0]
	}
	return out, "not compared: " + strings.Join(kinds, ", ") + ", " + reason
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

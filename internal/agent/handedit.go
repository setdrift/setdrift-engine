// tells when someone other than an object's GitOps tool or the cluster writes to it, a hand edit, from the field managers the watch keeps for GitOps-owned objects

package agent

import (
	"crypto/sha256"
	"log/slog"
	"sync"
	"sync/atomic"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/cache"

	"setdrift.io/setdrift-engine/pkg/provenance"
)

// digestLen is how many bytes of the SHA-256 of an entry's fieldsV1 the cache keeps, enough to tell a manager's field set changed
const digestLen = 8

// DefaultChangeCaptureMaxObjects is how many GitOps-owned objects change capture tracks unless --change-capture-max-objects says otherwise
const DefaultChangeCaptureMaxObjects = 100000

// Detector keeps which GitOps-owned objects are tracked and finds the hand edits among their updates, the Watcher calls it
// it only logs and counts for now, it never reads an object's values and sends nothing
type Detector struct {
	// the most objects it tracks, past it an object isnt tracked and untracked counts it
	MaxObjects int
	// the custom Argo CD instance label, when argocd-cm sets one, empty reads the tracking id and the Flux labels only
	ArgoInstanceLabel string
	Log               *slog.Logger

	mu sync.Mutex
	// the objects whose managedFields summary the cache keeps
	tracked map[types.UID]struct{}
	// whether the cap was reached and logged, so its logged once
	capped bool
	// the hand edits found since the agent started
	handEdits atomic.Uint64
	// the times a GitOps-owned object went untracked since the agent started, because the cap was reached
	untracked atomic.Uint64
}

// DetectorStats is what the Detector reports on /metrics
type DetectorStats struct {
	// the objects tracked now
	Tracked int
	// the hand edits found since the agent started
	HandEdits uint64
	// the times a GitOps-owned object went untracked because the cap was reached
	Untracked uint64
}

// Stats gives back the Detector's counts now
func (d *Detector) Stats() DetectorStats {
	d.mu.Lock()
	n := len(d.tracked)
	d.mu.Unlock()
	return DetectorStats{Tracked: n, HandEdits: d.handEdits.Load(), Untracked: d.untracked.Load()}
}

// keep takes an object's group, kind and metadata on its way into the cache and tells if its managedFields summary is kept
// it is for an object a GitOps tool owns, while the cap allows, every other object is stripped as the watch always did
func (d *Detector) keep(group, kind string, m *metav1.PartialObjectMetadata) bool {
	// invoking GitOpsOwner and checking if a GitOps tool owns the object, its defined in pkg/provenance/owner.go
	if _, ok := provenance.GitOpsOwner(group, kind, m, d.ArgoInstanceLabel); !ok {
		// invoking release in case it was tracked before its markers were removed, its defined below
		d.release(m.UID)
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.tracked == nil {
		d.tracked = map[types.UID]struct{}{}
	}
	// checking if its tracked already, if so it stays tracked
	if _, ok := d.tracked[m.UID]; ok {
		return true
	}
	// checking if the cap is reached, if so the object isnt tracked and thats counted
	if len(d.tracked) >= d.MaxObjects {
		d.untracked.Add(1)
		// checking if its the first time, if so its logged once
		if !d.capped && d.Log != nil {
			d.Log.Warn("change capture is tracking its most objects, more GitOps-owned objects are not tracked", "max", d.MaxObjects)
		}
		d.capped = true
		return false
	}
	d.tracked[m.UID] = struct{}{}
	return true
}

// release takes an object's UID and stops tracking it, its been deleted or lost its GitOps owner
func (d *Detector) release(uid types.UID) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.tracked, uid)
}

// deleted takes an object the informer deleted, or its last known state, and stops tracking it
func (d *Detector) deleted(obj any) {
	// invoking metaOf to unwrap the object, its defined below
	if m := metaOf(obj); m != nil {
		d.release(m.UID)
	}
}

// summarize takes managedFields and makes each entry a compact summary in place, its manager, operation, subresource and time, and a digest of its fields
// the digest stands in fieldsV1, so the cache never holds the field paths themselves
func summarize(entries []metav1.ManagedFieldsEntry) []metav1.ManagedFieldsEntry {
	out := make([]metav1.ManagedFieldsEntry, len(entries))
	// going over each entry to keep its summary
	for i, e := range entries {
		var sum [sha256.Size]byte
		// checking if the entry has fields, if so theyre digested
		if e.FieldsV1 != nil {
			sum = sha256.Sum256(e.FieldsV1.GetRawBytes())
		}
		out[i] = metav1.ManagedFieldsEntry{Manager: e.Manager, Operation: e.Operation, Subresource: e.Subresource, Time: e.Time,
			FieldsV1: metav1.NewFieldsV1(string(sum[:digestLen]))}
	}
	return out
}

// update takes an object's group, kind and metadata before and after an update and logs and counts each hand edit in it
// a hand edit is a managedFields entry that is new or newly written, by a manager that isnt the GitOps tool, Kubernetes or the cloud's own, and not on the status subresource
func (d *Detector) update(group, kind string, old, cur any) {
	o, n := metaOf(old), metaOf(cur)
	// checking if both sides have a kept summary, an object tracked only from this update on has no baseline yet
	if o == nil || n == nil || len(o.ManagedFields) == 0 || len(n.ManagedFields) == 0 {
		return
	}
	// invoking GitOpsOwner to find who owns the object now, its defined in pkg/provenance/owner.go
	owner, ok := provenance.GitOpsOwner(group, kind, n, d.ArgoInstanceLabel)
	if !ok {
		return
	}
	// invoking writes to find the entries this update wrote or changed, its defined below
	changed, others := writes(o.ManagedFields, n.ManagedFields, owner)
	// going over each changed entry of a foreign manager
	for _, e := range changed {
		// checking if only its field set changed in the same second while the owner or the cluster also wrote, if so the owner took fields back, which isnt an edit
		if e.sameTime && others {
			continue
		}
		d.handEdits.Add(1)
		if d.Log != nil {
			at := ""
			// checking if the entry has a time, if so its logged
			if e.Time != nil {
				at = e.Time.UTC().Format("2006-01-02T15:04:05Z")
			}
			// invoking shown on each value a client chose, so one holding a credential isnt logged, its defined in agent.go
			d.Log.Info("hand edit", "group", shown(group), "kind", shown(kind), "namespace", shown(n.Namespace), "name", shown(n.Name),
				"manager", shown(e.Manager), "operation", string(e.Operation), "subresource", shown(e.Subresource),
				"owner", shown(owner.Tool), "app", shown(owner.App), "at", at)
		}
	}
}

// write is a managedFields entry this update wrote or changed
type write struct {
	metav1.ManagedFieldsEntry
	// sameTime is true when the entry existed with the same time and only its fields changed
	sameTime bool
}

// writes takes the summaries before and after an update and the owner, and gives back the foreign entries the update wrote or changed
// and whether the owner or the cluster changed an entry in the same update
func writes(before, after []metav1.ManagedFieldsEntry, owner provenance.Owner) ([]write, bool) {
	var changed []write
	others := false
	// going over each entry after the update
	for _, e := range after {
		// invoking find to look for the same manager's entry before, its defined below
		prev, found := find(before, e)
		newTime := !found || !timeEqual(prev.Time, e.Time)
		// checking if the entry is unchanged, if so this update didnt write it
		if !newTime && digestEqual(prev, e) {
			continue
		}
		// checking if its a status write, or the owner's or the cluster's, IsSystemManager is defined in pkg/provenance/owner.go
		if e.Subresource == "status" || owner.IsOwnerManager(e.Manager) || provenance.IsSystemManager(e.Manager) {
			others = true
			continue
		}
		changed = append(changed, write{ManagedFieldsEntry: e, sameTime: !newTime})
	}
	return changed, others
}

// find takes entries and one entry and gives back the entry with the same manager, operation and subresource
func find(entries []metav1.ManagedFieldsEntry, e metav1.ManagedFieldsEntry) (metav1.ManagedFieldsEntry, bool) {
	// going over each entry to compare its key
	for _, p := range entries {
		// checking if its the same manager, operation and subresource
		if p.Manager == e.Manager && p.Operation == e.Operation && p.Subresource == e.Subresource {
			return p, true
		}
	}
	return metav1.ManagedFieldsEntry{}, false
}

// timeEqual tells if two entry times are the same, both missing counts as the same
func timeEqual(a, b *metav1.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(b)
}

// digestEqual tells if two summaries carry the same fields digest
func digestEqual(a, b metav1.ManagedFieldsEntry) bool {
	if a.FieldsV1 == nil || b.FieldsV1 == nil {
		return a.FieldsV1 == b.FieldsV1
	}
	return a.FieldsV1.Equal(*b.FieldsV1)
}

// metaOf takes an informer object, or a deleted one's last known state, and gives back its metadata, or nil
func metaOf(obj any) *metav1.PartialObjectMetadata {
	// checking if its a deletion the informer missed, if so its last known state is used
	if d, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		obj = d.Obj
	}
	m, _ := obj.(*metav1.PartialObjectMetadata)
	return m
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// holds back a change to a platform's object until it has lasted, so a change the platform is about to put back, captured only because of when the snapshot ran, is never stored as configuration or exported

package provenance

import (
	"fmt"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"

	"setdrift.io/setdrift-engine/internal/kube"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// EditWindow is how long a change to a platform's object must have lasted before its kept as configuration, measured from its field manager's write time to the capture
// its the longest documented interval at which a platform puts its objects back, rounded up, the conservative default where none is documented:
// the add-on manager checks every minute (ADDON_CHECK_INTERVAL_SEC, https://github.com/kubernetes/kubernetes/blob/master/cluster/addons/addon-manager/kube-addons.sh),
// Azure Policy's add-on syncs its assignments every 15 minutes (https://learn.microsoft.com/azure/governance/policy/concepts/policy-for-kubernetes),
// EKS add-ons put fields back only when the add-on is updated, never on a timer (https://docs.aws.amazon.com/eks/latest/userguide/kubernetes-field-management.html),
// Eno and AKS's own Flux document no interval, so they get the default
const EditWindow = time.Hour

// the codes of the findings on a change that isnt kept yet
const (
	// PlatformEditRecent is on a platform's object changed less than EditWindow before the capture, it stays the platform's until a later capture shows the change lasted
	PlatformEditRecent = "PLATFORM_EDIT_RECENT"
	// PlatformEditConflict is on a platform's object the platform and someone else both wrote within EditWindow, the second after the first, like a job re-applying a change the platform puts back
	PlatformEditConflict = "PLATFORM_EDIT_CONFLICT"
)

// holdRecentEdit takes o, its provenance, and the API server's time at the capture, and keeps only the changes to a platform's object that have lasted
// managedFields keep one write time per field manager, so each who changed it is judged on its own write, and a recent touch by one doesnt hold back another's older change
// once the platform puts a change back, its manager owns the fields again, so createdBy no longer finds the change and theres nothing to hold back
// a change to fields a platform's server-side apply still owns, like Eno's on AKS's coredns, is put back on its next apply whatever its age, so it doesnt count and leaves no finding
// before a revert, a write younger than EditWindow isnt kept yet, a later capture at least EditWindow after it, still showing the same write, keeps it, a write made again starts the wait over
// when the platform wrote the object within EditWindow after creating it, and a change came after, the two are fighting over it, a conflict rather than a change that lasts
// a write whose time isnt known is held back too, what isnt known is asked about, never exported
// the changes that lasted are kept, and the fields of the ones held back are pruned with the platform's, when the object is exported as its change
// an object exported whole cant be split, so a change held back holds the whole object, and with no change left its the platform's again
// with no time, as in Classify, nothing is held back
func holdRecentEdit(o *resource.Object, p *snapshotv1alpha1.Provenance, now time.Time) *snapshotv1alpha1.Provenance {
	e := o.Edit
	// checking if its no platform's object someone changed, or theres no time, if so its left as it is
	if e == nil || now.IsZero() {
		return p
	}
	ws := writes(o)
	var platformWrote time.Time
	applied := fieldpath.NewSet()
	// going over the writes of the platform and the cluster, invoking writes, its defined in provenance.go, it leaves out Kubernetes' own components, status writes and finalizer writes
	for _, m := range ws {
		if slices.Contains(e.Changers, m.Manager) {
			continue
		}
		// checking if its a write of the content, invoking writesContent, its defined in provenance.go, if so the newest of those counts
		if m.Time != nil && writesContent(m) && m.Time.After(platformWrote) {
			platformWrote = m.Time.Time
		}
		// checking if its a server-side apply, if so the fields it owns are the ones it applies again, invoking kube.FieldSet, its defined in internal/kube/kube.go
		if m.Operation == metav1.ManagedFieldsOperationApply {
			if fs, err := kube.FieldSet(*m); err == nil && fs != nil {
				applied = applied.Union(fs)
			}
		}
	}
	created := o.GetCreationTimestamp().Time
	// rewrote tells if the platform wrote the object again within the window, after creating it
	rewrote := !platformWrote.IsZero() && !created.IsZero() && platformWrote.Sub(created) > time.Second && now.Sub(platformWrote) < EditWindow
	var kept, reconciled, recent, conflict []string
	var newest time.Time
	untimed := false
	// going over who changed it, judging each on its own writes
	for _, c := range e.Changers {
		var last time.Time
		owned := fieldpath.NewSet()
		noTime, readable := false, true
		for _, m := range ws {
			if m.Manager != c {
				continue
			}
			if m.Time == nil {
				noTime = true
			} else if m.Time.After(last) {
				last = m.Time.Time
			}
			fs, err := kube.FieldSet(*m)
			if err != nil || fs == nil {
				readable = false
				continue
			}
			owned = owned.Union(fs)
		}
		switch {
		case readable && !owned.Empty() && owned.Difference(applied).Empty():
			// every field it changed is one the platform's apply owns too, so the next apply puts it back
			reconciled = append(reconciled, c)
		case noTime:
			untimed = true
			recent = append(recent, c)
		case rewrote && last.After(platformWrote):
			conflict = append(conflict, c)
		case now.Sub(last) < EditWindow:
			recent = append(recent, c)
			if last.After(newest) {
				newest = last
			}
		default:
			kept = append(kept, c)
		}
	}
	held := append(slices.Clone(recent), conflict...)
	// checking if every change lasted, if so its kept as it is
	if len(kept) == len(e.Changers) {
		return p
	}
	var findings []*snapshotv1alpha1.Finding
	// checking if any change is fought over, if so a finding says so, invoking resource.NewFinding, its defined in pkg/resource/resource.go
	if len(conflict) > 0 {
		f := resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, PlatformEditConflict,
			"was written by the platform %s ago, after it created it, and changed by %s after that; something keeps changing what the platform puts back, so the change isn't kept. "+
				"Make it through the platform's own settings, or stop what re-applies it", age(now.Sub(platformWrote)), strings.Join(conflict, ", "))
		f.Names = conflict
		findings = append(findings, f)
	}
	// checking if any change is too recent, if so a finding says when it can be kept
	if len(recent) > 0 {
		var f *snapshotv1alpha1.Finding
		if untimed {
			f = resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, PlatformEditRecent,
				"was changed by %s at a time the cluster didn't record, so the change isn't kept: it can't be told from one the platform puts back. "+
					"Keep it by making it again and exporting %s later, or leave it out", strings.Join(recent, ", "), age(EditWindow))
		} else {
			f = resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, PlatformEditRecent,
				"was changed by %s %s ago, less than the %s a platform can take to put a change back, so the change isn't kept yet. "+
					"To keep it, export again after %s, when it has lasted; to leave it out, do nothing",
				strings.Join(recent, ", "), age(now.Sub(newest)), age(EditWindow), lastsAt(newest))
		}
		f.Names = recent
		findings = append(findings, f)
	}
	// checking if some changes lasted and the object is exported as its change, if so those are kept and the fields of the rest are pruned with the platform's
	if len(kept) > 0 && o.PlatformManagers != nil {
		for _, m := range append(held, reconciled...) {
			o.PlatformManagers[m] = true
		}
		o.Edit = &resource.PlatformEdit{Platform: e.Platform, Changers: kept}
		o.Findings = append(o.Findings, findings...)
		return p
	}
	// no change is kept, so the finding that said it was exported goes, and normalize keeps the object whole as the platform's
	o.Findings = slices.DeleteFunc(o.Findings, func(f *snapshotv1alpha1.Finding) bool { return f.GetCode() == "PLATFORM_OBJECT_CHANGED" })
	o.Edit, o.PlatformManagers = nil, nil
	o.Findings = append(o.Findings, findings...)
	ev := map[string]string{}
	// checking if a change was held back, if so the evidence names who made it
	if len(held) > 0 {
		ev["changedBy"] = strings.Join(held, ", ")
	}
	return &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: e.Platform, Evidence: ev}
}

// lastsAt takes a write time and words when it will have lasted EditWindow, to the minute and rounded up, so an export at that time keeps it
func lastsAt(t time.Time) string {
	at := t.Add(EditWindow)
	// checking if its past a whole minute, if so the next minute is named
	if r := at.Truncate(time.Minute); r.Before(at) {
		at = r.Add(time.Minute)
	}
	return at.UTC().Format("2006-01-02 15:04 UTC")
}

// captureNow takes the API server's time, when the capture read it, the capture's own time, and the objects, and gives back the time ages are measured to
// its the server's clock, from its responses' Date header, and the newest managedFields write if thats later, the server wrote it, so it had that time
// the capture's own clock, which can be off from the server's, stands in only when no server was read, like for a directory of manifests, and never earlier than the newest write
// with neither time its zero, and nothing is held back
func captureNow(server, capture time.Time, objs []*resource.Object) time.Time {
	now := server
	// checking if no server time was read, if so the capture's own clock stands in
	if now.IsZero() {
		now = capture
	}
	if now.IsZero() {
		return now
	}
	for _, o := range objs {
		for _, m := range o.GetManagedFields() {
			if m.Time != nil && m.Time.After(now) {
				now = m.Time.Time
			}
		}
	}
	return now
}

// EditWindowWords gives back EditWindow in words, like 1 hour, for the notes that name it
func EditWindowWords() string { return age(EditWindow) }

// age takes a duration and words it, rounded down to the minute, like 12 minutes or 1 hour
func age(d time.Duration) string {
	m := int(d / time.Minute)
	switch {
	case m < 1:
		return "under a minute"
	case m == 1:
		return "1 minute"
	case m < 60:
		return fmt.Sprintf("%d minutes", m)
	case m == 60:
		return "1 hour"
	case m%60 == 0:
		return fmt.Sprintf("%d hours", m/60)
	}
	return fmt.Sprintf("%dh%02dm", m/60, m%60)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

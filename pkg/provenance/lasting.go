// holds back a change to a platform's object until it has lasted, so a change the platform is about to put back, captured only because of when the snapshot ran, is never stored as configuration or exported

package provenance

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"
	"sigs.k8s.io/structured-merge-diff/v7/typed"

	"setdrift.io/setdrift-engine/internal/kube"
	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// EditWindow is how long a change to a platform's object must have lasted before its kept as configuration, measured from its field manager's write time to the capture
// its the longest documented interval at which a platform puts its objects back, rounded up, the conservative default where none is documented:
// the add-on manager checks every minute (ADDON_CHECK_INTERVAL_SEC, https://github.com/kubernetes/kubernetes/blob/master/cluster/addons/addon-manager/kube-addons.sh),
// Azure Policy's add-on syncs its assignments every 15 minutes (https://learn.microsoft.com/azure/governance/policy/concepts/policy-for-kubernetes),
// EKS add-ons put fields back only when the add-on is updated, never on a timer (https://docs.aws.amazon.com/eks/latest/userguide/kubernetes-field-management.html),
// AKS's own Flux documents no interval, so it gets the default, Eno reconciles a resource when its expected state changes or the reconciler restarts, and on eno.azure.io/reconcile-interval when set
// (https://github.com/Azure/eno/blob/main/docs/reconciliation/reconciliation.md), but it removes its eno.azure.io/ annotations from what it applies (pruneMetadata, internal/resource/resource.go),
// so the interval isnt on the object read, and a field taken from Eno's apply is asked about, see forcedApplyEdit in provenance.go
const EditWindow = time.Hour

// the codes of the findings on a change that isnt kept yet
const (
	// PlatformEditRecent is on a platform's object changed less than EditWindow before the capture, it stays the platform's until a later capture shows the change lasted
	// on an object that cant be split by writer and also has a change that lasted, its exported whole, and the finding names every writer and says so
	PlatformEditRecent = "PLATFORM_EDIT_RECENT"
	// PlatformEditConflict is on a platform's object the platform and someone else both wrote within EditWindow, the second after the first, like a job re-applying a change the platform puts back
	PlatformEditConflict = "PLATFORM_EDIT_CONFLICT"
	// PlatformEditUnknown is on a platform's object with a change the managedFields cant tell from the platform's own write, like an Eno-applied field a person edited, which Eno may or may not apply again
	PlatformEditUnknown = "PLATFORM_EDIT_UNKNOWN"
)

// holdRecentEdit takes o, its provenance, the API server's time at the capture and whether it was read from a cluster, and keeps only the changes to a platform's object that have lasted
// managedFields keep one write time per field manager, so each who changed it is judged on its own write, and a recent touch by one doesnt hold back another's older change
// once the platform puts a change back, its manager owns the fields again, so createdBy no longer finds the change and theres nothing to hold back
// a change to fields a platform's server-side apply still owns, like Eno's on AKS's coredns, is put back on its next apply whatever its age, so it doesnt count and leaves no finding
// a change the rule that found it couldnt tell from the platform's own, its PlatformEdit.Unknown, is held back whatever its age, the rule adds the finding that says why
// before a revert, a write younger than EditWindow isnt kept yet, a later capture at least EditWindow after it, still showing the same write, keeps it, a write made again starts the wait over
// when the platform wrote the object within EditWindow after creating it, and a change came after, the two are fighting over it, a conflict rather than a change that lasts
// a write whose time isnt known, or any write on a capture whose server time wasnt read, is held back too, what isnt known is asked about, never exported
// the changes that lasted are kept, and the fields of the ones held back are pruned with the platform's, when the object is exported as its change
// an object exported whole cant be split, so when some changes lasted its exported whole with the newer ones too, and the finding names every writer, otherwise its the platform's again
// with no time and no cluster, as in Classify, only the unknown changes are held back
func holdRecentEdit(o *resource.Object, p *snapshotv1alpha1.Provenance, now time.Time, live bool) *snapshotv1alpha1.Provenance {
	e := o.Edit
	// checking if its no platform's object someone changed, if so its left as it is
	if e == nil {
		return p
	}
	// checking if a platform rule found no managedFields, if so its the platform's, and on a live capture, where the API server always records them, someone cleared them, so its asked about
	if e.Cleared {
		o.Edit = nil
		if live && p.GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM {
			o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, PlatformEditUnknown,
				"is %s's, but has no managedFields, so who changed it since it was created isn't known and none of it is exported. "+
					"If you changed it, set the change by hand in the new cluster", distName(platform.Distribution(e.Platform)))
		}
		return p
	}
	// timed tells if ages can be judged, unclocked if the capture was read from a cluster whose time wasnt read, so none can
	timed, unclocked := !now.IsZero(), now.IsZero() && live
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
	// invoking manifestFields for the fields of an add-on manager's Reconcile object its manifest names, which the add-on manager puts back, its defined below
	manifest, nodes := manifestFields(o)
	created := o.GetCreationTimestamp().Time
	// rewrote tells if the platform wrote the object again within the window, after creating it
	rewrote := timed && !platformWrote.IsZero() && !created.IsZero() && platformWrote.Sub(created) > time.Second && now.Sub(platformWrote) < EditWindow
	var kept, reconciled, recent, conflict, unknown []string
	var newest, fought time.Time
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
		case slices.Contains(e.Unknown, c):
			unknown = append(unknown, c)
		case readable && !owned.Empty() && inManifest(owned.Difference(applied), manifest, nodes):
			// every field it changed is one the platform's apply owns too, or its Reconcile manifest names, so the next apply puts it back
			reconciled = append(reconciled, c)
		case !timed && !unclocked:
			kept = append(kept, c)
		case noTime || unclocked:
			untimed = true
			recent = append(recent, c)
		case rewrote && last.After(platformWrote):
			conflict = append(conflict, c)
			if last.After(fought) {
				fought = last
			}
		case now.Sub(last) < EditWindow:
			recent = append(recent, c)
			if last.After(newest) {
				newest = last
			}
		default:
			kept = append(kept, c)
		}
	}
	held := slices.Concat(recent, conflict, unknown)
	// checking if every change lasted, if so its kept as it is
	if len(kept) == len(e.Changers) {
		return p
	}
	// checking if some changes lasted but the object cant be split by writer, if so its exported whole, newer changes and all, and the finding names every writer
	if len(kept) > 0 && o.PlatformManagers == nil {
		f := resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, PlatformEditRecent,
			"was changed by %s long enough ago to keep, and by %s more recently, or in a way that can't be told from the platform's own write; "+
				"the changes can't be split by who made them, so it is exported whole, with the newer changes too. Check %s before you apply it",
			strings.Join(kept, ", "), strings.Join(slices.Concat(held, reconciled), ", "), text.Choose(len(held)+len(reconciled) == 1, "that change", "those changes"))
		f.Names = slices.Clone(e.Changers)
		o.Findings = append(o.Findings, f)
		return p
	}
	var findings []*snapshotv1alpha1.Finding
	// checking if any change is fought over, if so a finding says so, invoking resource.NewFinding, its defined in pkg/resource/resource.go
	if len(conflict) > 0 {
		f := resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, PlatformEditConflict,
			"was written by the platform %s ago and changed by %s after that, so something may be re-applying a change the platform puts back, and the change isn't kept yet. "+
				"If it's still there, export again after %s to keep it; to make it for good, use the platform's own settings",
			age(now.Sub(platformWrote)), strings.Join(conflict, ", "), lastsAt(fought))
		f.Names = conflict
		findings = append(findings, f)
	}
	// checking if any change is too recent, if so a finding says when it can be kept
	if len(recent) > 0 {
		var f *snapshotv1alpha1.Finding
		switch {
		case unclocked:
			f = resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, PlatformEditRecent,
				"was changed by %s, but the cluster's time wasn't read, so how long the change has lasted isn't known and it isn't kept. "+
					"To keep it, the cluster's time must be readable. A proxy between here and the API server may be stripping its Date header", strings.Join(recent, ", "))
		case untimed:
			f = resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, PlatformEditRecent,
				"was changed by %s at a time the cluster didn't record, so the change isn't kept: it can't be told from one the platform puts back. "+
					"Keep it by making it again and exporting %s later, or leave it out", strings.Join(recent, ", "), age(EditWindow))
		default:
			f = resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, PlatformEditRecent,
				"was changed by %s %s ago, less than the %s a platform can take to put a change back, so the change isn't kept yet. "+
					"To keep it, export again after %s, when it has lasted; to leave it out, do nothing",
				strings.Join(recent, ", "), age(now.Sub(newest)), age(EditWindow), lastsAt(newest))
		}
		f.Names = recent
		findings = append(findings, f)
	}
	// checking if some changes lasted and the object is exported as its change, if so those are kept and the fields of the rest are pruned with the platform's
	if len(kept) > 0 {
		for _, m := range slices.Concat(held, reconciled) {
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

// manifestFields takes o and, when its an add-on manager's Reconcile object, gives back the leaves of the fields its last-applied-configuration names, and the maps that lead to them, otherwise empty sets
// the add-on manager applies its manifest with kubectl apply, which puts back the fields it names and leaves the rest, see https://github.com/kubernetes/kubernetes/blob/master/cluster/addons/addon-manager/README.md
// the manifest is read with a deduced schema, its maps by key and its lists whole, so a list is one leaf, and inManifest takes only a leaf itself, never a field inside one
func manifestFields(o *resource.Object) (leaves, nodes *fieldpath.Set) {
	leaves, nodes = fieldpath.NewSet(), fieldpath.NewSet()
	// checking if its not a Reconcile object, if so no field is the manifest's
	if o.GetLabels()[addonModeLabel] != "Reconcile" {
		return leaves, nodes
	}
	// the manifest's shape the redactor kept, pkg/redact/redact.go takes the annotation out, or the copy a Service keeps, or the annotation when no redactor ran
	m := o.AppliedShape
	if m == nil {
		m = o.LastApplied
	}
	// checking if theres neither, if so the annotation is read, and with no record of the apply no field is the manifest's
	if m == nil && json.Unmarshal([]byte(o.GetAnnotations()[lastAppliedAnnotation]), &m) != nil {
		return leaves, nodes
	}
	if m == nil {
		return leaves, nodes
	}
	// invoking typed.DeducedParseableType to read the manifest's fields, checking if it cant be read, if so none are taken
	tv, err := typed.DeducedParseableType.FromUnstructured(m)
	if err != nil {
		return leaves, nodes
	}
	fs, err := tv.ToFieldSet()
	if err != nil {
		return leaves, nodes
	}
	leaves = fs.Leaves()
	// going over the leaves for the maps on the way to each, a writer that owns one, like kubectl label's labels map, changed nothing the manifest doesnt
	leaves.Iterate(func(p fieldpath.Path) {
		for i := 1; i < len(p); i++ {
			nodes.Insert(p[:i].Copy())
		}
	})
	return leaves, nodes
}

// inManifest tells if every field of s, the fields a changer owns that the platform's apply doesnt, is one of the leaves manifestFields gives back, or a map leading to one
// a field inside a list leaf isnt, kubectl apply's three-way strategic merge keeps an item of a keyed list the manifest doesnt name, like a user's env var, and a field of an item it doesnt name, like args,
// so its judged by the time rules, a field the add-on manager does put back moves to its own entry on its next apply, a minute later, and never lasts EditWindow (kind 1.37, 2026-12-31)
func inManifest(s, leaves, nodes *fieldpath.Set) bool {
	in := true
	// going over its fields for one that isnt the manifest's leaf or a map leading to one
	s.Iterate(func(p fieldpath.Path) {
		if !nodes.Has(p) && !leaves.Has(p) {
			in = false
		}
	})
	return in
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

// captureNow takes the API server's time at the end of the capture, whether the capture was read from a cluster, and the capture's own time, and gives back the time ages are measured to
// on a cluster its the earlier of the server's clock, from its Date header once the lists are done, and the capture's own, either one being ahead makes a change look older than it is
// managedFields times never move it, any writer can set one, a write time after it only makes that change look new, so its held back
// with no server time read from a cluster its zero, and every change is held back, the machine's clock alone is never trusted for a live capture
// for a directory of manifests the capture's own clock is all there is, zero without one, then nothing is judged by time
func captureNow(server time.Time, live bool, capture time.Time) time.Time {
	// checking if its not from a cluster, if so the capture's clock stands in
	if !live {
		return capture
	}
	// checking if the server time wasnt read, if so no time is trusted
	if server.IsZero() {
		return time.Time{}
	}
	// checking if the capture's clock is behind the server's, if so its the one used, the earlier never makes a change look older
	if !capture.IsZero() && capture.Before(server) {
		return capture
	}
	return server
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

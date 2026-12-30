// holds back a change to a platform's object until it has lasted, so a change the platform is about to put back, captured only because of when the snapshot ran, is never stored as configuration or exported

package provenance

import (
	"fmt"
	"slices"
	"strings"
	"time"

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

// holdRecentEdit takes o, its provenance, and the capture time, and when o is a platform's object someone changed too recently to know the change lasts, gives back the platform's provenance with a finding saying why, otherwise p as it is
// once the platform puts a change back, its manager wrote the fields last, so createdBy no longer finds the change and theres nothing to hold back
// before that the change is the user's write, and only its age tells it from one about to be put back, so a write younger than EditWindow isnt kept yet
// a later capture, at least EditWindow after the write, still showing the same write keeps it, a write made again since starts the wait over
// when the platform itself wrote the object within EditWindow after creating it, and the change came after, the two are fighting over it, and thats a conflict rather than a change that lasts
// a write whose time isnt known is held back too, what isnt known is asked about, never exported
// with no capture time, as in Classify, nothing is held back
func holdRecentEdit(o *resource.Object, p *snapshotv1alpha1.Provenance, now time.Time) *snapshotv1alpha1.Provenance {
	e := o.Edit
	// checking if its no platform's object someone changed, or theres no capture time, if so its left as it is
	if e == nil || now.IsZero() {
		return p
	}
	var changed, platformWrote time.Time
	untimed := false
	// going over the writes, invoking writes, its defined in provenance.go, it leaves out Kubernetes' own components, status writes and finalizer writes
	for _, m := range writes(o) {
		// checking if its a write of one who changed it, if so its time is the change's
		if slices.Contains(e.Changers, m.Manager) {
			if m.Time == nil {
				untimed = true
			} else if m.Time.After(changed) {
				changed = m.Time.Time
			}
			continue
		}
		// checking if its the platform's or the cluster's write of the content, invoking writesContent, its defined in provenance.go, if so its the newest of those that counts
		if m.Time != nil && writesContent(m) && m.Time.After(platformWrote) {
			platformWrote = m.Time.Time
		}
	}
	created := o.GetCreationTimestamp().Time
	// rewrote tells if the platform wrote the object again within the window, after creating it, and the change came after that
	rewrote := !platformWrote.IsZero() && !created.IsZero() && platformWrote.Sub(created) > time.Second && now.Sub(platformWrote) < EditWindow &&
		changed.After(platformWrote)
	// checking if the change is old enough and the platform isnt fighting it, if so its kept
	if !untimed && !rewrote && now.Sub(changed) >= EditWindow {
		return p
	}
	// the change isnt kept yet, so the finding that said it was exported goes, and normalize keeps the object whole as the platform's
	o.Findings = slices.DeleteFunc(o.Findings, func(f *snapshotv1alpha1.Finding) bool { return f.GetCode() == "PLATFORM_OBJECT_CHANGED" })
	o.Edit, o.PlatformManagers = nil, nil
	who := strings.Join(e.Changers, ", ")
	var f *snapshotv1alpha1.Finding
	switch {
	case rewrote:
		// invoking resource.NewFinding to build the finding, its defined in pkg/resource/resource.go
		f = resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, PlatformEditConflict,
			"was written by the platform %s ago, after it created it, and changed by %s %s ago, after that; something keeps changing what the platform puts back, so the change isn't kept. "+
				"Make it through the platform's own settings, or stop what re-applies it",
			age(now.Sub(platformWrote)), who, age(now.Sub(changed)))
	case untimed:
		f = resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, PlatformEditRecent,
			"was changed by %s at a time the cluster didn't record, so the change isn't kept: it can't be told from one the platform puts back. "+
				"Keep it by making it again and exporting %s later, or leave it out", who, age(EditWindow))
	default:
		f = resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, PlatformEditRecent,
			"was changed by %s %s ago, less than the %s a platform can take to put a change back, so the change isn't kept yet. "+
				"To keep it, export again after %s, when it has lasted; to leave it out, do nothing",
			who, age(now.Sub(changed)), age(EditWindow), changed.Add(EditWindow).UTC().Format("2006-01-02 15:04 UTC"))
	}
	f.Names = e.Changers
	o.Findings = append(o.Findings, f)
	return &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: e.Platform,
		Evidence: map[string]string{"changedBy": who}}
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

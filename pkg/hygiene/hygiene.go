// Package hygiene reports what a cluster keeps that it no longer needs, terminated Pods, finished Jobs with no TTL or one over a day, long CronJob and Deployment histories and deletions stuck on finalizers
// it leaves every object as it was, and runs before the ownership stage drops the children it counts
package hygiene

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/lifecycle"
	"setdrift.io/setdrift-engine/pkg/provenance"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// Kubernetes' defaults for the CronJob history limits, a CronJob keeping more than these gets a finding
const (
	defaultSuccessfulJobsHistoryLimit = 3
	defaultFailedJobsHistoryLimit     = 1
)

// Kubernetes' default for how many old ReplicaSets a Deployment keeps, a Deployment keeping more than this gets a finding
const defaultRevisionHistoryLimit = 10

// revisionAnnotation is the revision the Deployment controller writes on a Deployment and on each of its ReplicaSets, the one they share is the current ReplicaSet
const revisionAnnotation = "deployment.kubernetes.io/revision"

// maxJobTTL is the longest ttlSecondsAfterFinished a standalone Job can have without a finding, one day, the owner's threshold
const maxJobTTL = 24 * 60 * 60

// maxNames caps how many object names a finding lists
const maxNames = 5

// Reporter is the hygiene stage, for resource.Stage, it only adds findings and passes every object through
type Reporter struct{}

// Name gives back the stage's name, for resource.Stage
func (Reporter) Name() string { return "hygiene" }

// stuckAfter is how long a deletion must have been waiting before its reported as stuck
const stuckAfter = time.Hour

// podCause is why a terminated Pod is still in the cluster, going by what owns it
type podCause int

// the causes, in the order a finding lists them
const (
	// a CronJob's history limit keeps their Jobs
	keptByCronJob podCause = iota
	// a finished Job without ttlSecondsAfterFinished
	keptByJobNoTTL
	// no owner, only deleted by hand
	keptBare
	// a ReplicaSet, StatefulSet and the like, the Pod was evicted or shut down
	keptByWorkload
	// the owner was not collected
	keptOther
	// a TTL or a running Job will remove them
	cleanedUp
	// the number of causes, to size podCounts.byCause
	numCauses
)

// podCounts counts the terminated Pods of one namespace, by phase and by cause
type podCounts struct {
	// how many terminated Pods Succeeded and how many Failed
	succeeded, failed int
	// how many Pods each podCause accounts for
	byCause [numCauses]int
}

// Process takes the collected objects and gives them back unchanged, with findings about terminated Pods, Jobs without a TTL and stuck deletions, for resource.Stage
// CronJobs with long histories get their finding attached to the object itself
func (Reporter) Process(ctx context.Context, objs []*resource.Object) ([]*resource.Object, []*snapshotv1alpha1.Finding, error) {
	// terminated Pod counts and the names of Jobs without a TTL, both by namespace, and the Jobs by uid
	pods := map[string]*podCounts{}
	noTTL := map[string][]string{}
	jobs := map[types.UID]*resource.Object{}
	// the ReplicaSets each Deployment controls, by the Deployment's uid
	replicaSets := map[types.UID][]*resource.Object{}
	// going over the objects to index the Jobs by uid, so a Pod's owner can be looked up, and the ReplicaSets by their Deployment
	for _, o := range objs {
		// checking if its a Job or a ReplicaSet a Deployment controls
		switch gk := o.GroupVersionKind().GroupKind(); {
		case gk.Group == "batch" && gk.Kind == "Job":
			jobs[o.GetUID()] = o
		case gk.Group == "apps" && gk.Kind == "ReplicaSet":
			// invoking metav1.GetControllerOfNoCopy to find the ReplicaSet's controller, its defined in k8s.io/apimachinery
			if owner := metav1.GetControllerOfNoCopy(o); owner != nil && owner.Kind == "Deployment" {
				replicaSets[owner.UID] = append(replicaSets[owner.UID], o)
			}
		}
	}
	// invoking provenance.K3sChartJobs to find the install Jobs of k3s's own charts, which helm-controller keeps and replaces itself, its defined in pkg/provenance/local.go
	// those Jobs and their Pods arent reported, a new k3s cluster runs its own
	k3sJobs := provenance.K3sChartJobs(objs)
	var findings []*snapshotv1alpha1.Finding
	// invoking resource.CaptureTime and checking if the run has a capture time, its defined in pkg/resource/resource.go
	// without one theres no telling how long a deletion has waited, so stuck deletions are only reported with it
	if now, ok := resource.CaptureTime(ctx); ok {
		// invoking stuckDeletions to mark deletions waiting on finalizers, its defined below
		stuckDeletions(objs, now)
	}

	// going over each object, counting terminated Pods, Jobs without a TTL and checking CronJob histories
	for _, o := range objs {
		gk := o.GroupVersionKind().GroupKind()
		ns := o.GetNamespace()
		// checking what kind the object is
		switch {
		// checking if its a Pod, those that Succeeded or Failed are counted
		case gk.Group == "" && gk.Kind == "Pod":
			// invoking countTerminatedPod to count the Pod if it Succeeded or Failed, its defined below
			countTerminatedPod(o, pods, jobs, k3sJobs)
		// checking if its a Job, a standalone one without ttlSecondsAfterFinished is kept until deleted by hand
		case gk.Group == "batch" && gk.Kind == "Job":
			// checking if the Job is partial, has a controller, or is a hook, invoking lifecycle.IsHook, its defined in pkg/lifecycle/lifecycle.go
			// those arent reported, their owner or the sync takes care of them
			// and k3s's own install Jobs arent, helm-controller replaces them when their chart changes
			if o.Partial || metav1.GetControllerOfNoCopy(o) != nil || lifecycle.IsHook(o) || k3sJobs[o.GetUID()] {
				continue
			}
			ttl, found, _ := unstructured.NestedInt64(o.Object, "spec", "ttlSecondsAfterFinished")
			// checking if the Job has no ttlSecondsAfterFinished, or one over a day
			switch {
			case !found:
				noTTL[ns] = append(noTTL[ns], o.GetName())
			case ttl > maxJobTTL:
				// invoking AddFinding to attach the finding to the Job, its defined in pkg/resource/resource.go
				o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "JOB_TTL_LONG",
					"is kept for %s after finishing, its ttlSecondsAfterFinished of %d is over 1 day", ttlText(ttl), ttl)
			}
		// checking if its a CronJob, its history limits are compared against the defaults
		case gk.Group == "batch" && gk.Kind == "CronJob":
			// invoking flagCronJobHistory to flag a history longer than the defaults, its defined below
			flagCronJobHistory(o)
		// checking if its a Deployment, its history limit is compared against the default
		case gk.Group == "apps" && gk.Kind == "Deployment":
			// invoking flagDeploymentHistory to flag a history longer than the default, its defined below
			flagDeploymentHistory(o, replicaSets[o.GetUID()])
		}
	}
	// two kinds of findings come out, per namespace (TERMINATED_PODS_TO_CLEANUP, JOBS_WITHOUT_TTL) and per object (CRONJOB_HISTORY_LIMIT, DEPLOYMENT_HISTORY_LIMIT, attached above)
	// going over the namespaces with terminated Pods, in order
	for _, ns := range slices.Sorted(maps.Keys(pods)) {
		// invoking terminatedPodsFinding and checking if it has something to report, its defined below
		if f := terminatedPodsFinding(ns, pods[ns]); f != nil {
			findings = append(findings, f)
		}
	}
	// going over the namespaces with Jobs without a TTL, in order
	for _, ns := range slices.Sorted(maps.Keys(noTTL)) {
		names := noTTL[ns]
		sort.Strings(names)
		// invoking resource.NewFinding to build the finding, its defined in pkg/resource/resource.go
		// invoking text.Plural and text.Word for the wording, theyre defined in internal/text/text.go, and nameList for the names, its defined below
		f := resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "JOBS_WITHOUT_TTL",
			"%s in namespace %q %s no ttlSecondsAfterFinished and %s kept after finishing until deleted by hand: %s",
			text.Plural(len(names), "Job", "Jobs"), ns, text.Word(len(names), "has", "have"), text.Word(len(names), "is", "are"), nameList(names))
		// the same facts as fields, so a reader doesnt parse the message
		f.Namespace, f.Count, f.Kinds, f.Names = ns, int32(len(names)), []string{"Job"}, names
		findings = append(findings, f)
	}
	return objs, findings, nil
}

// countTerminatedPod takes a Pod, the terminated Pod counts by namespace, the Jobs by uid and k3s's install Jobs, and counts the Pod when it Succeeded or Failed
// a Pod still running isnt counted, and neither is one of k3s's install Jobs', it goes with its Job
func countTerminatedPod(o *resource.Object, pods map[string]*podCounts, jobs map[types.UID]*resource.Object, k3sJobs map[types.UID]bool) {
	ns := o.GetNamespace()
	// reading the Pod's phase
	phase, _, _ := unstructured.NestedString(o.Object, "status", "phase")
	// checking if the Pod has terminated, if not it isnt counted
	if phase != "Succeeded" && phase != "Failed" {
		return
	}
	// checking if the Pod is one of k3s's install Jobs', if so it goes with its Job and isnt counted
	if owner := metav1.GetControllerOfNoCopy(o); owner != nil && owner.Kind == "Job" && k3sJobs[owner.UID] {
		return
	}
	// checking if this is the namespace's first terminated Pod, if so its counts start here
	if pods[ns] == nil {
		pods[ns] = &podCounts{}
	}
	// checking which way it ended
	if phase == "Succeeded" {
		pods[ns].succeeded++
	} else {
		pods[ns].failed++
	}
	// invoking causeOf to tell why the Pod is still around, its defined below
	pods[ns].byCause[causeOf(o, jobs)]++
}

// causeOf takes a terminated Pod and the Jobs by uid and says why the Pod is still in the cluster, by following its controller
func causeOf(pod *resource.Object, jobs map[types.UID]*resource.Object) podCause {
	// invoking metav1.GetControllerOfNoCopy to find the Pod's controller, its defined in k8s.io/apimachinery
	owner := metav1.GetControllerOfNoCopy(pod)
	// checking if the Pod has no controller, if so only deleting it by hand removes it
	if owner == nil {
		return keptBare
	}
	// checking if the controller is something other than a Job
	if owner.Kind != "Job" {
		// checking if its a Node, a static Pod's mirror, which we count as owned by something not collected
		if owner.Kind == "Node" {
			return keptOther
		}
		return keptByWorkload
	}
	job := jobs[owner.UID]
	// checking if the owning Job wasnt collected
	if job == nil {
		return keptOther
	}
	// checking if the Job has a controller of its own
	if jobOwner := metav1.GetControllerOfNoCopy(job); jobOwner != nil {
		// checking if that controller is a CronJob, if so its history limit keeps the Job and its Pods
		if jobOwner.Kind == "CronJob" {
			return keptByCronJob
		}
		return keptOther
	}
	// checking if the Job is partial, if so we dont know enough about it
	if job.Partial {
		return keptOther
	}
	// checking if the Job has a TTL or is still running, invoking lifecycle.JobFinished, its defined in pkg/lifecycle/lifecycle.go
	// either way its Pods will be removed with it
	if _, found, _ := unstructured.NestedInt64(job.Object, "spec", "ttlSecondsAfterFinished"); found || !lifecycle.JobFinished(job) {
		return cleanedUp
	}
	return keptByJobNoTTL
}

// causeText is the wording for each cause of kept Pods, in the order findings list them, cleanedUp is worded apart
var causeText = []struct {
	// the cause this wording is for
	cause podCause
	// the wording, with %d for the number of Pods
	text string
}{
	{keptByCronJob, "%d kept by CronJob history limits (see CRONJOB_HISTORY_LIMIT)"},
	{keptByJobNoTTL, "%d kept by finished Jobs with no ttlSecondsAfterFinished (see JOBS_WITHOUT_TTL)"},
	{keptBare, "%d with no owner, which only deleting them removes"},
	{keptByWorkload, "%d from ReplicaSets, StatefulSets or DaemonSets (evicted or shut down), which the Pod garbage collector only removes once the cluster has 12,500 terminated Pods; delete them by hand"},
	{keptOther, "%d owned by objects not collected"},
}

// terminatedPodsFinding takes a namespace and its counts and reports the terminated Pods kept there, by cause, each with what removes them, nil when none are kept
// it counts every terminated Pod in the cluster, children included, so its larger than lifecycle's TERMINATED_PODS_SKIPPED, which counts only top-level Pods left out of the export
func terminatedPodsFinding(ns string, c *podCounts) *snapshotv1alpha1.Finding {
	// counting the Pods that stay, every terminated one but those their Job removes
	kept := c.succeeded + c.failed - c.byCause[cleanedUp]
	// checking if every terminated Pod will be cleaned up anyway, if so it gives back nil
	if kept == 0 {
		return nil
	}
	var parts []string
	// going over each cause in order
	for _, k := range causeText {
		// checking if any Pods have this cause, only those get a part
		if n := c.byCause[k.cause]; n > 0 {
			parts = append(parts, fmt.Sprintf(k.text, n))
		}
	}
	// invoking text.Plural and text.Word for the wording, theyre defined in internal/text/text.go
	msg := fmt.Sprintf("%s in namespace %q (%d Succeeded, %d Failed) %s kept in the cluster: %s",
		text.Plural(kept, "terminated Pod", "terminated Pods"), ns, c.succeeded, c.failed, text.Word(kept, "is", "are"), strings.Join(parts, "; "))
	// checking if some Pods will be removed with their Job, if so the message mentions them after the kept ones
	if n := c.byCause[cleanedUp]; n > 0 {
		msg += fmt.Sprintf(". %s more will be removed with %s Job (TTL set, or still running)", text.Plural(n, "Pod", "Pods"), text.Word(n, "its", "their"))
	}
	// invoking resource.NewFinding to build the finding, its defined in pkg/resource/resource.go
	f := resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "TERMINATED_PODS_TO_CLEANUP", "%s", msg)
	// the namespace and the number kept as fields, so a reader doesnt parse the message
	f.Namespace, f.Count, f.Kinds = ns, int32(kept), []string{"Pod"}
	return f
}

// stuckDeletions takes the objects and the capture time and marks those whose deletion started more than stuckAfter ago and is waiting on finalizers
// the finding goes on the object, lifecycle keeps it in the snapshot without writing it, so it shows in the cleanup suggestions
func stuckDeletions(objs []*resource.Object, now time.Time) {
	// going over each object
	for _, o := range objs {
		ts := o.GetDeletionTimestamp()
		fin := o.GetFinalizers()
		// checking if the object isnt being deleted, has no finalizers, or started deleting less than stuckAfter ago, if so its not stuck
		if ts == nil || len(fin) == 0 || now.Sub(ts.Time) < stuckAfter {
			continue
		}
		// a Namespace also waits on its spec.finalizers ("kubernetes"), which clear once its contents are gone
		// invoking AddFinding to attach the warning, its defined in pkg/resource/resource.go
		// invoking age for how long its waited, its defined below, and text.Word for the wording, its defined in internal/text/text.go
		o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, "DELETION_STUCK",
			"stuck in deletion for %s, waiting on %s %s; the controller that added %s must be running to remove %s",
			age(now.Sub(ts.Time)), text.Word(len(fin), "finalizer", "finalizers"), strings.Join(fin, ", "), text.Word(len(fin), "it", "them"), text.Word(len(fin), "it", "them"))
	}
}

// age takes a duration and words it roughly, in days from two days on, in hours from two hours on, otherwise in minutes
func age(d time.Duration) string {
	// checking how long it is to pick the unit
	switch {
	case d >= 48*time.Hour:
		return fmt.Sprintf("%d days", int(d.Hours()/24))
	case d >= 2*time.Hour:
		return fmt.Sprintf("%d hours", int(d.Hours()))
	default:
		return fmt.Sprintf("%d minutes", int(d.Minutes()))
	}
}

// flagCronJobHistory takes a CronJob and adds a finding to it when its history limits exceed the defaults, since each Job it keeps keeps its Pods too
func flagCronJobHistory(o *resource.Object) {
	// reading both history limits, found says whether each is set
	success, foundS, _ := unstructured.NestedInt64(o.Object, "spec", "successfulJobsHistoryLimit")
	failed, foundF, _ := unstructured.NestedInt64(o.Object, "spec", "failedJobsHistoryLimit")
	// checking if the successful limit is unset, if so Kubernetes uses its default
	if !foundS {
		success = defaultSuccessfulJobsHistoryLimit
	}
	// checking if the failed limit is unset, if so Kubernetes uses its default
	if !foundF {
		failed = defaultFailedJobsHistoryLimit
	}
	// checking if both limits are within the defaults, if so the CronJob gets no finding
	if success <= defaultSuccessfulJobsHistoryLimit && failed <= defaultFailedJobsHistoryLimit {
		return
	}
	// invoking AddFinding to attach the finding to the CronJob, its defined in pkg/resource/resource.go
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "CRONJOB_HISTORY_LIMIT",
		"keeps %d successful and %d failed Jobs, and their Pods (defaults are %d and %d)",
		success, failed, defaultSuccessfulJobsHistoryLimit, defaultFailedJobsHistoryLimit)
}

// flagDeploymentHistory takes a Deployment and the ReplicaSets it controls, and adds a finding to it when its revisionHistoryLimit exceeds the default, since each old ReplicaSet stays in the cluster
// the finding says how many old ReplicaSets it keeps now, every one but the current
func flagDeploymentHistory(o *resource.Object, owned []*resource.Object) {
	// checking if the Deployment is partial, if so its spec wasnt read
	if o.Partial {
		return
	}
	limit, found, _ := unstructured.NestedInt64(o.Object, "spec", "revisionHistoryLimit")
	// checking if the limit is unset or within the default, if so the Deployment gets no finding
	if !found || limit <= defaultRevisionHistoryLimit {
		return
	}
	// invoking oldReplicaSets to count the ones kept for rollback, its defined below
	old := oldReplicaSets(o, owned)
	// invoking AddFinding to attach the finding to the Deployment, its defined in pkg/resource/resource.go
	// invoking text.Plural for the wording, its defined in internal/text/text.go
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "DEPLOYMENT_HISTORY_LIMIT",
		"keeps up to %d old ReplicaSets for rollback, %s now (default is %d)",
		limit, text.Plural(old, "is kept", "are kept"), defaultRevisionHistoryLimit)
}

// oldReplicaSets takes a Deployment and the ReplicaSets it controls and counts the old ones, those whose revision isnt the Deployment's
// without a revision on the Deployment, every ReplicaSet but one counts as old
func oldReplicaSets(d *resource.Object, owned []*resource.Object) int {
	current := d.GetAnnotations()[revisionAnnotation]
	// checking if the Deployment has no revision, if so the current ReplicaSet cant be told apart
	if current == "" {
		return max(len(owned)-1, 0)
	}
	old := 0
	// going over the ReplicaSets, counting those from another revision
	for _, rs := range owned {
		// checking if its from another revision than the Deployment's
		if rs.GetAnnotations()[revisionAnnotation] != current {
			old++
		}
	}
	return old
}

// ttlText takes a TTL in seconds over a day and says it in whole days and hours, like 3 days or 1 day 12 hours
func ttlText(seconds int64) string {
	days, hours := seconds/86400, seconds%86400/3600
	out := text.Plural(int(days), "day", "days")
	// checking if theres a part of a day left, if so its hours are added
	if hours > 0 {
		out += " " + text.Plural(int(hours), "hour", "hours")
	}
	return out
}

// nameList takes names and joins at most maxNames of them, saying how many more there are
func nameList(names []string) string {
	// checking if they all fit
	if len(names) <= maxNames {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:maxNames], ", "), len(names)-maxNames)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

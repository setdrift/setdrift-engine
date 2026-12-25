// tests the hygiene report, terminated Pods by cause and deletions stuck on finalizers

package hygiene

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// obj builds an Object of the given type, name and uid in namespace shop, with owner as its controller when given
func obj(apiVersion, kind, name, uid string, owner *metav1.OwnerReference) *resource.Object {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion(apiVersion)
	u.SetKind(kind)
	u.SetNamespace("shop")
	u.SetName(name)
	u.SetUID(types.UID(uid))
	// checking if an owner was given, if so its set as the controller
	if owner != nil {
		yes := true
		owner.Controller = &yes
		u.SetOwnerReferences([]metav1.OwnerReference{*owner})
	}
	return resource.New(u)
}

// pod builds a Pod in the given phase, with owner as its controller when given
func pod(name, phase string, owner *metav1.OwnerReference) *resource.Object {
	o := obj("v1", "Pod", name, name, owner)
	_ = unstructured.SetNestedField(o.Object, phase, "status", "phase")
	return o
}

// finished takes a Job and marks it Complete, so lifecycle sees it as finished
func finished(o *resource.Object) *resource.Object {
	_ = unstructured.SetNestedSlice(o.Object, []any{map[string]any{"type": "Complete", "status": "True"}}, "status", "conditions")
	return o
}

// check that terminated Pods are counted by what keeps them, CronJob history, Jobs with no TTL, no owner or a workload, and the ones their Job will remove are counted apart
func TestTerminatedPodsByCause(t *testing.T) {
	cronJobJob := obj("batch/v1", "Job", "nightly-1", "j1", &metav1.OwnerReference{Kind: "CronJob", Name: "nightly", UID: "cj"})
	// marking the CronJob's Job partial, CronJob children are collected metadata-only
	cronJobJob.Partial = true
	// a finished Job with no TTL, one with a TTL, and one still running
	noTTL := finished(obj("batch/v1", "Job", "migrate", "j2", nil))
	withTTL := finished(obj("batch/v1", "Job", "reindex", "j3", nil))
	_ = unstructured.SetNestedField(withTTL.Object, int64(60), "spec", "ttlSecondsAfterFinished")
	running := obj("batch/v1", "Job", "backfill", "j4", nil)

	objs := []*resource.Object{cronJobJob, noTTL, withTTL, running,
		pod("a", "Succeeded", &metav1.OwnerReference{Kind: "Job", UID: "j1"}),
		pod("b", "Failed", &metav1.OwnerReference{Kind: "Job", UID: "j2"}),
		pod("c", "Succeeded", &metav1.OwnerReference{Kind: "Job", UID: "j3"}),
		pod("d", "Failed", &metav1.OwnerReference{Kind: "Job", UID: "j4"}),
		pod("e", "Failed", &metav1.OwnerReference{Kind: "ReplicaSet", UID: "rs"}),
		pod("f", "Succeeded", nil),
		pod("g", "Running", nil),
	}
	// invoking Process on the Jobs and Pods, its defined in hygiene.go
	_, findings, err := Reporter{}.Process(context.Background(), objs)
	if err != nil {
		t.Fatal(err)
	}
	// picking out the TERMINATED_PODS_TO_CLEANUP message, and checking each per-namespace finding carries its facts as fields
	var msg string
	for _, f := range findings {
		// checking which finding it is
		switch f.Code {
		case "TERMINATED_PODS_TO_CLEANUP":
			msg = f.Message
			if f.Namespace != "shop" || f.Count != 4 || !slices.Equal(f.Kinds, []string{"Pod"}) {
				t.Errorf("TERMINATED_PODS_TO_CLEANUP fields = %q %d %q", f.Namespace, f.Count, f.Kinds)
			}
		case "JOBS_WITHOUT_TTL":
			if f.Namespace != "shop" || f.Count != 2 || !slices.Equal(f.Kinds, []string{"Job"}) || !slices.Equal(f.Names, []string{"backfill", "migrate"}) {
				t.Errorf("JOBS_WITHOUT_TTL fields = %q %d %q %q", f.Namespace, f.Count, f.Kinds, f.Names)
			}
		}
	}
	// checking that the message gives each count and cause
	for _, want := range []string{
		"4 terminated Pods", "(3 Succeeded, 3 Failed)", "1 kept by CronJob history limits",
		"1 kept by finished Jobs with no ttlSecondsAfterFinished", "1 with no owner",
		"1 from ReplicaSets", "2 Pods more will be removed",
	} {
		// checking if the message holds it
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q:\n%s", want, msg)
		}
	}
}

// check that only a deletion waiting on finalizers for over an hour is reported stuck, and no finding comes out without a capture time
func TestStuckDeletions(t *testing.T) {
	now := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	// deleting builds a ConfigMap whose deletion started ago before now, with the given finalizers
	deleting := func(name string, ago time.Duration, finalizers ...string) *resource.Object {
		o := obj("v1", "ConfigMap", name, name, nil)
		ts := metav1.NewTime(now.Add(-ago))
		o.SetDeletionTimestamp(&ts)
		o.SetFinalizers(finalizers)
		return o
	}
	// one stuck for three days, one only a minute old, and one with no finalizers
	objs := []*resource.Object{
		deleting("stuck", 72*time.Hour, "example.com/cleanup"),
		deleting("recent", time.Minute, "example.com/cleanup"),
		deleting("no-finalizers", 72*time.Hour),
	}
	// invoking Process with a capture time, then collecting the stuck deletion messages each object carries, by name
	_, _, _ = Reporter{}.Process(resource.WithCaptureTime(context.Background(), now), objs)
	stuck := map[string]string{}
	for _, o := range objs {
		for _, f := range o.Findings {
			// checking if its a stuck deletion finding
			if f.Code == "DELETION_STUCK" {
				stuck[o.GetName()] = f.Message
			}
		}
	}
	// checking if only the one waiting on finalizers for days is marked, on the object so the cleanup suggestions name it
	if len(stuck) != 1 || stuck["stuck"] != "stuck in deletion for 3 days, waiting on finalizer example.com/cleanup; the controller that added it must be running to remove it" {
		t.Errorf("DELETION_STUCK = %q", stuck)
	}
	// checking that without a capture time nothing is marked, theres no time to compare the deletions with
	fresh := []*resource.Object{deleting("stuck", 72*time.Hour, "example.com/cleanup")}
	if _, _, _ = (Reporter{}).Process(context.Background(), fresh); len(fresh[0].Findings) != 0 {
		t.Errorf("findings without a capture time: %v", fresh[0].Findings)
	}
}

// check that a Deployment keeping more old ReplicaSets than the default gets a finding counting the ones kept now, and one at or under the default, unset or partial gets none
func TestDeploymentHistoryLimit(t *testing.T) {
	// deployment builds a Deployment at revision 4 with the given history limit, unset when negative
	deployment := func(name string, limit int64) *resource.Object {
		o := obj("apps/v1", "Deployment", name, name, nil)
		o.SetAnnotations(map[string]string{revisionAnnotation: "4"})
		// checking if a limit was given, if so its set
		if limit >= 0 {
			_ = unstructured.SetNestedField(o.Object, limit, "spec", "revisionHistoryLimit")
		}
		return o
	}
	// replicaSet builds a ReplicaSet the named Deployment controls, at the given revision, metadata-only like the collector lists it
	replicaSet := func(deploy, revision string) *resource.Object {
		o := obj("apps/v1", "ReplicaSet", deploy+"-"+revision, deploy+"-"+revision, &metav1.OwnerReference{Kind: "Deployment", Name: deploy, UID: types.UID(deploy)})
		o.SetAnnotations(map[string]string{revisionAnnotation: revision})
		o.Partial = true
		return o
	}
	partial := deployment("partial", 50)
	partial.Partial = true
	objs := []*resource.Object{
		deployment("web", 20), replicaSet("web", "2"), replicaSet("web", "3"), replicaSet("web", "4"),
		deployment("api", 10), replicaSet("api", "3"), replicaSet("api", "4"),
		deployment("worker", -1),
		partial,
	}
	// invoking Process, then collecting the history messages each object carries, by name
	_, _, _ = Reporter{}.Process(context.Background(), objs)
	got := map[string]string{}
	for _, o := range objs {
		for _, f := range o.Findings {
			// checking if its a Deployment history finding
			if f.Code == "DEPLOYMENT_HISTORY_LIMIT" {
				got[o.GetName()] = f.Message
			}
		}
	}
	// checking only web is marked, with its two old ReplicaSets counted and its current one left out
	if len(got) != 1 || got["web"] != "keeps up to 20 old ReplicaSets for rollback, 2 are kept now (default is 10)" {
		t.Errorf("DEPLOYMENT_HISTORY_LIMIT = %q", got)
	}
}

// check that without a revision on the Deployment every ReplicaSet but one counts as old
func TestOldReplicaSetsWithoutRevision(t *testing.T) {
	d := obj("apps/v1", "Deployment", "web", "web", nil)
	rs := []*resource.Object{obj("apps/v1", "ReplicaSet", "a", "a", nil), obj("apps/v1", "ReplicaSet", "b", "b", nil)}
	// invoking oldReplicaSets, its defined in hygiene.go
	if n := oldReplicaSets(d, rs); n != 1 {
		t.Errorf("oldReplicaSets = %d, want 1", n)
	}
	// checking a Deployment with no ReplicaSets has none old
	if n := oldReplicaSets(d, nil); n != 0 {
		t.Errorf("oldReplicaSets(none) = %d, want 0", n)
	}
}

// check that a standalone Job whose ttlSecondsAfterFinished is over a day gets a finding, and one at a day, with a controller, a hook or partial gets none
func TestJobTTLLong(t *testing.T) {
	// job builds a Job with the given ttlSecondsAfterFinished
	job := func(name string, ttl int64, owner *metav1.OwnerReference) *resource.Object {
		o := obj("batch/v1", "Job", name, name, owner)
		_ = unstructured.SetNestedField(o.Object, ttl, "spec", "ttlSecondsAfterFinished")
		return o
	}
	hook := job("hook", 604800, nil)
	hook.SetAnnotations(map[string]string{"helm.sh/hook": "pre-install"})
	partial := job("partial", 604800, nil)
	partial.Partial = true
	objs := []*resource.Object{
		job("week", 604800, nil), job("dayandhalf", 129600, nil), job("day", 86400, nil), job("hour", 3600, nil),
		job("owned", 604800, &metav1.OwnerReference{Kind: "CronJob", Name: "nightly", UID: "nightly"}),
		hook, partial,
	}
	// invoking Process, then collecting the TTL messages each object carries, by name
	_, findings, _ := Reporter{}.Process(context.Background(), objs)
	got := map[string]string{}
	for _, o := range objs {
		for _, f := range o.Findings {
			// checking if its a long TTL finding
			if f.Code == "JOB_TTL_LONG" {
				got[o.GetName()] = f.Message
			}
		}
	}
	want := map[string]string{
		"week":       "is kept for 7 days after finishing, its ttlSecondsAfterFinished of 604800 is over 1 day",
		"dayandhalf": "is kept for 1 day 12 hours after finishing, its ttlSecondsAfterFinished of 129600 is over 1 day",
	}
	// checking only the two standalone Jobs over a day are marked
	if len(got) != len(want) || got["week"] != want["week"] || got["dayandhalf"] != want["dayandhalf"] {
		t.Errorf("JOB_TTL_LONG = %q", got)
	}
	// checking a Job with a TTL is never counted as one without
	for _, f := range findings {
		// checking if its a missing TTL finding
		if f.Code == "JOBS_WITHOUT_TTL" {
			t.Errorf("unexpected %s: %s", f.Code, f.Message)
		}
	}
}

// check that the install Jobs helm-controller keeps for k3s's own traefik charts, and their Pods, arent cleanup suggestions, and a Job of yours in kube-system still is
func TestK3sInstallJobs(t *testing.T) {
	const helmController = "helm-controller@k3d-shop-server-0"
	// inKubeSystem moves o to kube-system and gives it annotations and field managers
	inKubeSystem := func(o *resource.Object, ann map[string]string, managers ...string) *resource.Object {
		o.SetNamespace("kube-system")
		o.SetAnnotations(ann)
		var mf []metav1.ManagedFieldsEntry
		// listing one managedFields entry per manager
		for _, m := range managers {
			mf = append(mf, metav1.ManagedFieldsEntry{Manager: m})
		}
		o.SetManagedFields(mf)
		return o
	}
	// k3s's traefik HelmChart, as its traefik Addon applied it
	chart := inKubeSystem(obj("helm.cattle.io/v1", "HelmChart", "traefik", "c1", nil), map[string]string{
		"objectset.rio.cattle.io/owner-gvk": "k3s.cattle.io/v1, Kind=Addon", "objectset.rio.cattle.io/owner-name": "traefik", "objectset.rio.cattle.io/owner-namespace": "kube-system",
	}, "deploy@k3d-shop-server-0", helmController)
	// its install Job, which names the chart in its annotations and, not as controller, in its owner reference
	install := inKubeSystem(finished(obj("batch/v1", "Job", "helm-install-traefik", "j1", nil)), map[string]string{
		"objectset.rio.cattle.io/owner-gvk": "helm.cattle.io/v1, Kind=HelmChart", "objectset.rio.cattle.io/owner-name": "traefik", "objectset.rio.cattle.io/owner-namespace": "kube-system",
	}, helmController, "k3s")
	install.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "helm.cattle.io/v1", Kind: "HelmChart", Name: "traefik", UID: "c1"}})
	installPod := inKubeSystem(pod("helm-install-traefik-x", "Succeeded", &metav1.OwnerReference{Kind: "Job", Name: "helm-install-traefik", UID: "j1"}), nil)
	// a Job of yours in kube-system, with its Pod
	yours := inKubeSystem(finished(obj("batch/v1", "Job", "migrate", "j2", nil)), nil, "kubectl-client-side-apply")
	yoursPod := inKubeSystem(pod("migrate-x", "Succeeded", &metav1.OwnerReference{Kind: "Job", Name: "migrate", UID: "j2"}), nil)

	// invoking Process, its defined in hygiene.go
	_, findings, err := Reporter{}.Process(context.Background(), []*resource.Object{chart, install, installPod, yours, yoursPod})
	if err != nil {
		t.Fatal(err)
	}
	var jobs []string
	pods := int32(0)
	// reading the names the Job finding lists and the Pods the Pod finding counts
	for _, f := range findings {
		switch f.Code {
		case "JOBS_WITHOUT_TTL":
			jobs = append(jobs, f.Names...)
		case "TERMINATED_PODS_TO_CLEANUP":
			pods += f.Count
		}
	}
	if !slices.Equal(jobs, []string{"migrate"}) || pods != 1 {
		t.Errorf("Jobs without a TTL %q, terminated Pods %d; want [migrate], 1", jobs, pods)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

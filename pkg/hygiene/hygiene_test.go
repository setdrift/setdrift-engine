// tests the hygiene report, terminated Pods by cause and deletions stuck on finalizers

package hygiene

import (
	"context"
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
	// picking out the TERMINATED_PODS_TO_CLEANUP message
	var msg string
	for _, f := range findings {
		// checking if its the terminated Pods finding
		if f.Code == "TERMINATED_PODS_TO_CLEANUP" {
			msg = f.Message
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

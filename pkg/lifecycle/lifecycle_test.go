// tests the lifecycle filter, what it drops, what it keeps and the findings it attaches

package lifecycle

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// obj builds an Object of the given type and name in namespace shop, with the given annotations
func obj(apiVersion, kind, name string, ann map[string]string) *resource.Object {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion(apiVersion)
	u.SetKind(kind)
	u.SetNamespace("shop")
	u.SetName(name)
	u.SetAnnotations(ann)
	return resource.New(u)
}

// withCondition takes an object and a condition type and gives the object one true status condition of that type
func withCondition(o *resource.Object, typ string) *resource.Object {
	_ = unstructured.SetNestedSlice(o.Object, []any{map[string]any{"type": typ, "status": "True"}}, "status", "conditions")
	return o
}

// codes takes an object and gives back the set of finding codes attached to it
func codes(o *resource.Object) map[string]bool {
	out := map[string]bool{}
	// going over the object's findings
	for _, f := range o.Findings {
		out[f.Code] = true
	}
	return out
}

// check that finished Jobs are kept and marked ran once with their outcome, hook Workflows are dropped, and running Jobs and hook ConfigMaps get their warnings
func TestFilter(t *testing.T) {
	hook := map[string]string{"argocd.argoproj.io/hook": "PreSync"}
	// three finished Jobs, one running, a hook Workflow and a hook ConfigMap
	objs := []*resource.Object{
		withCondition(obj("batch/v1", "Job", "done", nil), "Complete"),
		withCondition(obj("batch/v1", "Job", "succeeding", nil), "SuccessCriteriaMet"),
		withCondition(obj("batch/v1", "Job", "failing", nil), "FailureTarget"),
		obj("batch/v1", "Job", "running", nil),
		obj("argoproj.io/v1alpha1", "Workflow", "migrate", hook),
		obj("v1", "ConfigMap", "hook-config", hook),
	}
	// invoking Process on them, its defined in lifecycle.go
	out, _, err := Filter{}.Process(context.Background(), objs)
	if err != nil {
		t.Fatal(err)
	}
	// indexing the kept objects by name
	kept := map[string]*resource.Object{}
	for _, o := range out {
		kept[o.GetName()] = o
	}
	// checking that finished Jobs stay for the snapshot and the hook Workflow goes
	if len(kept) != 5 || kept["running"] == nil || kept["hook-config"] == nil || kept["migrate"] != nil {
		t.Fatalf("kept %v, want the Jobs and hook-config", kept)
	}
	// checking that each finished Job is marked ran once only, with its outcome in the message
	for name, result := range map[string]string{"done": "Complete", "succeeding": "Complete", "failing": "Failed"} {
		o := kept[name]
		// checking if the Job is kept with the ran once mark and without the run-once warning
		if o == nil || !codes(o)[RanOnce] || codes(o)["RUN_ONCE_EXPORTED"] {
			t.Errorf("%s: findings %v, want RAN_ONCE only", name, codes(o))
			continue
		}
		// checking if the message names its outcome
		if msg := o.Findings[0].Message; !strings.HasPrefix(msg, "finished Job ("+result+")") {
			t.Errorf("%s: %q, want its result %s", name, msg, result)
		}
	}
	// checking that the running Job doesnt get the ran once mark
	if codes(kept["running"])[RanOnce] {
		t.Error("a running Job marked as ran once")
	}
	// checking if the running Job gets the run-once warning
	if !codes(kept["running"])["RUN_ONCE_EXPORTED"] {
		t.Error("running Job not flagged RUN_ONCE_EXPORTED")
	}
	// checking that the hook ConfigMap is kept with its note
	if !codes(kept["hook-config"])["HOOK_RESOURCE"] {
		t.Error("hook ConfigMap not flagged HOOK_RESOURCE")
	}
}

// check that an object being deleted, like a Service stuck on a finalizer, stays in the snapshot marked so the export leaves it out
// and that an object in a Namespace being deleted, without a deletionTimestamp of its own, is still dropped
func TestBeingDeleted(t *testing.T) {
	ts := metav1.Now()
	// deleting takes an object and starts its deletion
	deleting := func(o *resource.Object) *resource.Object {
		o.SetDeletionTimestamp(&ts)
		o.SetFinalizers([]string{"service.k8s.aws/resources"})
		return o
	}
	ns := deleting(obj("v1", "Namespace", "old-team", nil))
	ns.SetNamespace("")
	left := obj("v1", "ConfigMap", "leftovers", nil)
	left.SetNamespace("old-team")
	objs := []*resource.Object{deleting(obj("v1", "Service", "web", nil)), obj("v1", "Service", "api", nil), ns, left}
	// invoking Process on them, its defined in lifecycle.go
	out, findings, err := Filter{}.Process(context.Background(), objs)
	if err != nil {
		t.Fatal(err)
	}
	kept := map[string]*resource.Object{}
	for _, o := range out {
		kept[o.GetName()] = o
	}
	// checking that the deleting Service and Namespace stay marked, the live Service stays unmarked and the leftover goes
	if len(kept) != 3 || kept["leftovers"] != nil || !codes(kept["web"])[BeingDeleted] || !codes(kept["old-team"])[BeingDeleted] || codes(kept["api"])[BeingDeleted] {
		t.Fatalf("kept %v", kept)
	}
	// checking that Deleting reads the mark from the snapshot form
	if !Deleting(&snapshotv1alpha1.Resource{Findings: kept["web"].Findings}) || Deleting(&snapshotv1alpha1.Resource{}) {
		t.Error("Deleting")
	}
	// checking that every object being deleted is still counted as not exported
	var n int
	for _, f := range findings {
		if f.Code == "DELETING_SKIPPED" {
			n++
		}
	}
	if n != 3 {
		t.Errorf("DELETING_SKIPPED findings %d, want one per place (cluster scope, shop, old-team)", n)
	}
}

// check that only bare Pods with restartPolicy Never or OnFailure are flagged as running once
func TestRunOncePods(t *testing.T) {
	// going over each restartPolicy, the empty one leaves it unset
	for policy, want := range map[string]bool{"Never": true, "OnFailure": true, "Always": false, "": false} {
		o := obj("v1", "Pod", "p", nil)
		// checking if a policy was given, if so its set
		if policy != "" {
			_ = unstructured.SetNestedField(o.Object, policy, "spec", "restartPolicy")
		}
		// invoking Process on the Pod, its defined in lifecycle.go
		_, _, _ = Filter{}.Process(context.Background(), []*resource.Object{o})
		// checking if the Pod is flagged as expected
		if got := codes(o)["RUN_ONCE_EXPORTED"]; got != want {
			t.Errorf("restartPolicy %q: RUN_ONCE_EXPORTED = %v, want %v", policy, got, want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// checks the cloud_read a record turns into, its state, and that the message has no field a value could hide in

package cloudread

import (
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/reflect/protoreflect"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check the state each mix of outcomes gives
func TestState(t *testing.T) {
	call := func(o Outcome) *snapshotv1alpha1.CloudCall {
		return &snapshotv1alpha1.CloudCall{Permission: "p", Outcome: snapshotv1alpha1.CallOutcome(o), Count: 1}
	}
	for _, c := range []struct {
		name  string
		calls []*snapshotv1alpha1.CloudCall
		want  snapshotv1alpha1.CloudReadState
	}{
		{"all read", []*snapshotv1alpha1.CloudCall{call(Read), call(NotFound)}, snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_OK},
		{"one denied", []*snapshotv1alpha1.CloudCall{call(Read), call(Denied)}, snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_PARTIAL},
		{"one throttled", []*snapshotv1alpha1.CloudCall{call(Read), call(Throttled)}, snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_PARTIAL},
		{"out of time partway", []*snapshotv1alpha1.CloudCall{call(Read), call(Skipped)}, snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_PARTIAL},
		{"nothing answered", []*snapshotv1alpha1.CloudCall{call(Failed), call(Skipped)}, snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_UNREACHABLE},
		{"all denied", []*snapshotv1alpha1.CloudCall{call(Denied)}, snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_PARTIAL},
		{"no calls", nil, snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_PARTIAL},
	} {
		if got := State(c.calls); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// check that a read the inventory records as not made or failed, like an account skipped, keeps cloud_read from OK even when every call it made was answered
func TestResultCountsInventoryErrors(t *testing.T) {
	for cloud, inv := range map[string]*snapshotv1alpha1.Inventory{
		AWS:   {Aws: &snapshotv1alpha1.AwsInventory{Errors: []string{"IAM role x: not read"}}},
		Azure: {Azure: &snapshotv1alpha1.AzureInventory{Errors: []string{"federated credentials of orders: not matched"}}},
		GCP:   {Gcp: &snapshotv1alpha1.GcpInventory{Errors: []string{"IAM policy of x: not read"}}},
	} {
		var r Recorder
		r.add("p", Read, 1)
		if got := Result(&r, "setdrift-cli", cloud, "", time.Time{}, inv).GetState(); got != snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_PARTIAL {
			t.Errorf("%s with an error: %v, want PARTIAL", cloud, got)
		}
		if got := Result(&r, "setdrift-cli", cloud, "", time.Time{}, &snapshotv1alpha1.Inventory{}).GetState(); got != snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_OK {
			t.Errorf("%s without one: %v, want OK", cloud, got)
		}
	}
}

// check that the outcomes number as the proto's, so Proto maps them straight across
func TestOutcomeNumbers(t *testing.T) {
	for o, name := range map[Outcome]string{Read: "CALL_OUTCOME_READ", Denied: "CALL_OUTCOME_DENIED", Throttled: "CALL_OUTCOME_THROTTLED",
		NotFound: "CALL_OUTCOME_NOT_FOUND", Skipped: "CALL_OUTCOME_SKIPPED", Failed: "CALL_OUTCOME_FAILED"} {
		if got := snapshotv1alpha1.CallOutcome(o).String(); got != name {
			t.Errorf("outcome %d is %s, want %s", o, got, name)
		}
	}
}

// check that cloud_read has no map, bytes or free-form field, only the named strings, so no value the cloud returns can be carried in it
func TestCloudReadHoldsNoValue(t *testing.T) {
	allowed := []string{"setdrift.snapshot.v1alpha1.CloudRead.reader", "setdrift.snapshot.v1alpha1.CloudRead.cloud", "setdrift.snapshot.v1alpha1.CloudRead.identity",
		"setdrift.snapshot.v1alpha1.CloudRead.extra_access", "setdrift.snapshot.v1alpha1.CloudRead.dropped",
		"setdrift.snapshot.v1alpha1.CloudCluster.name", "setdrift.snapshot.v1alpha1.CloudCluster.location", "setdrift.snapshot.v1alpha1.CloudCluster.account",
		"setdrift.snapshot.v1alpha1.CloudCluster.issuer", "setdrift.snapshot.v1alpha1.CloudCall.permission"}
	var walk func(m protoreflect.MessageDescriptor)
	seen := map[protoreflect.FullName]bool{}
	walk = func(m protoreflect.MessageDescriptor) {
		if seen[m.FullName()] || m.FullName() == "google.protobuf.Timestamp" {
			return
		}
		seen[m.FullName()] = true
		for i := range m.Fields().Len() {
			f := m.Fields().Get(i)
			switch {
			case f.IsMap(), f.Kind() == protoreflect.BytesKind:
				t.Errorf("%s is a map or bytes", f.FullName())
			case f.Kind() == protoreflect.StringKind && !slices.Contains(allowed, string(f.FullName())):
				t.Errorf("%s is a string not on the list", f.FullName())
			case f.Kind() == protoreflect.MessageKind:
				walk(f.Message())
			}
		}
	}
	walk((&snapshotv1alpha1.CloudRead{}).ProtoReflect().Descriptor())
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

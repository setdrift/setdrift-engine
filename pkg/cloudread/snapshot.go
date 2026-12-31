// turns a cloud read's call record into the snapshot's cloud_read, so every reader of a snapshot reads one honest list

package cloudread

import (
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the readers a cloud_read names
const (
	// ReaderCLI is setdrift export --cloud
	ReaderCLI = "setdrift-cli"
)

// the clouds a cloud_read names
const (
	AWS   = "aws"
	Azure = "azure"
	GCP   = "gcp"
)

// Proto gives back the record as the snapshot's calls, sorted by permission then outcome
// the outcomes are numbered as the proto's CallOutcome, so each maps straight across
func (r *Recorder) Proto() []*snapshotv1alpha1.CloudCall {
	var out []*snapshotv1alpha1.CloudCall
	// going through the counts, already sorted
	for _, c := range r.Calls() {
		out = append(out, &snapshotv1alpha1.CloudCall{Permission: c.Permission, Outcome: snapshotv1alpha1.CallOutcome(c.Outcome), Count: c.Count})
	}
	return out
}

// State takes a record and gives back how the read went as a whole
// every call answered, or answered not found, is OK, no call answered at all with some failing or not made is UNREACHABLE, anything else is PARTIAL
func State(calls []*snapshotv1alpha1.CloudCall) snapshotv1alpha1.CloudReadState {
	read, short, unreached := false, false, false
	// going through the calls for what each outcome says
	for _, c := range calls {
		// checking the outcome
		switch c.Outcome {
		case snapshotv1alpha1.CallOutcome_CALL_OUTCOME_READ, snapshotv1alpha1.CallOutcome_CALL_OUTCOME_NOT_FOUND:
			read = true
		case snapshotv1alpha1.CallOutcome_CALL_OUTCOME_FAILED, snapshotv1alpha1.CallOutcome_CALL_OUTCOME_SKIPPED:
			short, unreached = true, true
		default:
			short = true
		}
	}
	switch {
	case !read && unreached:
		return snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_UNREACHABLE
	case short || !read:
		return snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_PARTIAL
	}
	return snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_OK
}

// Result takes the record, the reader, the cloud, the identity read as, the read's time and the inventory the read filled, and gives back the snapshot's cloud_read
func Result(r *Recorder, reader, cloud, identity string, at time.Time, inv *snapshotv1alpha1.Inventory) *snapshotv1alpha1.CloudRead {
	calls := r.Proto()
	// invoking State and ClusterOf, theyre defined above and below
	state := State(calls)
	// checking if the inventory records a read that failed or wasnt made, like an account skipped or an issuer unknown, if so the read wasnt whole
	// some of those make no call to count, so the calls alone could say OK
	if state == snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_OK && len(errorsOf(cloud, inv)) > 0 {
		state = snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_PARTIAL
	}
	return &snapshotv1alpha1.CloudRead{Reader: reader, ReadAt: timestamppb.New(at), Cloud: cloud, Identity: identity,
		State: state, Calls: calls, Cluster: ClusterOf(cloud, inv)}
}

// errorsOf takes the cloud and the inventory a read filled, and gives back what the read recorded as not read
func errorsOf(cloud string, inv *snapshotv1alpha1.Inventory) []string {
	// checking which cloud's inventory to read
	switch cloud {
	case AWS:
		return inv.GetAws().GetErrors()
	case Azure:
		return inv.GetAzure().GetErrors()
	case GCP:
		return inv.GetGcp().GetErrors()
	}
	return nil
}

// ClusterOf takes the cloud and the inventory a read filled, and gives back the cluster as the cloud named it
// on GKE the issuer is the form Google gives a cluster's ServiceAccount tokens, the cluster's own URL
func ClusterOf(cloud string, inv *snapshotv1alpha1.Inventory) *snapshotv1alpha1.CloudCluster {
	// checking which cloud's inventory to read
	switch cloud {
	case AWS:
		if a := inv.GetAws(); a != nil {
			return &snapshotv1alpha1.CloudCluster{Name: a.ClusterName, Location: a.Region, Account: a.AccountId, Issuer: a.OidcIssuer}
		}
	case Azure:
		if a := inv.GetAzure(); a != nil {
			return &snapshotv1alpha1.CloudCluster{Name: a.ClusterName, Location: a.Location, Account: a.SubscriptionId, Issuer: a.OidcIssuer}
		}
	case GCP:
		if g := inv.GetGcp(); g != nil {
			return &snapshotv1alpha1.CloudCluster{Name: g.ClusterName, Location: g.Location, Account: g.ProjectId,
				Issuer: "https://container.googleapis.com/v1/projects/" + g.ProjectId + "/locations/" + g.Location + "/clusters/" + g.ClusterName}
		}
	}
	return nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

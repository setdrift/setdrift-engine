// checks that a value too long to keep, or holding a credential shape, is dropped from a cloud read with its path kept

package cloudread

import (
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check a long IAM condition and a key typed into a role's trust are dropped, and the rest kept
func TestScrub(t *testing.T) {
	long := strings.Repeat("a", MaxValue+1)
	key := "AKIA" + "IOSFODNN7EXAMPLE"
	snap := &snapshotv1alpha1.Snapshot{Inventory: &snapshotv1alpha1.Inventory{
		Aws: &snapshotv1alpha1.AwsInventory{ClusterName: "shop", IamRoles: []*snapshotv1alpha1.IamRole{{Arn: "arn:aws:iam::111122223333:role/shop",
			Statements: []*snapshotv1alpha1.PolicyStatement{{Effect: "Allow", Condition: long, Actions: []string{"s3:ListBucket", "aws_access_key_id=" + key}}}}}},
		CloudRead: &snapshotv1alpha1.CloudRead{Cloud: AWS}}}
	Scrub(snap)
	st := snap.Inventory.Aws.IamRoles[0].Statements[0]
	if st.Condition != "" || st.Actions[1] != "" || st.Actions[0] != "s3:ListBucket" || snap.Inventory.Aws.ClusterName != "shop" {
		t.Errorf("statement %v", st)
	}
	want := "inventory.aws.iam_roles[0].statements[0].actions[1],inventory.aws.iam_roles[0].statements[0].condition"
	if got := strings.Join(snap.Inventory.CloudRead.Dropped, ","); got != want {
		t.Errorf("dropped %s, want %s", got, want)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// checks how the agent adds the cloud read to its snapshots: off says so on a cloud cluster, a collector never adds it, and a read on adds its state

package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"setdrift.io/setdrift-engine/pkg/cloudread"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// lastFile reads back the one snapshot written to dir
func lastFile(t *testing.T, dir string) *snapshotv1alpha1.Snapshot {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "*.pb.zst"))
	if len(files) != 1 {
		t.Fatalf("%d snapshots", len(files))
	}
	raw, _ := os.ReadFile(files[0])
	body, err := snapshot.Decompress(raw)
	if err != nil {
		t.Fatal(err)
	}
	s, err := snapshot.Unmarshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// check each case on an EKS cluster's nodes
func TestAgentCloudRead(t *testing.T) {
	for _, c := range []struct {
		name      string
		collector bool
		cloud     *cloudread.Inline
		want      snapshotv1alpha1.CloudReadState
	}{
		{name: "off", want: snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_DISABLED},
		{name: "collector", collector: true},
		{name: "on, no identity", cloud: &cloudread.Inline{Provider: cloudread.AWS, Cluster: cloudread.Cluster{Name: "shop", Location: "us-east-2"},
			Env: func(string) string { return "" }}, want: snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_NO_IDENTITY},
	} {
		out := t.TempDir()
		a, _ := newTestAgent(t, DirDestination{Dir: out})
		a.Collector, a.Cloud = c.collector, c.cloud
		a.Capturer.providerIDs = []string{"aws:///us-east-2a/i-0abc"}
		a.Snapshot(context.Background(), true)
		a.Drain(context.Background())
		got := lastFile(t, out).GetInventory().GetCloudRead()
		if got.GetState() != c.want {
			t.Errorf("%s: cloud_read %v, want %v", c.name, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

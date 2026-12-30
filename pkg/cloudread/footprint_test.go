// measures what one EKS cloud read allocates and what it keeps between reads, at cluster sizes from small to large, against the fake cloud
// run with go test -run TestFootprint -v ./pkg/cloudread, the numbers size the agent's memory request

package cloudread

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// sized gives back a snapshot with n ServiceAccounts, each naming its own IRSA role, and n EBS volumes
func sized(n int) *snapshotv1alpha1.Snapshot {
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{}, Inventory: &snapshotv1alpha1.Inventory{}}
	for i := range n {
		name := "app-" + strconv.Itoa(i)
		s.Resources = append(s.Resources, &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ServiceAccount", Namespace: "shop", Name: name,
			ManifestJson: `{"metadata":{"name":"` + name + `","namespace":"shop","annotations":{"eks.amazonaws.com/role-arn":"arn:aws:iam::111122223333:role/` + name + `"}}}`})
		s.Inventory.Volumes = append(s.Inventory.Volumes, &snapshotv1alpha1.Volume{VolumeHandle: fmt.Sprintf("vol-%017d", i)})
	}
	return s
}

// check the read's memory at each size, skipped unless SETDRIFT_FOOTPRINT is set, since it measures rather than tests
func TestFootprint(t *testing.T) {
	if os.Getenv("SETDRIFT_FOOTPRINT") == "" {
		t.Skip("set SETDRIFT_FOOTPRINT=1 to measure")
	}
	for _, n := range []int{100, 1000, 10000} {
		f := newFake()
		f.calls = &atomic.Int32{}
		r := awsReader(t, f, issuer)
		snap := sized(n)
		var before, after, kept runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		r.Apply(context.Background(), snap, nil, Now)
		runtime.ReadMemStats(&after)
		snap = nil
		runtime.GC()
		runtime.ReadMemStats(&kept)
		t.Logf("%5d ServiceAccounts and volumes: %4d calls, %6.1f MiB allocated by the read, %6.1f MiB kept between reads (cache %d answers)",
			n, f.calls.Load(), float64(after.TotalAlloc-before.TotalAlloc)/(1<<20), float64(int64(kept.HeapAlloc)-int64(before.HeapAlloc))/(1<<20), r.last.cache.Len())
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests what a disk of one size gives, by its base, rate and most

package capability

import "testing"

// check that a disk's IOPS and throughput are its base plus its rate a GiB, capped at the most, and that writes count above reads only on the source
// pd-standard's 0.75 read and 1.5 write IOPS a GiB, 7,500 and 15,000 at most, https://docs.cloud.google.com/compute/docs/disks/performance read 2026-12-29
func TestDiskSizeGives(t *testing.T) {
	d := DiskSize{UpToGi: 65536, IOPSPerGi: 0.75, ThroughputPerGi: 0.12, MaxIOPS: 7500, MaxThroughput: 400, WriteIOPSPerGi: 1.5, MaxWriteIOPS: 15000}
	for _, c := range []struct {
		gi, iops, thr int
		source        bool
	}{
		{1000, 750, 120, false},
		{1000, 1500, 120, true},
		{20000, 7500, 400, false},
		{20000, 15000, 400, true},
	} {
		iops, thr, iok, tok := d.Gives(c.gi, c.source)
		if iops != c.iops || thr != c.thr || !iok || !tok {
			t.Errorf("%d GiB, source %v: %d IOPS, %d MiB/s", c.gi, c.source, iops, thr)
		}
	}
	// a size with neither a number nor a rate is one the cloud doesn't say
	if _, _, _, tok := (DiskSize{UpToGi: 333, IOPSPerGi: 3}).Gives(250, true); tok {
		t.Error("throughput said")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

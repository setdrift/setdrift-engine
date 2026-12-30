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
	// pd-balanced's shared 3,000 IOPS and 140 MiB/s count on the source only, its rate rounded up there and down on the target, and pd-standard's reads' 1,200 MiB/s, its writes' 400 on the target, https://docs.cloud.google.com/compute/docs/disks/performance read 2026-12-29
	b := DiskSize{UpToGi: 65536, IOPSPerGi: 6, MaxIOPS: 80000, ThroughputPerGi: 0.28, MaxThroughput: 1200, SharedIOPS: 3000, SharedThroughput: 140}
	if iops, thr, _, _ := b.Gives(10, true); iops != 3060 || thr != 143 {
		t.Errorf("pd-balanced as the source %d IOPS, %d MiB/s", iops, thr)
	}
	if iops, thr, _, _ := b.Gives(10, false); iops != 60 || thr != 2 {
		t.Errorf("pd-balanced as the target %d IOPS, %d MiB/s", iops, thr)
	}
	d.MaxReadThroughput = 1200
	if _, thr, _, _ := d.Gives(20000, true); thr != 1200 {
		t.Errorf("pd-standard reads %d MiB/s", thr)
	}
	if _, thr, _, _ := d.Gives(20000, false); thr != 400 {
		t.Errorf("pd-standard writes %d MiB/s", thr)
	}
	// gp2's "up to" 128 MiB/s isn't known on the target
	if _, _, _, tok := (DiskSize{UpToGi: 170, IOPSPerGi: 3, Throughput: 128, ThroughputUpTo: true}).Gives(100, false); tok {
		t.Error("up-to throughput known on the target")
	}
	// a size with neither a number nor a rate is one the cloud doesn't say
	if _, _, _, tok := (DiskSize{UpToGi: 333, IOPSPerGi: 3}).Gives(250, true); tok {
		t.Error("throughput said")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

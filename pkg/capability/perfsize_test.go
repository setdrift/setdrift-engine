// tests the limits a class's performance puts on a disk of one size, and the throughput a disk gets from its IOPS

package capability

import "testing"

// check that the most IOPS a disk takes go by its size, io2's 1,000 a GiB, gp3's 500 above its 3,000 baseline, Hyperdisk Balanced's 500 a GiB below its baseline too, Premium SSD v2's baseline at 6 GiB
// https://docs.aws.amazon.com/ebs/latest/userguide/provisioned-iops.html, https://docs.cloud.google.com/compute/docs/disks/hd-types/hyperdisk-balanced,
// https://learn.microsoft.com/azure/virtual-machines/disks-types#premium-ssd-v2-performance read 2026-12-29
func TestMaxIOPSAt(t *testing.T) {
	io2 := &Performance{MaxIOPS: 256000, MaxIOPSPerGi: 1000}
	gp3 := &Performance{MaxIOPS: 80000, BaseIOPS: 3000, MaxIOPSPerGi: 500}
	hdb := &Performance{MaxIOPS: 160000, BaseIOPS: 3000, MaxIOPSPerGi: 500, BaseIOPSByGi: true}
	v2 := &Performance{MaxIOPS: 80000, BaseIOPS: 3000, MaxIOPSPerGi: 500, RateAboveGi: 6}
	for _, c := range []struct {
		name     string
		pf       *Performance
		gi, want int
	}{
		{"io2 64Gi", io2, 64, 64000},
		{"io2 300Gi", io2, 300, 256000},
		{"io2 unknown size", io2, 0, 256000},
		{"gp3 1Gi", gp3, 1, 3000},
		{"gp3 100Gi", gp3, 100, 50000},
		{"Hyperdisk Balanced 4Gi", hdb, 4, 2000},
		{"Hyperdisk Balanced 5Gi", hdb, 5, 2500},
		{"Hyperdisk Balanced 160Gi", hdb, 160, 80000},
		{"Hyperdisk Balanced 400Gi", hdb, 400, 160000},
		{"Premium SSD v2 6Gi", v2, 6, 3000},
		{"Premium SSD v2 7Gi", v2, 7, 3500},
	} {
		if got := c.pf.MaxIOPSAt(c.gi); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
	if got := hdb.BaseIOPSAt(4); got != 2000 {
		t.Errorf("Hyperdisk Balanced's baseline at 4 GiB %d", got)
	}
	if got := gp3.BaseIOPSAt(1); got != 3000 {
		t.Errorf("gp3's baseline at 1 GiB %d", got)
	}
}

// check the throughput a disk gets from its IOPS, io2's 0.256 MiB/s an IOPS up to 4,000, io1's 0.25 up to 500 to 32,000 IOPS and 16 KiB an IOPS above, 1,000 at most
// https://docs.aws.amazon.com/ebs/latest/userguide/provisioned-iops.html read 2026-12-29
func TestThroughputFor(t *testing.T) {
	io2 := &Performance{ThroughputByIOPS: []IOPSThroughput{{UpToIOPS: 256000, PerIOPS: 0.256, Max: 4000}}}
	io1 := &Performance{ThroughputByIOPS: []IOPSThroughput{{UpToIOPS: 32000, PerIOPS: 0.25, Max: 500}, {UpToIOPS: 64000, PerIOPS: 0.015625, Max: 1000}}}
	for _, c := range []struct {
		name   string
		pf     *Performance
		iops   int
		source bool
		want   int
		ok     bool
	}{
		{"io2 3000", io2, 3000, false, 768, true},
		{"io2 16000", io2, 16000, false, 4000, true},
		{"io2 1001 target rounds down", io2, 1001, false, 256, true},
		{"io2 1001 source rounds up", io2, 1001, true, 257, true},
		{"io1 1000", io1, 1000, false, 250, true},
		{"io1 3000", io1, 3000, false, 500, true},
		{"io1 48000", io1, 48000, false, 750, true},
		{"io1 64000", io1, 64000, false, 1000, true},
		{"io1 above its steps", io1, 70000, false, 0, false},
		{"none from IOPS", &Performance{}, 3000, false, 0, false},
	} {
		got, ok := c.pf.ThroughputFor(c.iops, c.source)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: %d %v, want %d %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

// check the least IOPS a disk takes set, Hyperdisk Extreme's 128 and 2 a GiB, and Hyperdisk Balanced's 3,000 from 6 GiB, its fixed 2,000 at 4 GiB,
// and Hyperdisk Balanced's default by size, 6 x GiB + 3,000 IOPS and MIN(2,400, 1.5 x GiB + 140) MiB/s above 6 GiB
// https://docs.cloud.google.com/compute/docs/disks/hd-types/hyperdisk-extreme, https://docs.cloud.google.com/compute/docs/disks/hd-types/hyperdisk-balanced read 2026-12-29
func TestMinIOPSAndDefault(t *testing.T) {
	hde := &Performance{MinIOPS: 128, MinIOPSPerGi: 2}
	hdb := &Performance{MaxIOPS: 160000, MaxThroughput: 2400, BaseIOPS: 3000, BaseThroughput: 140, MaxIOPSPerGi: 500, BaseIOPSByGi: true, DefaultIOPSPerGi: 6, DefaultThroughputPerGi: 1.5, DefaultAboveGi: 6}
	for _, c := range []struct {
		name     string
		pf       *Performance
		gi, want int
	}{
		{"Hyperdisk Extreme 64Gi", hde, 64, 128},
		{"Hyperdisk Extreme 1000Gi", hde, 1000, 2000},
		{"Hyperdisk Extreme unknown size", hde, 0, 128},
		{"Hyperdisk Balanced 4Gi", hdb, 4, 2000},
		{"Hyperdisk Balanced 100Gi", hdb, 100, 3000},
	} {
		if got := c.pf.MinIOPSAt(c.gi); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
	for _, c := range []struct {
		gi, iops, thr int
		ok            bool
	}{
		{5, 2500, 140, false},
		{6, 3000, 140, false},
		{100, 3600, 290, true},
		{30000, 160000, 2400, true},
	} {
		if iops, thr, ok := hdb.DefaultAt(c.gi); iops != c.iops || thr != c.thr || ok != c.ok {
			t.Errorf("default at %d GiB: %d %d %v", c.gi, iops, thr, ok)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests that --mode source-floor checks its floor on the class it writes, so a class kept in several zones is never one below the source's IOPS, throughput or baseline,
// and that the zone decision's multi-az answer lists the target's way by hand, with its caveats, like AKS's ZRS disks

package translate

import (
	"fmt"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// translateWith is translateObjs with a capability map the test changed
func translateWith(t *testing.T, m *capability.Map, from, to platform.Distribution, earlier []Decision, src Source, docs ...string) *Result {
	t.Helper()
	var objs []*unstructured.Unstructured
	for _, d := range docs {
		objs = append(objs, u(t, d))
	}
	r, err := Translate(objs, from, to, m, earlier, src)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// answerZone takes a result and gives back its decision for the feature with the choice made, failing the test when its not asked
func answerZone(t *testing.T, r *Result, feature, choice string) []Decision {
	t.Helper()
	d := decisionFor(r, feature)
	if d == nil {
		t.Fatalf("%s not asked: %+v", feature, r.Decisions)
	}
	c := *d
	c.Choose = choice
	return []Decision{c}
}

// gkeClass writes a GKE StorageClass by its name and parameters
func gkeClass(name, params string) string {
	return fmt.Sprintf("apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: %s}\nprovisioner: pd.csi.storage.gke.io\nparameters: {%s}", name, params)
}

// zoneClassParams gives back the parameters a translation writes on a class, nil when it writes none
func zoneClassParams(r *Result, name string) map[string]any {
	p := patchFor(r, "StorageClass", name)
	if p == nil || opAt(p, "/parameters") == nil {
		return nil
	}
	return opAt(p, "/parameters").Value.(map[string]any)
}

// withAKSRedundant gives back the capability map with AKS's disk tiers given the ZRS classes round 9 wrote, which take no IOPS and have no baseline in the data
func withAKSRedundant(t *testing.T) *capability.Map {
	m := load(t)
	st := m.For(platform.AKS).Translate.Storage
	for i := range st {
		switch st[i].Tier {
		case "general-ssd":
			st[i].Redundant = &capability.StorageClass{Provisioner: "disk.csi.azure.com", Parameters: map[string]string{"skuName": "StandardSSD_ZRS"}}
		case "premium-ssd":
			st[i].Redundant = &capability.StorageClass{Provisioner: "disk.csi.azure.com", Parameters: map[string]string{"skuName": "Premium_ZRS"}}
		}
	}
	return m
}

// check that a GKE class kept in several zones, regional or Hyperdisk Balanced High Availability, with its IOPS and throughput or none, is written as Premium SSD v2 at the source's floor on AKS under source-floor, and its zones asked
// AKS's ZRS disks set their performance by size and exist only in regions with zones, so they're never written for it, and multi-az names them as the way by hand with both caveats
func TestSourceFloorZonesToAKS(t *testing.T) {
	cases := []struct {
		name, params, iops, zrs, notZRS string
	}{
		{"regional", "type: pd-balanced, replication-type: regional-pd", "3000", "StandardSSD_ZRS or Premium_ZRS", ""},
		{"hdha", "type: hyperdisk-balanced-high-availability", "3000", "StandardSSD_ZRS or Premium_ZRS", ""},
		{"hdhafast", "type: hyperdisk-balanced-high-availability, provisioned-iops-on-create: \"20000\", provisioned-throughput-on-create: 600Mi", "20000", "StandardSSD_ZRS or Premium_ZRS", ""},
		{"ssd", "type: pd-ssd, replication-type: regional-pd", "3000", "skuName Premium_ZRS", "StandardSSD_ZRS"},
	}
	for _, m := range []*capability.Map{load(t), withAKSRedundant(t)} {
		for _, c := range cases {
			cls := gkeClass(c.name, c.params)
			r := translateWith(t, m, platform.GKE, platform.AKS, nil, Source{Mode: ModeSourceFloor}, cls, claimOf(c.name, "10Gi"))
			p := zoneClassParams(r, c.name)
			if p == nil || p["skuName"] != "PremiumV2_LRS" || p["DiskIOPSReadWrite"] != c.iops || decisionFor(r, "storage-floor/"+c.name) != nil {
				t.Errorf("%s: %+v %+v", c.name, p, r.Decisions)
			}
			// the zones are asked, never taken to ZRS
			earlier := answerZone(t, r, "zone-redundancy/"+c.name, MultiAZ)
			if d := decisionFor(r, "zone-redundancy/"+c.name); !strings.Contains(d.What, c.zrs) || !strings.Contains(d.What, "availability zones") {
				t.Errorf("%s: %s", c.name, d.What)
			}
			r = translateWith(t, m, platform.GKE, platform.AKS, earlier, Source{Mode: ModeSourceFloor}, cls, claimOf(c.name, "10Gi"))
			n := notes(r)
			if !strings.Contains(n, "ZONE REDUNDANCY BY HAND") || !strings.Contains(n, c.zrs) || !strings.Contains(n, "set their performance by size") && !strings.Contains(n, "sets its performance by size") || !lostFor(r, c.name) {
				t.Errorf("%s multi-az: %s %+v", c.name, n, r.Lost)
			}
			if c.notZRS != "" && strings.Contains(n, c.notZRS) {
				t.Errorf("%s names %s: %s", c.name, c.notZRS, n)
			}
			if l := r.Lost[len(r.Lost)-1]; !strings.Contains(l.ToDo, "ZRS") {
				t.Errorf("%s: %+v", c.name, l)
			}
		}
	}
}

// check that GKE's regional classes are written under source-floor only for a source that asks no more than their baseline, 3,000 IOPS and 140 MiB/s for pd-balanced, 6,000 and 240 for pd-ssd, since they take neither from a StorageClass
// a source that asks more keeps the class at its floor, on Hyperdisk, and its zones are asked
func TestSourceFloorRegionalBaseline(t *testing.T) {
	cases := []struct {
		name, params string
		regional     bool
		typ          string
	}{
		{"gp3", "type: gp3", true, "pd-balanced"},
		{"gp3base", "type: gp3, iops: \"3000\", throughput: \"125\"", true, "pd-balanced"},
		{"gp3fast", "type: gp3, iops: \"6000\"", false, ""},
		{"gp3wide", "type: gp3, throughput: \"250\"", false, ""},
		// GKE's pd-ssd takes no IOPS, so io2's carry on Hyperdisk Extreme, which has no regional form
		{"io2", "type: io2, iops: \"3000\"", false, ""},
		{"io2none", "type: io2", true, "pd-ssd"},
	}
	for _, c := range cases {
		cls := "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: " + c.name + "}\nprovisioner: ebs.csi.aws.com\nparameters: {" + c.params + ", configurationType: multi-az-1}"
		r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{Mode: ModeSourceFloor}, cls)
		p := zoneClassParams(r, c.name)
		d := decisionFor(r, "zone-redundancy/"+c.name)
		if p == nil || (p["replication-type"] == "regional-pd") != c.regional || (d == nil) != c.regional || (c.regional && p["type"] != c.typ) {
			t.Errorf("%s: %+v %+v", c.name, p, r.Decisions)
		}
		// what the regional class gives anyway is said as its baseline, never as a setting to make by hand or one it reads another way
		if c.regional && strings.Contains(notes(r), "StorageClass "+c.name+" sets") {
			t.Errorf("%s: %s", c.name, notes(r))
		}
		if why := strings.Join(patchFor(r, "StorageClass", c.name).Why, " "); c.name == "gp3base" && (!strings.Contains(why, "iops 3000 is within GKE's baseline of 3000, so the disk stays at it") || !strings.Contains(why, "throughput 125 is within GKE's baseline of 140")) {
			t.Errorf("%s: %s", c.name, why)
		}
	}
}

// check that every place source-floor writes a redundant class checks the floor on it: a class named in the input, a built-in claims name and the source's default class
// GKE's regional classes without their performance in the data, or with a baseline below the source's, hold no floor, so an AKS source, whose Standard SSD class reads at 3,000 IOPS, asks about its zones on each
func TestSourceFloorRedundantGuard(t *testing.T) {
	// without the performance in the data, or with a baseline below the source's, like a small Standard SSD disk's 500 IOPS and 60 MB/s
	var low []*capability.Map
	for _, pf := range []*capability.Performance{nil, {BaseIOPS: 500, BaseThroughput: 60}} {
		m := load(t)
		st := m.For(platform.GKE).Translate.Storage
		for i := range st {
			st[i].RedundantPerformance = pf
		}
		low = append(low, m)
	}
	src := zoned(ModeSourceFloor)
	zrs := "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: zrs}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: StandardSSD_ZRS}"
	for _, c := range []struct {
		what, feature string
		docs          []string
	}{
		{"exported", "zone-redundancy/zrs", []string{zrs, claimOf("zrs", "10Gi")}},
		{"built-in", "zone-redundancy/managed-csi", []string{claimOf("managed-csi", "10Gi")}},
		{"default", "zone-redundancy/default", []string{shopDB}},
	} {
		// with the baseline, a regional class is written and nothing asked
		r := translateObjs(t, platform.AKS, platform.GKE, nil, src, c.docs...)
		if decisionFor(r, c.feature) != nil {
			t.Errorf("%s with the baseline: %+v", c.what, r.Decisions)
		}
		// without it, the zones are asked and no regional class is written
		for i, m := range low {
			r = translateWith(t, m, platform.AKS, platform.GKE, nil, src, c.docs...)
			if decisionFor(r, c.feature) == nil || regionalAdded(r) {
				t.Errorf("%s, map %d: %+v %+v", c.what, i, r.Decisions, r.Added)
			}
			if p := zoneClassParams(r, "zrs"); p != nil && p["replication-type"] == "regional-pd" {
				t.Errorf("%s, map %d: written regional %+v", c.what, i, p)
			}
		}
	}
}

// regionalAdded tells if the translation adds a StorageClass that keeps its disks in several zones
func regionalAdded(r *Result) bool {
	for _, o := range r.Added {
		if p, _ := o.Object["parameters"].(map[string]any); o.GetKind() == "StorageClass" && p["replication-type"] == "regional-pd" {
			return true
		}
	}
	return false
}

// check holdsFloor against a class that takes IOPS and throughput, one that gives a baseline only, and one with neither
func TestHoldsFloor(t *testing.T) {
	gp3 := &capability.StorageTier{Performance: &capability.Performance{IOPS: "iops", Throughput: "throughput", MaxIOPS: 80000, MaxThroughput: 2000, BaseIOPS: 3000, BaseThroughput: 125}}
	azure := &capability.StorageTier{Performance: &capability.Performance{IOPS: "DiskIOPSReadWrite", Throughput: "DiskMBpsReadWrite", ThroughputDecimal: true, MaxIOPS: 80000, MaxThroughput: 2000, BaseIOPS: 3000, BaseThroughput: 125}}
	regional := &capability.StorageTier{Performance: &capability.Performance{BaseIOPS: 3000, BaseThroughput: 140}}
	none := &capability.StorageTier{}
	io2 := &capability.StorageTier{Performance: &capability.Performance{IOPS: "iops", MaxIOPS: 256000}}
	for _, c := range []struct {
		what      string
		src, tt   *capability.StorageTier
		iops, thr int
		want      bool
	}{
		{"takes the IOPS", gp3, azure, 20000, 600, true},
		{"above its maximum", gp3, azure, 90000, 0, false},
		{"within the baseline", gp3, regional, 3000, 140, true},
		{"above the baseline IOPS", gp3, regional, 3001, 0, false},
		{"above the baseline throughput", gp3, regional, 0, 141, false},
		{"the source's baseline, none set", gp3, regional, 0, 0, true},
		{"the source's baseline in MB/s", azure, regional, 0, 0, true},
		{"a throughput in MB/s within the baseline in MiB/s", azure, regional, 0, 146, true},
		{"a throughput in MB/s above the baseline in MiB/s", azure, regional, 0, 147, false},
		{"no baseline, none set", gp3, none, 0, 0, false},
		{"no baseline, IOPS set", gp3, none, 3000, 0, false},
		{"a source with no baseline", io2, none, 0, 0, true},
		{"the source's baseline above the target's", gp3, &capability.StorageTier{Performance: &capability.Performance{BaseIOPS: 500, BaseThroughput: 60}}, 0, 0, false},
		{"the source's baseline IOPS above the target's", gp3, &capability.StorageTier{Performance: &capability.Performance{BaseIOPS: 500, BaseThroughput: 200}}, 0, 0, false},
		{"the source's baseline throughput above the target's", gp3, &capability.StorageTier{Performance: &capability.Performance{BaseIOPS: 3000, BaseThroughput: 60}}, 0, 0, false},
		{"the source's baseline IOPS, throughput set", gp3, &capability.StorageTier{Performance: &capability.Performance{BaseIOPS: 500, BaseThroughput: 200}}, 0, 150, false},
	} {
		if got := holdsFloor(c.src, c.tt, c.iops, c.thr); got != c.want {
			t.Errorf("%s: %v", c.what, got)
		}
	}
}

// check that source-floor raises the tier, or asks, when the target's class can't take or give the baseline a source disk got with nothing set
// no table has such a pair today, so EKS's gp3 is made to take no throughput: a GKE Hyperdisk Balanced class's 140 MiB/s baseline is then more than gp3's 125, and nothing it writes can set it
func TestFloorTierBaseline(t *testing.T) {
	m := load(t)
	st := m.For(platform.EKS).Translate.Storage
	for i := range st {
		if st[i].Performance != nil {
			p := *st[i].Performance
			p.Throughput = ""
			st[i].Performance = &p
		}
	}
	r := translateWith(t, m, platform.GKE, platform.EKS, nil, Source{Mode: ModeSourceFloor}, gkeClass("fast", "type: hyperdisk-balanced"))
	if d := decisionFor(r, "storage-floor/fast"); d == nil || !strings.Contains(d.What, "has a floor of 3000 IOPS and throughput 140 MiB/s, its baseline with neither set") {
		t.Errorf("%+v", r.Decisions)
	}
	// and the real gp3 takes it, so it's written at 140 and nothing is asked
	r = translateObjs(t, platform.GKE, platform.EKS, nil, Source{Mode: ModeSourceFloor}, gkeClass("fast", "type: hyperdisk-balanced"))
	if p := zoneClassParams(r, "fast"); decisionFor(r, "storage-floor/fast") != nil || p["throughput"] != "140" {
		t.Errorf("%+v %+v", p, r.Decisions)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

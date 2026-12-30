// tests that --mode source-floor checks its floor on the class it writes, so a class kept in several zones is never one below the source's IOPS, throughput or baseline,
// and that the zone decision's multi-az answer lists the target's way by hand, with its caveats, like AKS's ZRS disks

package translate

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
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

// zonedAKS gives back src with a target profile naming AKS's zones, so AKS's classes are Premium SSD v2 and Ultra Disk, which attach only to VMs in a zone in most regions, not Premium SSD
func zonedAKS(src Source) Source {
	if src.Profile == nil {
		src.Profile = &targetprofile.Profile{Target: targetprofile.Target{Platform: "aks"}}
	} else {
		cp := *src.Profile
		src.Profile = &cp
	}
	src.Profile.Target.Zones = []string{"1", "2", "3"}
	return src
}

// check that a GKE class kept in several zones, regional or Hyperdisk Balanced High Availability, with its IOPS and throughput or none, is written as Premium SSD v2 at the source's floor on AKS under source-floor, and its zones asked
// AKS's ZRS disks set their performance by size and exist only in regions with zones, so they're never written for it, and multi-az names them as the way by hand with both caveats
func TestSourceFloorZonesToAKS(t *testing.T) {
	cases := []struct {
		name, params, size, iops, zrs, notZRS string
	}{
		// a 10 GiB pd-balanced counts as up to its shared 3,000 and 6 a GiB, and Hyperdisk Balanced High Availability with none set gets 3,000 and 6 a GiB above 6 GiB
		{"regional", "type: pd-balanced, replication-type: regional-pd", "10Gi", "3060", "StandardSSD_ZRS or Premium_ZRS", ""},
		{"hdha", "type: hyperdisk-balanced-high-availability", "10Gi", "3060", "StandardSSD_ZRS or Premium_ZRS", ""},
		// Premium SSD v2 takes 500 IOPS a GiB, so 20,000 need a 40 GiB claim
		{"hdhafast", "type: hyperdisk-balanced-high-availability, provisioned-iops-on-create: \"20000\", provisioned-throughput-on-create: 600Mi", "40Gi", "20000", "StandardSSD_ZRS or Premium_ZRS", ""},
		// a 20 GiB pd-ssd counts as up to its shared 6,000 and 30 a GiB
		{"ssd", "type: pd-ssd, replication-type: regional-pd", "20Gi", "6600", "skuName Premium_ZRS", "StandardSSD_ZRS"},
	}
	for _, m := range []*capability.Map{load(t), withAKSRedundant(t)} {
		for _, c := range cases {
			cls := gkeClass(c.name, c.params)
			r := translateWith(t, m, platform.GKE, platform.AKS, nil, zonedAKS(Source{Mode: ModeSourceFloor}), cls, claimOf(c.name, c.size))
			p := zoneClassParams(r, c.name)
			if p == nil || p["skuName"] != "PremiumV2_LRS" || p["DiskIOPSReadWrite"] != c.iops || decisionFor(r, "storage-floor/"+c.name) != nil {
				t.Errorf("%s: %+v %+v", c.name, p, r.Decisions)
			}
			// the zones are asked, never taken to ZRS
			earlier := answerZone(t, r, "zone-redundancy/"+c.name, MultiAZ)
			if d := decisionFor(r, "zone-redundancy/"+c.name); !strings.Contains(d.What, c.zrs) || !strings.Contains(d.What, "availability zones") {
				t.Errorf("%s: %s", c.name, d.What)
			}
			r = translateWith(t, m, platform.GKE, platform.AKS, earlier, zonedAKS(Source{Mode: ModeSourceFloor}), cls, claimOf(c.name, c.size))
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
		// pd-ssd gives 6,000 and 240 with nothing set, more than pd-balanced is sure of
		{"gp3ssd", "type: gp3, iops: \"6000\"", true, "pd-ssd"},
		{"gp3fast", "type: gp3, iops: \"8000\"", false, ""},
		{"gp3wide", "type: gp3, throughput: \"250\"", false, ""},
		// GKE's pd-ssd takes no IOPS, so more than its baseline carries on Hyperdisk Extreme, which has no regional form
		// io2's throughput follows its IOPS, 0.256 MiB/s each, so 900 give 230 MiB/s, within pd-ssd's 240, and 3,000 give 768, more
		{"io2", "type: io2, iops: \"900\"", true, "pd-ssd"},
		{"io2wide", "type: io2, iops: \"3000\"", false, ""},
		{"io2fast", "type: io2, iops: \"8000\"", false, ""},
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
			p.Throughput, p.PerIOPS = "", nil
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

// check what's said where a written value may not be kept or isn't taken: GKE's dynamic class on a node without Hyperdisk in every mode, and GKE's pd-ssd and EKS's io2
func TestFloorNotes(t *testing.T) {
	const e2 = "like E2, the disk comes out as pd-balanced"
	gp3 := func(params string) string {
		return "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: ebs.csi.aws.com\nparameters: {" + params + "}"
	}
	// under match the dynamic class takes it and says what E2 gives, under source-floor Hyperdisk Extreme holds it, its throughput following its IOPS
	for _, mode := range []string{ModeMatch, ModeSourceFloor} {
		// invoking translateObjs for the class on GKE, its defined in misshapen_test.go
		r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{Mode: mode}, gp3("type: gp3, iops: \"16000\""))
		typ := zoneClassParams(r, "fast")["type"]
		if decisionFor(r, "storage-floor/fast") != nil || strings.Contains(notes(r), e2) != (mode == ModeMatch) || (typ == "hyperdisk-extreme") != (mode == ModeSourceFloor) {
			t.Errorf("%s: %q %+v %v", mode, notes(r), r.Decisions, typ)
		}
	}
	// within pd-balanced's baseline nothing is written, so nothing is said
	if r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{}, gp3("type: gp3, iops: \"3000\"")); strings.Contains(notes(r), e2) {
		t.Errorf("%q", notes(r))
	}
	// more than dynamic is sure of becomes pd-ssd, and why says so
	r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{Mode: ModeSourceFloor}, gp3("type: gp3, iops: \"5000\""))
	if why := strings.Join(patchFor(r, "StorageClass", "fast").Why, " "); !strings.Contains(why, "is sure to give, so it becomes the premium-ssd class") {
		t.Errorf("%s", why)
	}
	r = translateObjs(t, platform.EKS, platform.GKE, nil, Source{}, gp3("type: io2, iops: \"20000\""))
	if !strings.Contains(notes(r), "GKE's premium-ssd class doesn't take from a StorageClass") {
		t.Errorf("%q", notes(r))
	}
	// Hyperdisk Throughput's throughput is read, not dropped, on EKS's gp3 under source-floor
	r = translateObjs(t, platform.GKE, platform.EKS, nil, Source{Mode: ModeSourceFloor}, gkeClass("fast", "type: hyperdisk-throughput, provisioned-throughput-on-create: 600Mi"))
	if p := zoneClassParams(r, "fast"); p["throughput"] != "600" {
		t.Errorf("%+v %+v", p, r.Decisions)
	}
	// io2's throughput follows its IOPS, 0.256 MiB/s each, so its IOPS are raised for more, and that costs more
	// 500 MB/s is 477 MiB/s, which 2,100 IOPS give, 600 MB/s is 573 MiB/s, which needs 2,239
	for thr, iops := range map[string]string{"500": "2100", "600": "2239"} {
		r = translateObjs(t, platform.AKS, platform.EKS, nil, Source{Mode: ModeSourceFloor}, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: ultra}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: UltraSSD_LRS, DiskIOPSReadWrite: \"2100\", DiskMBpsReadWrite: \""+thr+"\"}")
		raised := strings.Contains(notes(r), "IOPS above the baseline cost more")
		if decisionFor(r, "storage-floor/ultra") != nil || zoneClassParams(r, "ultra")["iops"] != iops || raised != (iops != "2100") {
			t.Errorf("%s: %+v %+v %q", thr, r.Decisions, zoneClassParams(r, "ultra"), notes(r))
		}
	}
}

// check the edges of the floor: pd-ssd stays premium on EKS, io2's throughput goes by the IOPS written up to 4,000 MiB/s, within one cloud no class is added, and a built-in's claims are raised or asked about
// no table has a built-in its mapped tier can't hold today, so EKS's gp3, then io2 too, is made to take and follow no throughput
func TestFloorEdges(t *testing.T) {
	floor := Source{Mode: ModeSourceFloor}
	r := translateObjs(t, platform.GKE, platform.EKS, nil, floor, gkeClass("fast", "type: pd-ssd"), fastClaim("10Gi"))
	if why := strings.Join(patchFor(r, "StorageClass", "fast").Why, " "); strings.Contains(why, "extreme class") || len(r.Undecided()) != 0 {
		t.Errorf("%s %+v", why, r.Decisions)
	}
	for params, asks := range map[string]bool{`DiskMBpsReadWrite: "600"`: false, `DiskIOPSReadWrite: "20000", DiskMBpsReadWrite: "4500"`: true} {
		r = translateObjs(t, platform.AKS, platform.EKS, nil, floor, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: ultra}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: UltraSSD_LRS, "+params+"}")
		if (decisionFor(r, "storage-floor/ultra") != nil) != asks {
			t.Errorf("%s: %+v", params, r.Decisions)
		}
	}
	src := Source{Mode: ModeSourceFloor, StorageClasses: map[string]capability.StorageClass{"fast": {Provisioner: "pd.csi.storage.gke.io", Parameters: map[string]string{"type": "pd-ssd"}, Default: true}}}
	src.Profile = profile(t, "target:\n  platform: gke\n  region: us-east1\n")
	if r = translateObjs(t, platform.GKE, platform.GKE, nil, src, strings.Replace(claimOf("x", "10Gi"), "storageClassName: x, ", "", 1)); len(r.Added) != 0 {
		t.Errorf("%+v", r.Added)
	}
	for _, c := range []struct {
		tiers []string
		asks  bool
	}{{[]string{"general-ssd"}, false}, {[]string{"general-ssd", "premium-ssd", "extreme"}, true}} {
		m := load(t)
		st := m.For(platform.EKS).Translate.Storage
		for i := range st {
			if slices.Contains(c.tiers, st[i].Tier) {
				p := *st[i].Performance
				p.Throughput, p.PerIOPS = "", nil
				st[i].Performance = &p
			}
		}
		r = translateWith(t, m, platform.GKE, platform.EKS, nil, floor, claimOf("standard-rwo", "10Gi"))
		added := addedClass(r, "standard-rwo")
		if (decisionFor(r, "claim-class/standard-rwo") != nil) != c.asks || (added == nil) != c.asks || added != nil && added.Object["parameters"].(map[string]any)["type"] != "io2" {
			t.Errorf("%v: %+v %+v", c.tiers, r.Decisions, r.Added)
		}
	}
}

// check who serves claims that name no class under source-floor when the target's default class gives less than the source's default did
func TestDefaultClassFloor(t *testing.T) {
	const claim = "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 10Gi}}}"
	named := func(r *Result) string {
		p := patchFor(r, "PersistentVolumeClaim", "data")
		if p == nil {
			return ""
		}
		if op := opAt(p, "/spec/storageClassName"); op != nil {
			return op.Value.(string)
		}
		return ""
	}
	marked := func(name, prov string, params map[string]string) Source {
		return Source{Mode: ModeSourceFloor, StorageClasses: map[string]capability.StorageClass{name: {Provisioner: prov, Parameters: params, Default: true}}}
	}
	run := func(from, to platform.Distribution, src Source, docs ...string) *Result {
		if to == platform.AKS {
			src = zonedAKS(src)
		}
		return translateObjs(t, from, to, nil, src, append(docs, claim)...)
	}
	floor := Source{Mode: ModeSourceFloor}
	r := run(platform.GKE, platform.AKS, floor)
	if c := addedClass(r, "standard-rwo"); c == nil || named(r) != "standard-rwo" || !strings.Contains(notes(r), "DiskMBpsReadWrite=147") {
		t.Errorf("%q %q", named(r), notes(r))
	}
	// a claim naming the class and one naming none share the one added
	r = run(platform.GKE, platform.AKS, floor, strings.ReplaceAll(claimOf("standard-rwo", "1Gi"), "name: data", "name: other"))
	if len(r.Added) != 1 || named(r) != "standard-rwo" {
		t.Errorf("%+v %q", r.Added, named(r))
	}
	// match keeps the target's default
	if r = run(platform.GKE, platform.AKS, Source{}); len(r.Added) != 0 || named(r) != "" {
		t.Errorf("match: %+v %q", r.Added, named(r))
	}
	// the profile's class for the tier is named, and its default class serves them
	for body, want := range map[string]string{"{class: ours}": "ours", "{class: ours, default: true}": ""} {
		src := floor
		src.Profile = profile(t, "target:\n  platform: aks\n  storage:\n    general-ssd: "+body+"\n")
		if r = run(platform.GKE, platform.AKS, src); len(r.Added) != 0 || named(r) != want {
			t.Errorf("%s: %+v %q", body, r.Added, named(r))
		}
	}
	// the profile's map moves them with the claims naming the class, or keeps the target's own by the name
	for to, want := range map[string]string{"mine": "mine", "keep": "standard-rwo"} {
		src := floor
		src.Profile = profile(t, "target:\n  platform: aks\nmap:\n  storageClasses:\n    standard-rwo: "+to+"\n")
		if r = run(platform.GKE, platform.AKS, src); len(r.Added) != 0 || named(r) != want {
			t.Errorf("%s: %+v %q", to, r.Added, named(r))
		}
	}
	// nothing can be written where no tier holds it, the class is the target's own, or a setting can't be read, so the claims are asked about
	for what, c := range map[string]struct {
		to   platform.Distribution
		src  Source
		name string
	}{
		"no tier":    {platform.GKE, marked("fast", "ebs.csi.aws.com", map[string]string{"type": "io2", "iops": "400000"}), "fast"},
		"own name":   {platform.AKS, marked("managed-csi", "ebs.csi.aws.com", map[string]string{"type": "gp3"}), "managed-csi"},
		"unreadable": {platform.AKS, marked("fast", "ebs.csi.aws.com", map[string]string{"type": "gp3", "iops": "lots"}), "fast"},
	} {
		r = run(platform.EKS, c.to, c.src)
		if d := decisionFor(r, "claim-class/"+c.name); d == nil || !strings.Contains(d.What, "no class is written for it") || len(r.Added) != 0 {
			t.Errorf("%s: %+v %+v", what, r.Decisions, r.Added)
		}
	}
	// the recorded default's own IOPS are carried
	r = run(platform.EKS, platform.AKS, marked("fast", "ebs.csi.aws.com", map[string]string{"type": "gp3", "iops": "9000"}))
	if c := addedClass(r, "fast"); c == nil || c.Object["parameters"].(map[string]any)["DiskIOPSReadWrite"] != "9000" {
		t.Errorf("%+v %+v", r.Added, r.Decisions)
	}
	// an EKS source that records no default has no floor to go by, and one with a shared-file default none either
	for _, src := range []Source{floor, marked("efs", "efs.csi.aws.com", nil)} {
		if r = run(platform.EKS, platform.AKS, src); len(r.Added) != 0 || len(r.Decisions) != 0 {
			t.Errorf("%+v %+v", r.Added, r.Decisions)
		}
	}
}

// check that a disk is written with IOPS enough for its throughput, in every mode, and an io1 or io2 source's throughput is what its IOPS gave, and a disk going by its size is said
// gp3 and Premium SSD v2 take 0.25 per IOPS at most, Hyperdisk Balanced at least IOPS/256, io2 gives 0.256 MiB/s per IOPS, io1 0.25 up to 500
func TestFitIOPS(t *testing.T) {
	ebs := func(params string) string {
		return "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: ebs.csi.aws.com\nparameters: {" + params + "}"
	}
	for _, c := range []struct {
		what     string
		from, to platform.Distribution
		mode     string
		class    string
		key      string
		want     string
		costs    bool
	}{
		{"hyperdisk-throughput", platform.GKE, platform.EKS, ModeSourceFloor, gkeClass("fast", "type: hyperdisk-throughput, provisioned-throughput-on-create: 1000Mi"), "iops", "4000", true},
		{"gp3 at 0.25", platform.EKS, platform.AKS, ModeMatch, ebs("type: gp3, iops: \"3000\", throughput: \"750\""), "DiskIOPSReadWrite", "3148", true},
		{"io2", platform.EKS, platform.AKS, ModeSourceFloor, ebs("type: io2, iops: \"6000\""), "DiskMBpsReadWrite", "1611", true},
		{"io2 IOPS", platform.EKS, platform.AKS, ModeSourceFloor, ebs("type: io2, iops: \"6000\""), "DiskIOPSReadWrite", "6444", true},
		{"io1", platform.EKS, platform.AKS, ModeSourceFloor, ebs("type: io1, iops: \"3000\""), "DiskMBpsReadWrite", "525", true},
		{"Hyperdisk Balanced's least throughput", platform.EKS, platform.GKE, ModeMatch, ebs("type: gp3, iops: \"80000\""), "provisioned-throughput-on-create", "313Mi", true},
	} {
		src := Source{Mode: c.mode}
		if c.to == platform.AKS {
			src = zonedAKS(src)
		}
		// a claim of a size SetDrift can read, so the IOPS and throughput written are ones its disk takes, not asked about
		r := translateObjs(t, c.from, c.to, nil, src, c.class, fastClaim("2048Gi"))
		if got := fmt.Sprint(zoneClassParams(r, "fast")[c.key]); got != c.want || decisionFor(r, "storage-floor/fast") != nil || strings.Contains(notes(r), "cost") != c.costs {
			t.Errorf("%s: %s %s, want %s: %q %+v", c.what, c.key, got, c.want, notes(r), r.Decisions)
		}
	}
	r := translateObjs(t, platform.AKS, platform.EKS, nil, Source{Mode: ModeSourceFloor}, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: p}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: Premium_LRS}")
	if !strings.Contains(notes(r), "Premium SSD goes by disk size") {
		t.Errorf("%q", notes(r))
	}
	// pd-ssd's baseline is the node's, shared by its pd-ssd disks
	r = translateObjs(t, platform.EKS, platform.GKE, nil, Source{Mode: ModeSourceFloor}, ebs("type: gp3, iops: \"5000\""))
	if zoneClassParams(r, "fast")["type"] != "pd-ssd" || !strings.Contains(notes(r), "the baseline is the node's") {
		t.Errorf("%+v %q", zoneClassParams(r, "fast"), notes(r))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests that a moved class's IOPS and throughput are ones the target's disks take at their claims' sizes, and asked where they're less than the source's

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// fitCase translates a class named fast, with a claim of each size on it, to a target in zones, and gives back the class's parameters, nil when it's left out or unpatched, and the result
func fitCase(t *testing.T, class string, from, to platform.Distribution, ds []Decision, sizes ...string) (map[string]any, *Result) {
	t.Helper()
	objs := []*unstructured.Unstructured{u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\n"+class)}
	for i, size := range sizes {
		objs = append(objs, u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: c"+string(rune('a'+i))+", namespace: shop}\nspec: {storageClassName: fast, resources: {requests: {storage: \""+size+"\"}}}"))
	}
	r, err := Translate(objs, from, to, load(t), ds, Source{Profile: zonal(to)})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "StorageClass", "fast")
	if p == nil || opAt(p, "/parameters") == nil {
		return nil, r
	}
	return opAt(p, "/parameters").Value.(map[string]any), r
}

// askedWith tells if the result asks feature with no default, its text holding each of want
func askedWith(r *Result, feature string, want ...string) bool {
	d := decisionOf(r, feature)
	if d == nil || d.Default != "" {
		return false
	}
	for _, w := range want {
		if !strings.Contains(d.What, w) {
			return false
		}
	}
	return true
}

// check that IOPS moved to io2 are held to its 1,000 a GiB at the smallest claim, which the EBS driver caps without a word, and asked, with io2's throughput from its IOPS below Hyperdisk Extreme's
// aws-ebs-csi-driver@v1.70.0 pkg/cloud/cloud.go:85 and 3204-3229, https://docs.aws.amazon.com/ebs/latest/userguide/provisioned-iops.html,
// https://docs.cloud.google.com/compute/docs/disks/hd-types/hyperdisk-extreme read 2026-12-29
func TestIO2PerGiB(t *testing.T) {
	class := "provisioner: pd.csi.storage.gke.io\nparameters: {type: hyperdisk-extreme, provisioned-iops-on-create: \"70000\"}"
	p, r := fitCase(t, class, platform.GKE, platform.EKS, nil, "64Gi")
	if p["type"] != "io2" || p["iops"] != "64000" {
		t.Errorf("params %+v", p)
	}
	// 70,000 IOPS give Hyperdisk Extreme 5,000 MiB/s, 0.25 an IOPS, and 64,000 give io2 4,000, its most
	if !askedWith(r, "storage-floor/fast", "at 64 GiB, its smallest claim, it takes 64000 IOPS where the source's class sets 70000 IOPS", "its 64000 IOPS give 4000 MiB/s on EKS's extreme class where the source's gives 5000 MiB/s") {
		t.Errorf("decision %+v", decisionOf(r, "storage-floor/fast"))
	}
	// at 300 GiB io2 takes them, and its 4,000 MiB/s are still below the source's 5,000
	p, r = fitCase(t, class, platform.GKE, platform.EKS, nil, "300Gi")
	if p["iops"] != "70000" || !askedWith(r, "storage-floor/fast", "where the source's gives 5000 MiB/s") {
		t.Errorf("300Gi %+v %+v", p, r.Decisions)
	}
	// 10,000 IOPS give 2,500 MiB/s on Hyperdisk Extreme and 2,560 on io2, which holds them
	p, r = fitCase(t, "provisioner: pd.csi.storage.gke.io\nparameters: {type: hyperdisk-extreme, provisioned-iops-on-create: \"10000\"}", platform.GKE, platform.EKS, nil, "100Gi")
	if p["iops"] != "10000" || decisionOf(r, "storage-floor/fast") != nil {
		t.Errorf("10000 %+v %+v", p, r.Decisions)
	}
	// a disk of io2 takes 1,000 IOPS a GiB, so a 2 GiB one written 3,000 gives 2,000, which sizeFloor compares
	eks := load(t).For(platform.EKS)
	tier := &eks.Translate.Storage[0]
	for i := range eks.Translate.Storage {
		if eks.Translate.Storage[i].Tier == "premium-ssd" {
			tier = &eks.Translate.Storage[i]
			break
		}
	}
	if d := gives(&eks.Translate, tier, map[string]string{"type": "io2", "iops": "3000"}, 2, true); d.iops != 2000 || !d.limited || d.thr != 512<<20 {
		t.Errorf("io2 at 2 GiB %+v", d)
	}
}

// check that Hyperdisk Balanced's limits hold, MIN(500 x GiB, 160,000) IOPS and at least MAX(140, IOPS/256) MiB/s, so a class moved to it isn't refused
// https://docs.cloud.google.com/compute/docs/disks/hd-types/hyperdisk-balanced read 2026-12-29
func TestHyperdiskBalancedLimits(t *testing.T) {
	// 80,000 IOPS need at least 313 MiB/s, more than the source's 200
	p, r := fitCase(t, "provisioner: ebs.csi.aws.com\nparameters: {type: gp3, iops: \"80000\", throughput: \"200\"}", platform.EKS, platform.GKE, nil, "160Gi")
	if p["provisioned-iops-on-create"] != "80000" || p["provisioned-throughput-on-create"] != "313Mi" || decisionOf(r, "storage-floor/fast") != nil {
		t.Errorf("160Gi %+v %+v", p, r.Decisions)
	}
	if !strings.Contains(whys(r), "provisioned-throughput-on-create becomes 313Mi, as provisioned-iops-on-create 80000 need at least") {
		t.Errorf("reason %s", whys(r))
	}
	// a 100 GiB disk takes 50,000 IOPS, so it's asked, and 50,000 need 196 MiB/s, under the 200 written
	p, r = fitCase(t, "provisioner: ebs.csi.aws.com\nparameters: {type: gp3, iops: \"80000\", throughput: \"200\"}", platform.EKS, platform.GKE, nil, "100Gi")
	if p["provisioned-iops-on-create"] != "50000" || p["provisioned-throughput-on-create"] != "200Mi" || !askedWith(r, "storage-floor/fast", "at 100 GiB, its smallest claim, it takes 50000 IOPS") {
		t.Errorf("100Gi %+v %+v", p, r.Decisions)
	}
}

// check that io2's throughput, 0.256 MiB/s an IOPS, which its class doesn't set, counts as the source's, so a target that gives less asks
// https://docs.aws.amazon.com/ebs/latest/userguide/provisioned-iops.html read 2026-12-29
func TestIO2ThroughputCounts(t *testing.T) {
	// 16,000 IOPS give 4,000 MiB/s, above Premium SSD v2's 2,000 MB/s
	p, r := fitCase(t, "provisioner: ebs.csi.aws.com\nparameters: {type: io2, iops: \"16000\"}", platform.EKS, platform.AKS, nil, "100Gi")
	if p["DiskMBpsReadWrite"] != "2000" || !askedWith(r, "storage-floor/fast", "the throughput iops 16000 gives, 4000 MiB/s (4195 MB/s) is above 2000") {
		t.Errorf("to AKS %+v %+v", p, r.Decisions)
	}
	// 3,000 IOPS give 768 MiB/s, 805 MB/s, and a 1,000 GiB pd-ssd 480 MiB/s, 503 MB/s
	_, r = fitCase(t, "provisioner: ebs.csi.aws.com\nparameters: {type: io2, iops: \"3000\"}", platform.EKS, platform.GKE, nil, "1000Gi")
	if !askedWith(r, "storage-floor/fast", "at 1000 GiB it gives 30000 IOPS and 503 MB/s where the source gives 3000 IOPS and 805 MB/s") {
		t.Errorf("to pd-ssd %+v", r.Decisions)
	}
}

// check that a value capped at the target class's most asks, with no default, like fit's cuts, not only a note
func TestCapAsks(t *testing.T) {
	// 2,000 MiB/s is 2,098 MB/s, above Premium SSD v2's 2,000
	p, r := fitCase(t, "provisioner: ebs.csi.aws.com\nparameters: {type: gp3, iops: \"16000\", throughput: \"2000\"}", platform.EKS, platform.AKS, nil, "200Gi")
	if p["DiskMBpsReadWrite"] != "2000" || !askedWith(r, "storage-floor/fast", "throughput 2000 MiB/s (2098 MB/s) is above 2000, the most AKS's general-ssd class takes, so DiskMBpsReadWrite 2000 is written") {
		t.Errorf("%+v %+v", p, r.Decisions)
	}
	if strings.Contains(notes(r), "capped") {
		t.Errorf("a note too %s", notes(r))
	}
	// with it decided, it's written as capped
	p, _ = fitCase(t, "provisioner: ebs.csi.aws.com\nparameters: {type: gp3, iops: \"16000\", throughput: \"2000\"}", platform.EKS, platform.AKS, []Decision{{Feature: "storage-floor/fast", Choose: BelowSource}}, "200Gi")
	if p["DiskMBpsReadWrite"] != "2000" {
		t.Errorf("decided %+v", p)
	}
}

// check that Hyperdisk Balanced gives 2,000 IOPS at 4 GiB and 2,500 at 5 GiB, less than gp3's 3,000, so they're asked, and that a claim under its 4 GiB asks before the class is written
// https://docs.cloud.google.com/compute/docs/disks/hd-types/hyperdisk-balanced read 2026-12-29
func TestHyperdiskBalancedSmall(t *testing.T) {
	gp3 := "provisioner: ebs.csi.aws.com\nparameters: {type: gp3}"
	for _, c := range []struct {
		size, ask string
	}{
		{"4Gi", "at 4 GiB it gives 2000 IOPS and 146 MB/s where the source gives 3000 IOPS and 131 MB/s"},
		{"5Gi", "at 5 GiB it gives 2500 IOPS"},
		{"6Gi", ""},
	} {
		_, r := fitCase(t, gp3, platform.EKS, platform.GKE, nil, c.size)
		switch {
		case c.ask == "" && decisionOf(r, "storage-floor/fast") != nil:
			t.Errorf("%s: asked %+v", c.size, decisionOf(r, "storage-floor/fast"))
		case c.ask != "" && !askedWith(r, "storage-floor/fast", c.ask):
			t.Errorf("%s: %+v", c.size, r.Decisions)
		}
		if decisionOf(r, "storage-min-size/fast") != nil {
			t.Errorf("%s: min size asked", c.size)
		}
	}
	_, r := fitCase(t, gp3, platform.EKS, platform.GKE, nil, "1Gi")
	d := decisionOf(r, "storage-min-size/fast")
	if !askedWith(r, "storage-min-size/fast", "has a claim of 1 GiB, and GKE's general-ssd class, dynamic, starts at 4 GiB") || len(d.Options) != 2 || d.Options[0] != AsIs || d.Options[1] != LeaveOut {
		t.Errorf("1Gi %+v", d)
	}
	_, r = fitCase(t, gp3, platform.EKS, platform.GKE, []Decision{{Feature: "storage-min-size/fast", Choose: LeaveOut}}, "1Gi")
	if p := patchFor(r, "StorageClass", "fast"); p == nil || !p.Delete {
		t.Errorf("left out %+v", p)
	}
	p, r := fitCase(t, gp3, platform.EKS, platform.GKE, []Decision{{Feature: "storage-min-size/fast", Choose: AsIs}}, "1Gi")
	if p["type"] != "dynamic" || !strings.Contains(whys(r), "its claims under 4 GiB to be made larger by hand") {
		t.Errorf("as-is %+v %s", p, whys(r))
	}
}

// check that a class moved to a tier that starts above its smallest claim falls back, Hyperdisk Extreme's 64 GiB to Hyperdisk Balanced, Ultra Disk's 4 GiB to Premium SSD v2, io2's 4 GiB to gp3
// https://docs.cloud.google.com/compute/docs/disks/hd-types/hyperdisk-extreme, https://learn.microsoft.com/azure/virtual-machines/disks-types#ultra-disk-size,
// https://docs.aws.amazon.com/ebs/latest/userguide/ebs-volume-types.html read 2026-12-29
func TestExtremeMinSize(t *testing.T) {
	ultra := "provisioner: disk.csi.azure.com\nparameters: {skuName: UltraSSD_LRS, cachingMode: None, DiskIOPSReadWrite: \"3000\"}"
	p, r := fitCase(t, ultra, platform.AKS, platform.GKE, nil, "8Gi")
	if p["type"] != "dynamic" || !strings.Contains(whys(r), "under the 64 GiB the extreme class starts at, so it becomes the general-ssd class") {
		t.Errorf("Ultra 8Gi to GKE %+v %s", p, whys(r))
	}
	if p, _ = fitCase(t, ultra, platform.AKS, platform.GKE, nil, "64Gi"); p["type"] != "hyperdisk-extreme" {
		t.Errorf("Ultra 64Gi to GKE %+v", p)
	}
	hde := "provisioner: pd.csi.storage.gke.io\nparameters: {type: hyperdisk-extreme, provisioned-iops-on-create: \"3000\"}"
	if p, _ = fitCase(t, hde, platform.GKE, platform.AKS, nil, "2Gi"); p["skuName"] != "PremiumV2_LRS" {
		t.Errorf("Hyperdisk Extreme 2Gi to AKS %+v", p)
	}
	if p, _ = fitCase(t, hde, platform.GKE, platform.EKS, nil, "2Gi"); p["type"] != "gp3" {
		t.Errorf("Hyperdisk Extreme 2Gi to EKS %+v", p)
	}
	// pd-ssd on 1 GiB becomes gp3, not an io2 that would be refused, and says gp3's own 3,000 IOPS
	p, r = fitCase(t, "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-ssd}", platform.GKE, platform.EKS, nil, "1Gi")
	if p["type"] != "gp3" || !askedWith(r, "storage-floor/fast", "at 1 GiB it gives 3000 IOPS") {
		t.Errorf("pd-ssd 1Gi %+v %+v", p, r.Decisions)
	}
}

// check that a decision on a type whose table counts only its baseline says bursting isn't counted
// https://docs.aws.amazon.com/ebs/latest/userguide/general-purpose.html#gp2-performance read 2026-12-29
func TestBurstsSaid(t *testing.T) {
	if d := sizeFloorCase(t, "provisioner: ebs.csi.aws.com\nparameters: {type: gp2}", platform.EKS, platform.AKS, zonal(platform.AKS), "250Gi"); d == nil || !strings.Contains(d.What, "Bursting isn't counted: gp2's baseline is compared, not what it bursts to") {
		t.Errorf("gp2 %+v", d)
	}
	if d := sizeFloorCase(t, "provisioner: ebs.csi.aws.com\nparameters: {type: st1}", platform.EKS, platform.AKS, nil, "1Ti"); d == nil || !strings.Contains(d.What, "Bursting isn't counted: st1's baseline") {
		t.Errorf("st1 %+v", d)
	}
	if d := sizeFloorCase(t, "provisioner: ebs.csi.aws.com\nparameters: {type: io2, iops: \"16000\"}", platform.EKS, platform.GKE, zonal(platform.GKE), "100Gi"); d == nil || strings.Contains(d.What, "Bursting") {
		t.Errorf("io2 %+v", d)
	}
}

// check that a target that gives one IOPS less than the source asks, at a P30's 5,000 IOPS for gp3 set to 5,001
func TestSizeFloorOneBelow(t *testing.T) {
	if d := sizeFloorCase(t, "provisioner: ebs.csi.aws.com\nparameters: {type: gp3, iops: \"5001\"}", platform.EKS, platform.AKS, nil, "1Ti"); d == nil || !strings.Contains(d.What, "it gives 5000 IOPS and 200 MB/s where the source gives 5001 IOPS") {
		t.Errorf("%+v", d)
	}
}

// check that raise raises nothing when a claim of the class has a size SetDrift can't read and names a VolumeAttributesClass setting only IOPS, as that claim's disk takes the class's throughput and may be smaller
func TestRaiseUnknownVACClaim(t *testing.T) {
	objs := []*unstructured.Unstructured{
		u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: ebs.csi.aws.com\nparameters: {type: gp2}"),
		u(t, "apiVersion: storage.k8s.io/v1\nkind: VolumeAttributesClass\nmetadata: {name: tuned}\ndriverName: ebs.csi.aws.com\nparameters: {iops: \"3500\"}"),
		u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: big, namespace: shop}\nspec: {storageClassName: fast, resources: {requests: {storage: 3000Gi}}}"),
		u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: small, namespace: shop}\nspec: {storageClassName: fast, volumeAttributesClassName: tuned, resources: {requests: {storage: lots}}}"),
	}
	r, err := Translate(objs, platform.EKS, platform.AKS, load(t), []Decision{{Feature: "storage-floor/VolumeAttributesClass/tuned", Choose: BelowSource}}, Source{Profile: zonal(platform.AKS)})
	if err != nil {
		t.Fatal(err)
	}
	params := opAt(patchFor(r, "StorageClass", "fast"), "/parameters").Value.(map[string]any)
	if params["DiskIOPSReadWrite"] == "9000" || !askedWith(r, "storage-floor/fast") {
		t.Errorf("%+v %+v", params, r.Decisions)
	}
}

// check that only a VolumeAttributesClass of storage.k8s.io counts for a claim naming it, a kind of that name in another group doesn't
func TestVACOtherGroup(t *testing.T) {
	objs := []*unstructured.Unstructured{
		u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: ebs.csi.aws.com\nparameters: {type: gp3}"),
		u(t, "apiVersion: acme.example.com/v1\nkind: VolumeAttributesClass\nmetadata: {name: faster}\ndriverName: ebs.csi.aws.com\nparameters: {iops: \"100000\"}"),
		u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: {storageClassName: fast, volumeAttributesClassName: faster, resources: {requests: {storage: 100Gi}}}"),
	}
	if vacs := vacsOf(objs); len(vacs) != 0 {
		t.Errorf("read %+v", vacs)
	}
	r, err := Translate(objs, platform.EKS, platform.AKS, load(t), nil, Source{Profile: zonal(platform.AKS)})
	if err != nil {
		t.Fatal(err)
	}
	// its 100,000 IOPS aren't the claim's, which gets its StorageClass's
	if d := decisionOf(r, "storage-floor/fast"); d != nil && strings.Contains(d.What, "100000") {
		t.Errorf("counted %+v", d)
	}
}

// check that IOPS moved to Hyperdisk Extreme are raised to its least, 2 a GiB at the largest claim, asked where no one value fits every claim or a claim's size can't be read
// https://docs.cloud.google.com/compute/docs/disks/hd-types/hyperdisk-extreme read 2026-12-29
func TestMinIOPSBySize(t *testing.T) {
	ultra := func(iops string) string {
		return "provisioner: disk.csi.azure.com\nparameters: {skuName: UltraSSD_LRS, cachingMode: None, DiskIOPSReadWrite: \"" + iops + "\"}"
	}
	p, r := fitCase(t, ultra("1000"), platform.AKS, platform.GKE, nil, "1000Gi")
	if p["provisioned-iops-on-create"] != "2000" || decisionOf(r, "storage-floor/fast") != nil || !strings.Contains(whys(r), "provisioned-iops-on-create becomes 2000, the least a disk of 1000 GiB, its largest claim, takes") {
		t.Errorf("1000Gi %+v %+v %s", p, r.Decisions, whys(r))
	}
	// a 64 GiB disk takes at most 76,800 IOPS, 1,200 a GiB, and a 50,000 GiB one at least 100,000
	_, r = fitCase(t, ultra("70000"), platform.AKS, platform.GKE, nil, "64Gi", "50000Gi")
	if !askedWith(r, "storage-floor/fast", "no one provisioned-iops-on-create fits every claim: a disk of 64 GiB takes at most 76800 IOPS, and one of 50000 GiB at least 100000") {
		t.Errorf("64Gi and 50000Gi %+v", r.Decisions)
	}
	_, r = fitCase(t, ultra("1000"), platform.AKS, platform.GKE, nil, "100Gi", "lots")
	if !askedWith(r, "storage-floor/fast", "may be larger than the 500 GiB 1000 IOPS cover, at least 2 a GiB") {
		t.Errorf("unread %+v", r.Decisions)
	}
	// at 100 GiB 1,000 IOPS are above its 200 least
	if p, r = fitCase(t, ultra("1000"), platform.AKS, platform.GKE, nil, "100Gi"); p["provisioned-iops-on-create"] != "1000" || decisionOf(r, "storage-floor/fast") != nil {
		t.Errorf("100Gi %+v %+v", p, r.Decisions)
	}
}

// check that a claim naming a class another cloud has built in, written as the target's class that starts above it with no fallback, asks storage-min-size, with no default, never silently
// https://docs.cloud.google.com/compute/docs/disks/hd-types/hyperdisk-balanced read 2026-12-29
func TestBuiltinMinSize(t *testing.T) {
	r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{}, claimOf("gp3", "1Gi"))
	d := decisionOf(r, "storage-min-size/gp3")
	if d == nil || d.Default != "" || len(d.Options) != 2 || !strings.Contains(d.What, "which starts at 4 GiB, under a claim of 1 GiB") {
		t.Fatalf("%+v", r.Decisions)
	}
	r = translateObjs(t, platform.EKS, platform.GKE, []Decision{{Feature: "storage-min-size/gp3", Choose: LeaveOut}}, Source{}, claimOf("gp3", "1Gi"))
	if c := patchFor(r, "PersistentVolumeClaim", "data"); c == nil || !c.Delete || addedClass(r, "gp3") != nil {
		t.Errorf("left out %+v %+v", c, r.Added)
	}
	r = translateObjs(t, platform.EKS, platform.GKE, []Decision{{Feature: "storage-min-size/gp3", Choose: AsIs}}, Source{}, claimOf("gp3", "1Gi"))
	if addedClass(r, "gp3") == nil || !strings.Contains(notes(r), "make its claims under 4 GiB larger before applying") {
		t.Errorf("as-is %+v %s", r.Added, notes(r))
	}
	if r = translateObjs(t, platform.EKS, platform.GKE, nil, Source{}, claimOf("gp3", "4Gi")); decisionOf(r, "storage-min-size/gp3") != nil {
		t.Errorf("4Gi asked")
	}
}

// check that a class that sets none of its performance carries its own baseline where it's above the target's, gp3's 125 MiB/s, 132 MB/s rounded up, to Premium SSD v2's 125,
// and that Hyperdisk Balanced's default by size, 6 x GiB + 3,000 IOPS and 1.5 x GiB + 140 MiB/s, counts as what its disks had
// https://docs.aws.amazon.com/ebs/latest/userguide/general-purpose.html#gp3-performance, https://docs.cloud.google.com/compute/docs/disks/hd-types/hyperdisk-balanced read 2026-12-29
func TestOwnBaselineCarries(t *testing.T) {
	p, r := fitCase(t, "provisioner: ebs.csi.aws.com\nparameters: {type: gp3}", platform.EKS, platform.AKS, nil, "100Gi")
	if p["DiskMBpsReadWrite"] != "132" || p["DiskIOPSReadWrite"] != "3000" || decisionOf(r, "storage-floor/fast") != nil || !strings.Contains(whys(r), "the source class's own throughput 125 MiB/s becomes DiskMBpsReadWrite 132") {
		t.Errorf("gp3 %+v %+v %s", p, r.Decisions, whys(r))
	}
	// Premium SSD v2's own 125 MB/s is within gp3's 125 MiB/s, so nothing's written or said
	p, r = fitCase(t, "provisioner: disk.csi.azure.com\nparameters: {skuName: PremiumV2_LRS, cachingMode: None}", platform.AKS, platform.EKS, nil, "100Gi")
	if p["throughput"] != nil || p["iops"] != nil || strings.Contains(whys(r), "own") {
		t.Errorf("Premium SSD v2 %+v %s", p, whys(r))
	}
	hdb := "provisioner: pd.csi.storage.gke.io\nparameters: {type: hyperdisk-balanced}"
	if p, _ = fitCase(t, hdb, platform.GKE, platform.AKS, nil, "100Gi"); p["DiskIOPSReadWrite"] != "3600" || p["DiskMBpsReadWrite"] != "305" {
		t.Errorf("Hyperdisk Balanced 100Gi to AKS %+v", p)
	}
	if p, _ = fitCase(t, hdb, platform.GKE, platform.EKS, nil, "10Gi"); p["iops"] != "3060" || p["throughput"] != "155" {
		t.Errorf("Hyperdisk Balanced 10Gi to EKS %+v", p)
	}
	// a 5 GiB Premium SSD v2 takes only its 125 MB/s, under Hyperdisk Balanced's 140 MiB/s
	if _, r = fitCase(t, hdb, platform.GKE, platform.AKS, nil, "5Gi"); !askedWith(r, "storage-floor/fast", "at 5 GiB, its smallest claim, it takes 3000 IOPS and 125 MB/s") {
		t.Errorf("5Gi %+v", r.Decisions)
	}
	// target-defaults carries nothing of the source's, Hyperdisk Balanced's own 140 MiB/s isn't written on gp3, EKS's default
	p, _ = modeClass(t, hdb, platform.GKE, platform.EKS, ModeTargetDefaults)
	if p["type"] != "gp3" || p["throughput"] != nil {
		t.Errorf("target-defaults %+v", p)
	}
}

// check that a source class whose IOPS or throughput the capability map doesn't know asks, and never passes: pd-extreme, whose throughput is 256 KB an I/O up to the VM's limits and whose unset IOPS isn't given,
// and GKE's dynamic, whose type is picked by the node's machine, so neither its baseline nor Hyperdisk's is assumed. Under target-defaults it's a Lost row instead
// https://docs.cloud.google.com/compute/docs/disks/extreme-persistent-disk read 2026-12-29
func TestUnknownBaselineAsks(t *testing.T) {
	pdx := "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-extreme}"
	if _, r := fitCase(t, pdx, platform.GKE, platform.EKS, nil, "100Gi"); !askedWith(r, "storage-floor/fast", "where the source gives performance SetDrift doesn't know", "Check what the source's disks give in its cloud") {
		t.Errorf("pd-extreme %+v", r.Decisions)
	}
	// its IOPS set and its throughput not known still asks, though the target sets both
	if _, r := fitCase(t, "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-extreme, provisioned-iops-on-create: \"10000\"}", platform.GKE, platform.EKS, nil, "100Gi"); !askedWith(r, "storage-floor/fast", "where the source gives 10000 IOPS") {
		t.Errorf("pd-extreme with IOPS %+v", r.Decisions)
	}
	dyn := "provisioner: pd.csi.storage.gke.io\nparameters: {type: dynamic}"
	p, r := fitCase(t, dyn, platform.GKE, platform.EKS, nil, "100Gi")
	if !askedWith(r, "storage-floor/fast", "where the source gives performance SetDrift doesn't know") || p["throughput"] != nil || strings.Contains(whys(r), "own") {
		t.Errorf("dynamic %+v %+v %s", p, r.Decisions, whys(r))
	}
	_, r = modeClass(t, dyn, platform.GKE, platform.EKS, ModeTargetDefaults)
	if decisionOf(r, "storage-floor/fast") != nil || len(r.Lost) != 1 || r.Lost[0].What != "StorageClass fast's disk performance" {
		t.Errorf("dynamic target-defaults %+v %+v", r.Decisions, r.Lost)
	}
	// a source the target's default class holds at its claims' sizes has no Lost row, Standard SSD's 500 IOPS and 100 MB/s at 100 GiB on gp3's 3,000 and 125 MiB/s
	// https://learn.microsoft.com/azure/virtual-machines/disks-scalability-targets#standard-ssd-managed-disks read 2026-12-29
	objs := []*unstructured.Unstructured{u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: StandardSSD_LRS}"), u(t, claimOf("fast", "100Gi"))}
	if r, err := Translate(objs, platform.AKS, platform.EKS, load(t), nil, Source{Mode: ModeTargetDefaults}); err != nil || len(r.Lost) != 0 {
		t.Errorf("Standard SSD target-defaults %v %+v", err, r.Lost)
	}
}

// check that a class whose performance the target's default class may not give is never weakened without a word: under match it asks, under target-defaults it's a Lost row,
// io2's 20,000 IOPS to pd-ssd, which sets its speed by size, and to Standard SSD, AKS's default
func TestTargetDefaultsLosesPerformance(t *testing.T) {
	io2 := "provisioner: ebs.csi.aws.com\nparameters: {type: io2, iops: \"20000\"}"
	for _, to := range []platform.Distribution{platform.GKE, platform.AKS} {
		objs := []*unstructured.Unstructured{u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\n"+io2), u(t, claimOf("fast", "100Gi"))}
		r, err := Translate(objs, platform.EKS, to, load(t), nil, Source{Mode: ModeTargetDefaults})
		if err != nil || decisionOf(r, "storage-floor/fast") != nil || len(r.Lost) != 1 || r.Lost[0].What != "StorageClass fast's disk performance" || !strings.Contains(r.Lost[0].Why, "where the source gives 20000 IOPS") {
			t.Errorf("%s target-defaults %v %+v %+v", to, err, r.Decisions, r.Lost)
		}
		if r, err = Translate(objs, platform.EKS, to, load(t), nil, Source{}); err != nil || !askedWith(r, "storage-floor/fast", "where the source gives 20000 IOPS") {
			t.Errorf("%s match %v %+v", to, err, r.Decisions)
		}
	}
}

// check that target-defaults writes the target's default class as it is, never raised to what the source gave, and lists what it may give less of:
// a 1 TiB Premium SSD's 5,000 IOPS and 200 MB/s leave EKS's gp3 at its own 3,000 and 125 MiB/s, with a Lost row
// https://learn.microsoft.com/azure/virtual-machines/disks-scalability-targets#premium-ssd-managed-disks-per-disk-limits read 2026-12-29
func TestTargetDefaultsNoRaise(t *testing.T) {
	objs := []*unstructured.Unstructured{u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: Premium_LRS}"), u(t, claimOf("fast", "1024Gi"))}
	r, err := Translate(objs, platform.AKS, platform.EKS, load(t), nil, Source{Mode: ModeTargetDefaults})
	if err != nil {
		t.Fatal(err)
	}
	p := opAt(patchFor(r, "StorageClass", "fast"), "/parameters").Value.(map[string]any)
	if p["iops"] != nil || p["throughput"] != nil || len(r.Lost) != 1 || !strings.Contains(r.Lost[0].Why, "where the source gives 5000 IOPS") {
		t.Errorf("%+v %+v", p, r.Lost)
	}
}

// check that the baselines AWS and Azure give for classes that set none are compared: gp3a's 125 MiB/s carries to Premium SSD v2 as 132 MB/s,
// and Ultra Disk's driver default of 500 IOPS and 100 MB/s fits io2 at 500 IOPS
// https://docs.aws.amazon.com/ebs/latest/userguide/general-purpose.html#gp3a-ebs-volume-type, https://learn.microsoft.com/azure/aks/create-volume-azure-disk#storage-class-parameters-for-dynamic-pvs-with-azure-disks read 2026-12-29
func TestKnownBaselines(t *testing.T) {
	if p, r := fitCase(t, "provisioner: ebs.csi.aws.com\nparameters: {type: gp3a}", platform.EKS, platform.AKS, nil, "100Gi"); p["DiskMBpsReadWrite"] != "132" || decisionOf(r, "storage-floor/fast") != nil {
		t.Errorf("gp3a %+v %+v", p, r.Decisions)
	}
	p, r := fitCase(t, "provisioner: disk.csi.azure.com\nparameters: {skuName: UltraSSD_LRS, cachingMode: None}", platform.AKS, platform.EKS, nil, "100Gi")
	if p["iops"] != "500" || decisionOf(r, "storage-floor/fast") != nil || !strings.Contains(whys(r), "holding the source's 96 MiB/s") {
		t.Errorf("Ultra %+v %+v %s", p, r.Decisions, whys(r))
	}
}

// check that Hyperdisk Balanced High Availability is read by its own limits, 100,000 IOPS at most, not Hyperdisk Balanced's 160,000, and its default by size carries
// https://docs.cloud.google.com/compute/docs/disks/hd-types/hyperdisk-balanced-ha read 2026-12-29
func TestHyperdiskBalancedHA(t *testing.T) {
	m := load(t)
	_, st := m.TierOf("pd.csi.storage.gke.io", map[string]string{"type": "hyperdisk-balanced-high-availability"})
	if st == nil || st.Performance.MaxIOPS != 100000 || st.MinSizeGi != 4 || st.TypeUnknown {
		t.Fatalf("%+v", st)
	}
	if p, _ := fitCase(t, "provisioner: pd.csi.storage.gke.io\nparameters: {type: hyperdisk-balanced-high-availability}", platform.GKE, platform.EKS, nil, "100Gi"); p["iops"] != "3600" || p["throughput"] != "290" {
		t.Errorf("%+v", p)
	}
}

// check that a built-in class a claim names, written for the target, is compared as a class in the export is: gp3 to Premium SSD v2 carries its own 125 MiB/s as 132 MB/s,
// to Premium SSD, with no zones, asks, and leave-out leaves the claims out with no class written, and target-defaults carries nothing
func TestBuiltinPerf(t *testing.T) {
	r := translateObjs(t, platform.EKS, platform.AKS, nil, Source{Profile: zonal(platform.AKS)}, claimOf("gp3", "100Gi"))
	c := addedClass(r, "gp3")
	if c == nil || c.Object["parameters"].(map[string]any)["DiskMBpsReadWrite"] != "132" || !strings.Contains(notes(r), "StorageClass gp3: the source class's own throughput 125 MiB/s becomes DiskMBpsReadWrite 132") {
		t.Fatalf("%v %s", c, notes(r))
	}
	if r = translateObjs(t, platform.EKS, platform.AKS, nil, Source{}, claimOf("gp3", "100Gi")); !askedWith(r, "storage-floor/gp3", "where the source gives 3000 IOPS", "leave-out leaves the claims that name it out, with no class written") {
		t.Errorf("Premium SSD %+v", r.Decisions)
	}
	r = translateObjs(t, platform.EKS, platform.AKS, []Decision{{Feature: "storage-floor/gp3", Choose: LeaveOut}}, Source{}, claimOf("gp3", "100Gi"))
	if c := patchFor(r, "PersistentVolumeClaim", "data"); c == nil || !c.Delete || addedClass(r, "gp3") != nil {
		t.Errorf("left out %+v %+v", c, r.Added)
	}
	if r = translateObjs(t, platform.EKS, platform.AKS, nil, Source{Mode: ModeTargetDefaults}, claimOf("gp3", "100Gi")); decisionOf(r, "storage-floor/gp3") != nil {
		t.Errorf("target-defaults %+v", r.Decisions)
	}
	// nor is gp3's own throughput written on GKE's default class, which takes one
	r = translateObjs(t, platform.EKS, platform.GKE, nil, Source{Mode: ModeTargetDefaults}, claimOf("gp3", "100Gi"))
	if c := addedClass(r, "gp3"); c == nil || c.Object["parameters"].(map[string]any)["provisioned-throughput-on-create"] != nil {
		t.Errorf("target-defaults to GKE %v", c)
	}
}

// check that an exported class's storage-floor says leave-out takes the class out, as LeaveOut deletes it, not the built-in wording that leaves the claims out
func TestExportedLeaveOutText(t *testing.T) {
	objs := []*unstructured.Unstructured{u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: gp3}\nprovisioner: ebs.csi.aws.com\nparameters: {type: gp3}"), u(t, claimOf("gp3", "100Gi"))}
	r, err := Translate(objs, platform.EKS, platform.AKS, load(t), nil, Source{})
	if err != nil || !askedWith(r, "storage-floor/gp3", "leave-out takes the class out") || askedWith(r, "storage-floor/gp3", "leaves the claims that name it out") {
		t.Errorf("%v %+v", err, r.Decisions)
	}
	if _, r = fitCase(t, "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-extreme}", platform.GKE, platform.EKS, nil, "100Gi"); !askedWith(r, "storage-floor/fast", "leave-out takes the class out") || askedWith(r, "storage-floor/fast", "leaves the claims that name it out") {
		t.Errorf("fast %+v", r.Decisions)
	}
}

// check that the source's own baseline carry writes isn't said again when raise sets the values it holds, Hyperdisk Balanced's 140 MiB/s beside the 155 MiB/s its 10 GiB disk gives
func TestRaiseDropsOwnLine(t *testing.T) {
	p, r := fitCase(t, "provisioner: pd.csi.storage.gke.io\nparameters: {type: hyperdisk-balanced}", platform.GKE, platform.EKS, nil, "10Gi")
	if p["throughput"] != "155" || strings.Contains(whys(r), "own throughput") || !strings.Contains(whys(r), "iops 3060 and throughput 155") {
		t.Errorf("%+v %s", p, whys(r))
	}
}

// check that a target whose throughput comes from its IOPS, io2's 0.256 MiB/s each, gets the IOPS that hold the source's disks at their claims' sizes, not its 3,000 and an ask:
// Hyperdisk Extreme's 100 IOPS a GiB, 10,000 at 100 GiB, and pd-ssd's 6,000 + 30 a GiB, 9,000, and it still asks when the IOPS are above io2's 256,000
// https://docs.aws.amazon.com/ebs/latest/userguide/provisioned-iops.html, https://docs.cloud.google.com/compute/docs/disks/performance read 2026-12-29
func TestRaiseIOPSOnly(t *testing.T) {
	for typ, want := range map[string]string{"hyperdisk-extreme": "10000", "pd-ssd": "9000"} {
		p, r := fitCase(t, "provisioner: pd.csi.storage.gke.io\nparameters: {type: "+typ+"}", platform.GKE, platform.EKS, nil, "100Gi")
		if p["type"] != "io2" || p["iops"] != want || p["throughput"] != nil || decisionOf(r, "storage-floor/fast") != nil || !strings.Contains(whys(r), "iops "+want+", so it holds") {
			t.Errorf("%s %+v %+v %s", typ, p, r.Decisions, whys(r))
		}
	}
	// 350,000 IOPS at 5,000 GiB is above io2's most, so it asks
	if _, r := fitCase(t, "provisioner: pd.csi.storage.gke.io\nparameters: {type: hyperdisk-extreme}", platform.GKE, platform.EKS, nil, "5000Gi"); !askedWith(r, "storage-floor/fast", "where the source gives 350000 IOPS") {
		t.Errorf("above io2 %+v", r.Decisions)
	}
	// 5,000 MiB/s at 2,000 GiB is above the 4,000 any io2 IOPS give, so nothing's raised and it asks
	if p, r := fitCase(t, "provisioner: pd.csi.storage.gke.io\nparameters: {type: hyperdisk-extreme}", platform.GKE, platform.EKS, nil, "2000Gi"); p["iops"] != "3000" || !askedWith(r, "storage-floor/fast", "where the source gives 200000 IOPS") {
		t.Errorf("throughput above io2 %+v %+v", p, r.Decisions)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

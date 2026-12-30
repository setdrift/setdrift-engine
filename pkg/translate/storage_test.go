// tests how a StorageClass translates between platforms, its tier, its performance settings and what cant carry over

package translate

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// storageCase takes a class's YAML, two platforms and claim sizes, translates the class with claims of those sizes, and gives back its new parameters, provisioner and the result
func storageCase(t *testing.T, class string, from, to platform.Distribution, claims ...string) (map[string]any, string, *Result) {
	t.Helper()
	objs := []*unstructured.Unstructured{u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\n"+class)}
	// adding a claim of each size on the class
	for i, size := range claims {
		objs = append(objs, u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: c"+string(rune('a'+i))+", namespace: shop}\nspec: {storageClassName: fast, resources: {requests: {storage: "+size+"}}}"))
	}
	// invoking Translate, its defined in translate.go, for a target in zones, nonZonalCase checks one that isnt
	r, err := Translate(objs, from, to, load(t), nil, Source{Profile: zonal(to)})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "StorageClass", "fast")
	// checking if the class got no patch
	if p == nil {
		t.Fatalf("no patch: %+v", r)
	}
	return opAt(p, "/parameters").Value.(map[string]any), opAt(p, "/provisioner").Value.(string), r
}

// zonal gives back a target profile naming the target's zones, so a class whose disks attach only to VMs in a zone is written
func zonal(to platform.Distribution) *targetprofile.Profile {
	return &targetprofile.Profile{Target: targetprofile.Target{Platform: string(to), Zones: []string{"1", "2", "3"}}}
}

// check that gp3 and io2 become Premium SSD on AKS when the target profile names no zones, Premium SSD v2 attaching only to VMs in a zone in most regions
// https://learn.microsoft.com/azure/virtual-machines/disks-deploy-premium-v2#premium-ssd-v2-limitations read 2026-12-29
func TestNonZonalPremiumSSD(t *testing.T) {
	for _, class := range []string{"provisioner: ebs.csi.aws.com\nparameters: {type: gp3, iops: \"6000\"}", "provisioner: ebs.csi.aws.com\nparameters: {type: io2, iops: \"20000\"}"} {
		objs := []*unstructured.Unstructured{u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\n"+class)}
		r, err := Translate(objs, platform.EKS, platform.AKS, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		p := patchFor(r, "StorageClass", "fast")
		params := opAt(p, "/parameters").Value.(map[string]any)
		if params["skuName"] != "Premium_LRS" || params["DiskIOPSReadWrite"] != nil || !strings.Contains(whys(r), "Name the target's zones in target.zones to write PremiumV2_LRS") {
			t.Errorf("%s: %+v\n%s", class, params, whys(r))
		}
		// the IOPS Premium SSD can't take are a below-source decision with no default, never dropped silently
		if d := decisionOf(r, "storage-floor/fast"); d == nil || d.Default != "" || !slices.Equal(d.Options, []string{BelowSource, LeaveOut}) {
			t.Errorf("%s: decision %+v", class, d)
		}
		r, _ = Translate(objs, platform.EKS, platform.AKS, load(t), []Decision{{Feature: "storage-floor/fast", Choose: LeaveOut}}, Source{})
		if p := patchFor(r, "StorageClass", "fast"); p == nil || !p.Delete {
			t.Errorf("%s: leave-out kept the class %+v", class, p)
		}
	}
}

// check that gp3 at its 3,000 IOPS baseline, written as Premium SSD without zones, is compared at its claims' sizes with Premium SSD's per-size performance:
// a 100 GiB claim gets 500 IOPS, below the source, and asks, a 1 TiB claim gets 5,000 and 200 MB/s and doesn't, and a class with no claim of a known size asks
// https://learn.microsoft.com/azure/virtual-machines/disks-types#premium-ssds read 2026-12-29
func TestPremiumSSDBySize(t *testing.T) {
	class := u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: ebs.csi.aws.com\nparameters: {type: gp3}")
	claim := func(size string) *unstructured.Unstructured {
		return u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: {storageClassName: fast, accessModes: [ReadWriteOnce], resources: {requests: {storage: "+size+"}}}")
	}
	sts := u(t, `
apiVersion: apps/v1
kind: StatefulSet
metadata: {name: db, namespace: shop}
spec:
  selector: {matchLabels: {app: db}}
  template:
    metadata: {labels: {app: db}}
    spec: {containers: [{name: db, image: acme/db}]}
  volumeClaimTemplates:
  - metadata: {name: data}
    spec: {storageClassName: fast, accessModes: [ReadWriteOnce], resources: {requests: {storage: 100Gi}}}`)
	for _, c := range []struct {
		name string
		objs []*unstructured.Unstructured
		ask  string
	}{
		{"100Gi claim", []*unstructured.Unstructured{class, claim("100Gi")}, "at 100 GiB it gives 500 IOPS and 100 MB/s where the source gives 3000 IOPS and 131 MB/s"},
		{"StatefulSet template", []*unstructured.Unstructured{class, sts}, "500 IOPS"},
		{"1Ti claim", []*unstructured.Unstructured{class, claim("1Ti")}, ""},
		{"no claims", []*unstructured.Unstructured{class}, "with no size SetDrift can read it gives performance SetDrift doesn't know"},
	} {
		r, err := Translate(c.objs, platform.EKS, platform.AKS, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		d := decisionOf(r, "storage-floor/fast")
		switch {
		case c.ask == "" && d != nil:
			t.Errorf("%s: asked %+v", c.name, d)
		case c.ask != "" && (d == nil || d.Default != "" || !strings.Contains(d.What, c.ask)):
			t.Errorf("%s: decision %+v", c.name, d)
		}
		// source-floor refuses the same
		if c.ask != "" {
			if r, _ := Translate(c.objs, platform.EKS, platform.AKS, load(t), nil, Source{Mode: ModeSourceFloor}); decisionOf(r, "storage-floor/fast") == nil {
				t.Errorf("%s: source-floor didn't ask", c.name)
			}
		}
	}
}

// check that io2 above Premium SSD v2's maximum, promoted to Ultra Disk, which attaches only to VMs in a zone too, is Premium SSD without zones and asks the same
func TestNonZonalUltraDisk(t *testing.T) {
	objs := []*unstructured.Unstructured{u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: ebs.csi.aws.com\nparameters: {type: io2, iops: \"100000\"}")}
	r, err := Translate(objs, platform.EKS, platform.AKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "StorageClass", "fast")
	if params := opAt(p, "/parameters").Value.(map[string]any); params["skuName"] != "Premium_LRS" {
		t.Errorf("params %+v", params)
	}
	if d := decisionOf(r, "storage-floor/fast"); d == nil || d.Default != "" {
		t.Errorf("decision %+v", d)
	}
	// source-floor refuses it too
	r, _ = Translate(objs, platform.EKS, platform.AKS, load(t), nil, Source{Mode: ModeSourceFloor})
	if d := decisionOf(r, "storage-floor/fast"); d == nil || d.Default != "" {
		t.Errorf("source-floor decision %+v", d)
	}
}

// notes takes a result and joins its notes, for the checks
func notes(r *Result) string { return strings.Join(r.Notes, "\n") }

// check that gp3's IOPS and throughput carry over to Premium SSD v2 and back, the same model on both, and what doesnt carry is said
func TestStorageCarriesPerformance(t *testing.T) {
	p, prov, r := storageCase(t, "provisioner: ebs.csi.eks.amazonaws.com\nparameters: {type: gp3, iops: \"6000\", throughput: \"250\", encrypted: \"true\", csi.storage.k8s.io/fstype: xfs}", platform.EKS, platform.AKS)
	// checking if the class became Premium SSD v2 with the same IOPS, filesystem type and throughput, 250 MiB/s as 263 MB/s rounded up
	if prov != "disk.csi.azure.com" || p["skuName"] != "PremiumV2_LRS" || p["DiskIOPSReadWrite"] != "6000" || p["DiskMBpsReadWrite"] != "263" || p["csi.storage.k8s.io/fstype"] != "xfs" {
		t.Errorf("to AKS %s %+v", prov, p)
	}
	// checking if the encryption setting is said as not carried over
	if !strings.Contains(notes(r), "settings encrypted=true don't carry over") {
		t.Errorf("encrypted isn't said:\n%s", notes(r))
	}
	p, _, _ = storageCase(t, "provisioner: disk.csi.azure.com\nparameters: {skuName: PremiumV2_LRS, cachingMode: None, DiskIOPSReadWrite: \"6000\", DiskMBpsReadWrite: \"250\"}", platform.AKS, platform.EKS)
	// checking if Premium SSD v2 comes back to EKS as gp3 with the same performance, 250 MB/s as 239 MiB/s rounded up
	if p["type"] != "gp3" || p["iops"] != "6000" || p["throughput"] != "239" {
		t.Errorf("back to EKS %+v", p)
	}
}

// check that io2 becomes Premium SSD v2, and Ultra Disk above its 80,000 IOPS, and that Ultra comes to EKS as io2, capped at 256,000
func TestStorageProvisionedIOPS(t *testing.T) {
	p, _, _ := storageCase(t, "provisioner: ebs.csi.aws.com\nparameters: {type: io2, iops: \"20000\"}", platform.EKS, platform.AKS)
	// checking if io2 at 20000 IOPS becomes Premium SSD v2
	if p["skuName"] != "PremiumV2_LRS" || p["DiskIOPSReadWrite"] != "20000" {
		t.Errorf("io2 20000 %+v", p)
	}
	p, _, _ = storageCase(t, "provisioner: ebs.csi.aws.com\nparameters: {type: io2, iops: \"100000\"}", platform.EKS, platform.AKS)
	// checking if io2 at 100000 IOPS becomes Ultra Disk
	if p["skuName"] != "UltraSSD_LRS" || p["DiskIOPSReadWrite"] != "100000" {
		t.Errorf("io2 100000 %+v", p)
	}
	p, _, r := storageCase(t, "provisioner: disk.csi.azure.com\nparameters: {skuName: UltraSSD_LRS, cachingMode: None, DiskIOPSReadWrite: \"300000\"}", platform.AKS, platform.EKS)
	// checking if Ultra at 300000 IOPS becomes io2 capped at 256000, asked as less than the source's with no default, and a reason saying the cap
	if d := decisionOf(r, "storage-floor/fast"); p["type"] != "io2" || p["iops"] != "256000" || d == nil || d.Default != "" || !strings.Contains(d.What, "DiskIOPSReadWrite 300000 is above 256000, the most EKS's extreme class takes") || !strings.Contains(whys(r), "DiskIOPSReadWrite 300000 becomes iops 256000, capped at the class's 256000 maximum") {
		t.Errorf("Ultra 300000 %+v\n%+v", p, r.Decisions)
	}
	// io2 without carried IOPS still sets them, io2 needs them
	p, _, _ = storageCase(t, "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-ssd}", platform.GKE, platform.EKS)
	// checking if pd-ssd becomes io2 with 3000 IOPS
	if p["type"] != "io2" || p["iops"] != "3000" {
		t.Errorf("pd-ssd %+v", p)
	}
	// IOPS per GiB isnt read elsewhere, so the user chooses
	_, _, r = storageCase(t, "provisioner: ebs.csi.aws.com\nparameters: {type: io1, iopsPerGB: \"50\"}", platform.EKS, platform.AKS)
	// checking if the translation stops on it, naming the key and the target's parameter
	if d := decisionFor(r, "storage-per-gib/fast"); d == nil || !slices.Equal(d.Options, []string{BelowSource, LeaveOut}) || !strings.Contains(d.What, "sets iopsPerGB 50") || !strings.Contains(d.What, "sets one DiskIOPSReadWrite for every disk") {
		t.Errorf("per GiB %+v", r.Decisions)
	}
}

// check that Azure's Premium SSD (v1), its performance set by size, becomes gp3, and an HDD class becomes st1 only when every claim is at least 125 GiB
func TestStorageAKSToEKSTiers(t *testing.T) {
	p, _, _ := storageCase(t, "provisioner: disk.csi.azure.com\nparameters: {skuName: Premium_LRS}", platform.AKS, platform.EKS)
	// checking if Premium_LRS becomes gp3
	if p["type"] != "gp3" {
		t.Errorf("Premium_LRS %+v", p)
	}
	p, _, _ = storageCase(t, "provisioner: disk.csi.azure.com\nparameters: {skuName: Standard_LRS}", platform.AKS, platform.EKS, "500Gi", "200Gi")
	// checking if HDD with every claim large becomes st1
	if p["type"] != "st1" {
		t.Errorf("HDD with big claims %+v", p)
	}
	p, _, _ = storageCase(t, "provisioner: disk.csi.azure.com\nparameters: {skuName: Standard_LRS}", platform.AKS, platform.EKS, "500Gi", "32Gi")
	// checking if HDD with a small claim becomes gp3
	if p["type"] != "gp3" {
		t.Errorf("HDD with a 32Gi claim %+v", p)
	}
}

// check that a zone-redundant disk says, loudly, that EBS keeps each disk in one zone, in the notes and RESTORE.md
func TestStorageZoneRedundancyLost(t *testing.T) {
	// a claim of 100 GiB, Standard SSD's 500 IOPS and 100 MB/s, which gp3 holds
	_, _, r := storageCase(t, "provisioner: disk.csi.azure.com\nparameters: {skuName: StandardSSD_ZRS}", platform.AKS, platform.EKS, "100Gi")
	// checking if the translation stops for the choice, with no note or lost item yet
	d := decisionFor(r, "zone-redundancy/fast")
	if d == nil || !slices.Equal(d.Options, []string{MultiAZ, SingleZone}) || d.Default != "" || len(r.Undecided()) != 1 || len(r.Lost) != 0 {
		t.Fatalf("%+v\n%s", r.Decisions, notes(r))
	}
	// checking if multi-az gives the class gp3 with the loud note and one lost item
	objs := []*unstructured.Unstructured{u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: StandardSSD_ZRS}"),
		u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: ca, namespace: shop}\nspec: {storageClassName: fast, resources: {requests: {storage: 100Gi}}}")}
	d.Choose = MultiAZ
	r, err := Translate(objs, platform.AKS, platform.EKS, load(t), []Decision{*d}, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if p := opAt(patchFor(r, "StorageClass", "fast"), "/parameters").Value.(map[string]any); p["type"] != "gp3" || !strings.Contains(notes(r), "ZONE REDUNDANCY BY HAND") || len(r.Lost) != 1 {
		t.Errorf("%+v\n%s", p, notes(r))
	}
	// invoking restore and checking if RESTORE.md lists the lost redundancy, its defined in restore.go
	if doc := restore(r, RestoreInfo{}); !strings.Contains(doc, "**StorageClass fast's zone redundancy**") {
		t.Errorf("RESTORE.md:\n%s", doc)
	}
	// checking if single-zone gives no lost item and says the choice on the class
	d.Choose = SingleZone
	r, err = Translate(objs, platform.AKS, platform.EKS, load(t), []Decision{*d}, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Lost) != 0 || !strings.Contains(strings.Join(patchFor(r, "StorageClass", "fast").Why, "\n"), "kept in one zone on EKS, as decided") {
		t.Errorf("%+v %+v", r.Lost, patchFor(r, "StorageClass", "fast").Why)
	}
}

// check that GKE's regional persistent disks and Hyperdisk Balanced High Availability read as zone-redundant on the source, and a zonal disk doesnt
func TestStorageGKERegionalDisks(t *testing.T) {
	for _, class := range []string{
		"provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-balanced, replication-type: regional-pd}",
		"provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-ssd, replication-type: regional-pd}",
		"provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-standard, replication-type: regional-pd}",
		"provisioner: pd.csi.storage.gke.io\nparameters: {type: hyperdisk-balanced-high-availability}",
		"provisioner: kubernetes.io/gce-pd\nparameters: {type: pd-ssd, replication-type: regional-pd}",
	} {
		_, _, r := storageCase(t, class, platform.GKE, platform.EKS)
		// checking if the translation stops for the zone redundancy choice, and doesnt call replication-type a setting it drops
		if decisionFor(r, "zone-redundancy/fast") == nil || strings.Contains(notes(r), "replication-type") {
			t.Errorf("%s\n%+v\n%s", class, r.Decisions, notes(r))
		}
	}
	// checking if a zonal disk asks nothing
	if _, _, r := storageCase(t, "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-balanced, replication-type: none}", platform.GKE, platform.EKS); decisionFor(r, "zone-redundancy/fast") != nil {
		t.Errorf("zonal disk %+v", r.Decisions)
	}
}

// check that a target whose class takes no IOPS from a StorageClass says so instead of dropping them
func TestStoragePerformanceNotTaken(t *testing.T) {
	_, _, r := storageCase(t, "provisioner: ebs.csi.eks.amazonaws.com\nparameters: {type: io2, iops: \"20000\"}", platform.EKS, platform.GKE)
	// checking if the note says GKE's pd-ssd class doesnt take the IOPS
	if !strings.Contains(notes(r), "sets iops 20000, which GKE's premium-ssd class doesn't take") {
		t.Errorf("%s", notes(r))
	}
}

// check that gp3's IOPS and throughput carry over to Hyperdisk Balanced and back, GKE's throughput written with Mi, and Ultra Disk's IOPS to Hyperdisk Extreme
func TestStoragePerformanceGKE(t *testing.T) {
	p, _, _ := storageCase(t, "provisioner: ebs.csi.eks.amazonaws.com\nparameters: {type: gp3, iops: \"6000\", throughput: \"250\"}", platform.EKS, platform.GKE)
	// checking if the IOPS carry as a bare number and the throughput with Mi
	if p["type"] != "dynamic" || p["provisioned-iops-on-create"] != "6000" || p["provisioned-throughput-on-create"] != "250Mi" {
		t.Errorf("to GKE %+v", p)
	}
	p, _, _ = storageCase(t, "provisioner: pd.csi.storage.gke.io\nparameters: {type: hyperdisk-balanced, provisioned-iops-on-create: \"7000\", provisioned-throughput-on-create: \"250Mi\"}", platform.GKE, platform.EKS)
	// checking if the Mi is read off and gp3 gets bare numbers
	if p["type"] != "gp3" || p["iops"] != "7000" || p["throughput"] != "250" {
		t.Errorf("to EKS %+v", p)
	}
	p, _, _ = storageCase(t, "provisioner: pd.csi.storage.gke.io\nparameters: {type: hyperdisk-balanced, provisioned-iops-on-create: \"7k\", provisioned-throughput-on-create: \"0.25Gi\"}", platform.GKE, platform.EKS)
	// checking if GKE's quantities in any unit are read as its driver reads them, rounded up, pkg/convert/convert.go:21-37 at gcp-compute-persistent-disk-csi-driver@7c31624
	if p["type"] != "gp3" || p["iops"] != "7000" || p["throughput"] != "256" {
		t.Errorf("to EKS from quantities %+v", p)
	}
	p, _, r := storageCase(t, "provisioner: disk.csi.azure.com\nparameters: {skuName: UltraSSD_LRS, cachingMode: None, DiskIOPSReadWrite: \"380000\"}", platform.AKS, platform.GKE)
	// checking if Ultra at 380000 IOPS becomes Hyperdisk Extreme capped at 350000, asked as less than the source's
	if d := decisionOf(r, "storage-floor/fast"); p["type"] != "hyperdisk-extreme" || p["provisioned-iops-on-create"] != "350000" || d == nil || !strings.Contains(d.What, "is above 350000") {
		t.Errorf("to GKE extreme %+v\n%+v", p, r.Decisions)
	}
}

// whys takes a result and joins the class's reasons, for the checks
func whys(r *Result) string { return strings.Join(patchFor(r, "StorageClass", "fast").Why, "\n") }

// check that each carried IOPS and throughput setting is named by the source's key and the target's, and a value within the target's baseline is said and left at it
func TestStoragePerformanceNamed(t *testing.T) {
	_, _, r := storageCase(t, "provisioner: ebs.csi.eks.amazonaws.com\nparameters: {type: gp3, iops: \"6000\", throughput: \"250\"}", platform.EKS, platform.GKE)
	// checking if both are said with both keys
	for _, w := range []string{"iops 6000 becomes provisioned-iops-on-create 6000", "throughput 250 becomes provisioned-throughput-on-create 250Mi"} {
		if !strings.Contains(whys(r), w) {
			t.Errorf("want %q in %s", w, whys(r))
		}
	}
	p, _, r := storageCase(t, "provisioner: disk.csi.azure.com\nparameters: {skuName: PremiumV2_LRS, cachingMode: None, DiskIOPSReadWrite: \"6000\", DiskMBpsReadWrite: \"125\"}", platform.AKS, platform.GKE)
	// checking if 125 MB/s, under Hyperdisk Balanced's 140, isn't written and is said, the disk gets the baseline
	if _, ok := p["provisioned-throughput-on-create"]; ok || p["provisioned-iops-on-create"] != "6000" || !strings.Contains(whys(r), "DiskMBpsReadWrite 125 MB/s (120 MiB/s) is within GKE's baseline of 140") || !strings.Contains(whys(r), "DiskIOPSReadWrite 6000 becomes provisioned-iops-on-create 6000") {
		t.Errorf("%+v\n%s", p, whys(r))
	}
}

// check that a performance setting that isn't a number is said with the target's parameter, never dropped without a word, and its value isn't printed
func TestStoragePerformanceUnread(t *testing.T) {
	for _, c := range []struct {
		class    string
		from, to platform.Distribution
		want     string
	}{
		{"provisioner: ebs.csi.aws.com\nparameters: {type: gp3, iops: \"{{ .Values.iops }}\"}", platform.EKS, platform.GKE, "fast's iops isn't a whole number SetDrift can read, so it doesn't carry over: set provisioned-iops-on-create on GKE's general-ssd class by hand"},
		{"provisioner: ebs.csi.aws.com\nparameters: {type: io1, iopsPerGB: \"{{ .Values.iops }}\"}", platform.EKS, platform.AKS, "fast's iopsPerGB isn't a whole number SetDrift can read, so it doesn't carry over: set DiskIOPSReadWrite on AKS's premium-ssd class by hand"},
		{"provisioner: disk.csi.azure.com\nparameters: {skuName: PremiumV2_LRS, diskMBpsReadWrite: fast}", platform.AKS, platform.EKS, "fast's diskMBpsReadWrite isn't a whole number SetDrift can read, so it doesn't carry over: set throughput on EKS's general-ssd class by hand"},
	} {
		_, _, r := storageCase(t, c.class, c.from, c.to)
		if !strings.Contains(notes(r), c.want) || strings.Contains(notes(r), ".Values") {
			t.Errorf("%s to %s: want %q in\n%s", c.from, c.to, c.want, notes(r))
		}
	}
}

// check that IOPS per GiB, which no target class reads, is decided: below-source writes the target class's own IOPS, leave-out takes the class out
func TestStoragePerGiBDecided(t *testing.T) {
	class := "provisioner: ebs.csi.aws.com\nparameters: {type: io1, iopsPerGB: \"50\"}"
	_, _, r := storageCase(t, class, platform.EKS, platform.GKE)
	d := decisionFor(r, "storage-per-gib/fast")
	// checking if pd-ssd, which takes no IOPS from a class, is said as its IOPS
	if d == nil || !strings.Contains(d.What, "sets iopsPerGB 50, IOPS that grow with each claim's size, and GKE's premium-ssd class takes no IOPS from a StorageClass") {
		t.Fatalf("%+v", r.Decisions)
	}
	objs := []*unstructured.Unstructured{u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\n"+class)}
	for _, c := range []struct {
		choose string
		check  func(*Patch) bool
	}{
		{BelowSource, func(p *Patch) bool {
			return !p.Delete && strings.Contains(strings.Join(p.Why, "\n"), "not the source's iopsPerGB 50, as decided")
		}},
		{LeaveOut, func(p *Patch) bool { return p.Delete }},
	} {
		d.Choose = c.choose
		r, err := Translate(objs, platform.EKS, platform.AKS, load(t), []Decision{*d}, Source{})
		if err != nil {
			t.Fatal(err)
		}
		if p := patchFor(r, "StorageClass", "fast"); p == nil || !c.check(p) {
			t.Errorf("%s: %+v", c.choose, p)
		}
	}
}

// check that Azure's node cache for a disk is said: off is the same on the target, on is a note naming the target's nearest
func TestStorageHostCache(t *testing.T) {
	_, _, r := storageCase(t, "provisioner: disk.csi.azure.com\nparameters: {skuName: Premium_LRS, cachingMode: None}", platform.AKS, platform.EKS)
	if !strings.Contains(whys(r), "cachingMode None, no cache on the node, isn't written: EKS's class keeps none either") {
		t.Errorf("None: %s", whys(r))
	}
	for to, want := range map[platform.Distribution]string{
		platform.GKE: "sets cachingMode ReadOnly, a cache for its disks on the node, which doesn't carry over to GKE: GKE's nearest is Data Cache, data-cache-mode and data-cache-size on the class",
		platform.EKS: "sets cachingMode ReadOnly, a cache for its disks on the node, which doesn't carry over to EKS: EBS volumes have no node cache setting",
	} {
		_, _, r := storageCase(t, "provisioner: disk.csi.azure.com\nparameters: {skuName: Premium_LRS, cachingMode: ReadOnly}", platform.AKS, to)
		if !strings.Contains(notes(r), want) {
			t.Errorf("%s: want %q in\n%s", to, want, notes(r))
		}
	}
	// checking if a value SetDrift doesn't know is said without printing it
	_, _, r = storageCase(t, "provisioner: disk.csi.azure.com\nparameters: {skuName: Premium_LRS, cachingMode: cache-secret}", platform.AKS, platform.GKE)
	if !strings.Contains(notes(r), "sets cachingMode to a value SetDrift doesn't know (None, ReadOnly, ReadWrite)") || strings.Contains(notes(r), "cache-secret") {
		t.Errorf("unknown: %s", notes(r))
	}
}

// check that GKE's replication-type none is said as one zone, and a value SetDrift doesn't know is a note
func TestStorageZoneSetting(t *testing.T) {
	_, _, r := storageCase(t, "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-balanced, replication-type: none}", platform.GKE, platform.EKS)
	if !strings.Contains(whys(r), "replication-type none keeps each disk in one zone, as EKS's class does") {
		t.Errorf("none: %s", whys(r))
	}
	_, _, r = storageCase(t, "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-balanced, replication-type: zonal-secret}", platform.GKE, platform.EKS)
	// checking if an unknown value is said without printing it
	if !strings.Contains(notes(r), "sets replication-type to a value SetDrift doesn't know (none or regional-pd)") || strings.Contains(notes(r), "zonal-secret") {
		t.Errorf("unknown: %s", notes(r))
	}
}

// check that an Azure Files class whose driver builds Azure resources is decided, naming each parameter and what it built, never its value, and what to set up on the target
func TestStorageAzureFilesBuilt(t *testing.T) {
	class := "provisioner: file.csi.azure.com\nparameters: {skuName: Premium_LRS, protocol: nfs, createAccount: \"true\", subscriptionID: sub-0001, resourceGroup: shop-rg, storageAccount: shopfiles, networkEndpointType: privateEndpoint}"
	for to, setup := range map[platform.Distribution]string{
		platform.GKE: "enable the Filestore CSI driver and the Filestore API",
		platform.EKS: "create an Amazon EFS file system with one mount target in each Availability Zone the nodes run in",
	} {
		_, _, r := storageCase(t, class, platform.AKS, to)
		d := decisionFor(r, "storage-built/fast")
		if d == nil || !slices.Equal(d.Options, []string{Equivalent, LeaveOut}) {
			t.Fatalf("%s: %+v", to, r.Decisions)
		}
		for _, w := range []string{"createAccount (a new Azure storage account for its shares)", "subscriptionID (the Azure subscription of that storage account)", "resourceGroup (the Azure resource group of that storage account)", "storageAccount (the Azure storage account its shares are in", "networkEndpointType (a private endpoint to the storage account", setup} {
			if !strings.Contains(d.What, w) {
				t.Errorf("%s: want %q in %s", to, w, d.What)
			}
		}
		// checking if no value is printed and the built parameters aren't in the generic note too
		if strings.Contains(d.What, "sub-0001") || strings.Contains(d.What, "shopfiles") || strings.Contains(notes(r), "createAccount") {
			t.Errorf("%s: %s\n%s", to, d.What, notes(r))
		}
	}
	// checking if target-defaults still asks, its default can't set up the target's storage, modeClass is in mode_test.go
	if _, r := modeClass(t, class, platform.AKS, platform.GKE, ModeTargetDefaults); decisionFor(r, "storage-built/fast") == nil {
		t.Errorf("target-defaults: %+v", r.Decisions)
	}
	// checking if a class that builds nothing asks nothing
	if _, _, r := storageCase(t, "provisioner: file.csi.azure.com\nparameters: {skuName: Premium_LRS}", platform.AKS, platform.GKE); decisionFor(r, "storage-built/fast") != nil {
		t.Errorf("%+v", r.Decisions)
	}
}

// check that a performance setting that isn't a number says nothing under --mode target-defaults, whose own note says the source's performance doesn't carry
func TestStorageUnreadTargetDefaults(t *testing.T) {
	// invoking modeClass, its defined in mode_test.go
	_, r := modeClass(t, "provisioner: ebs.csi.aws.com\nparameters: {type: gp3, iops: x}", platform.EKS, platform.GKE, ModeTargetDefaults)
	if strings.Contains(notes(r), "isn't a whole number") {
		t.Errorf("%s", notes(r))
	}
}

// check that the storage decisions read in words in what translate says about them
func TestStorageDecisionSubjects(t *testing.T) {
	for feature, want := range map[string]string{
		"storage-per-gib/fast": "to leave out StorageClass fast's IOPS per GiB (leave-out)",
		"storage-built/fast":   "to use the target's equivalent of the cloud storage StorageClass fast's driver built (equivalent)",
		"storage-floor/fast":   "below-source for StorageClass fast's IOPS and throughput (below-source)",
	} {
		choice := want[strings.LastIndex(want, "(")+1 : len(want)-1]
		if got := (Decision{Feature: feature}).Describe(choice); got != want {
			t.Errorf("%s: %q, want %q", feature, got, want)
		}
	}
}

// check that source-floor compares throughput in the target's unit: 2,000 MiB/s is 2,098 MB/s, above Premium SSD v2's 2,000 MB/s, so it becomes Ultra Disk
func TestStorageFloorThroughputUnits(t *testing.T) {
	// invoking modeClass, its defined in mode_test.go
	p, r := modeClass(t, "provisioner: ebs.csi.eks.amazonaws.com\nparameters: {type: gp3, throughput: \"2000\"}", platform.EKS, platform.AKS, ModeSourceFloor)
	why := strings.Join(patchFor(r, "StorageClass", "fast").Why, "\n")
	if p["skuName"] != "UltraSSD_LRS" || p["DiskMBpsReadWrite"] != "2098" || !strings.Contains(why, "throughput 2000 MiB/s is more than the general-ssd class takes, so it becomes the extreme class") {
		t.Errorf("%+v\n%s\n%s", p, why, notes(r))
	}
}

// check that a throughput capped at the target class's maximum says the cap in both units, not a rounding
func TestStorageThroughputCapped(t *testing.T) {
	p, _, r := storageCase(t, "provisioner: ebs.csi.eks.amazonaws.com\nparameters: {type: gp3, throughput: \"2000\"}", platform.EKS, platform.AKS)
	if p["DiskMBpsReadWrite"] != "2000" || !strings.Contains(whys(r), "throughput 2000 MiB/s (2098 MB/s) becomes DiskMBpsReadWrite 2000, capped at the class's 2000 MB/s maximum") || strings.Contains(whys(r), "rounded up") {
		t.Errorf("%+v\n%s", p, whys(r))
	}
}

// check that a class written for EKS asks for encryption at rest by default, Azure disks always being encrypted, and account-default takes it off
// kubernetes-sigs/aws-ebs-csi-driver@v1.70.0 pkg/driver/controller.go:190-191 encrypts only on encrypted "true"
func TestEKSClassesEncrypted(t *testing.T) {
	p, _, r := storageCase(t, "provisioner: disk.csi.azure.com\nparameters: {skuName: Premium_LRS}", platform.AKS, platform.EKS)
	d := decisionFor(r, "storage-encryption/fast")
	if p["encrypted"] != "true" || d == nil || d.Default != Encrypted || !slices.Equal(d.Options, []string{Encrypted, AccountDefault}) {
		t.Fatalf("%+v %+v", p, d)
	}
	objs := []*unstructured.Unstructured{u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: Premium_LRS}")}
	r, err := Translate(objs, platform.AKS, platform.EKS, load(t), []Decision{{Feature: "storage-encryption/fast", Choose: AccountDefault}}, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if params := opAt(patchFor(r, "StorageClass", "fast"), "/parameters").Value.(map[string]any); params["encrypted"] != nil {
		t.Errorf("account-default kept it: %+v", params)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

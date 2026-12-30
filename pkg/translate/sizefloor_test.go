// tests that a class moved to or from a disk whose performance goes by its size asks wherever SetDrift can't say the target holds the source's

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// sizeFloorCase translates a class named fast, with a claim of each size on it, and gives back the storage-floor decision, nil when it isn't asked
func sizeFloorCase(t *testing.T, class string, from, to platform.Distribution, prof *targetprofile.Profile, sizes ...string) *Decision {
	t.Helper()
	objs := []*unstructured.Unstructured{u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\n"+class)}
	for i, size := range sizes {
		objs = append(objs, u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: c"+string(rune('a'+i))+", namespace: shop}\nspec: {storageClassName: fast, resources: {requests: {storage: \""+size+"\"}}}"))
	}
	r, err := Translate(objs, from, to, load(t), nil, Source{Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	return decisionOf(r, "storage-floor/fast")
}

// check that a class moved to or from a disk type whose performance goes by its size asks, with no default, wherever SetDrift can't say the target holds the source's, the probes of the review
func TestSizeFloorProbes(t *testing.T) {
	for _, c := range []struct {
		name     string
		class    string
		from, to platform.Distribution
		zones    bool
		sizes    []string
		ask      string
	}{
		{"pd-ssd 500Gi to Premium SSD", "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-ssd}", platform.GKE, platform.AKS, false, []string{"500Gi"}, "at 500 GiB it gives 2300 IOPS and 150 MB/s where the source gives 21000 IOPS and 503 MB/s"},
		{"io2 16000 to pd-ssd 100Gi", "provisioner: ebs.csi.aws.com\nparameters: {type: io2, iops: \"16000\"}", platform.EKS, platform.GKE, true, []string{"100Gi"}, "at 100 GiB it gives 3000 IOPS and 50 MB/s where the source gives 16000 IOPS"},
		// gp3 is raised to hold them, see TestSizeFloorRaises
		{"Premium ZRS 2Ti to gp3", "provisioner: disk.csi.azure.com\nparameters: {skuName: Premium_ZRS}", platform.AKS, platform.EKS, true, []string{"2Ti"}, ""},
		{"Standard SSD 16Ti to gp3", "provisioner: disk.csi.azure.com\nparameters: {skuName: StandardSSD_LRS}", platform.AKS, platform.EKS, true, []string{"16Ti"}, ""},
		// a 2 GiB gp3 takes 3,000 IOPS at most, so the class can't be raised to the 2 TiB claim's 7,500
		{"Premium ZRS 2Gi and 2Ti to gp3", "provisioner: disk.csi.azure.com\nparameters: {skuName: Premium_ZRS}", platform.AKS, platform.EKS, true, []string{"2Gi", "2Ti"}, "at 2048 GiB it gives 3000 IOPS and 131 MB/s where the source gives 7500 IOPS and 250 MB/s"},
		// Standard SSD and HDD give "up to" their figures, so on the target SetDrift can't say they hold anything
		{"st1 to Standard HDD", "provisioner: ebs.csi.aws.com\nparameters: {type: st1}", platform.EKS, platform.AKS, false, []string{"1Ti"}, "at 1024 GiB it gives performance SetDrift doesn't know where the source gives 500 IOPS and 41 MB/s"},
		// pd-standard writes at 1.5 IOPS a GiB, its reads' 0.75, so a 1 TiB disk's 1,536 is the source's, more than st1's 500, which counts the reads on the target
		{"pd-standard to st1", "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-standard}", platform.GKE, platform.EKS, false, []string{"1Ti"}, "at 1024 GiB it gives 500 IOPS and 41 MB/s where the source gives 1536 IOPS and 128 MB/s"},
		// pd-standard's 15,000 write IOPS at most, reached at 10,000 GiB, and its reads' 1,200 MiB/s at most, 1,440 at 0.12 a GiB, not its writes' 400
		{"pd-standard writes capped", "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-standard}", platform.GKE, platform.EKS, false, []string{"12000Gi"}, "where the source gives 15000 IOPS and 1258 MB/s"},
		// pd-balanced's 3,000 IOPS and 140 MiB/s baseline, shared by the instance's disks, counts on the source as what a disk may have had, so a 1 GiB disk's 3,006 IOPS are more than gp3's 3,000,
		// which a 1 GiB gp3 can't be raised to, it takes 500 IOPS a GiB, https://docs.cloud.google.com/compute/docs/disks/performance read 2026-12-29
		{"standard-rwo 1Gi to gp3", "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-balanced}", platform.GKE, platform.EKS, false, []string{"1Gi"}, "at 1 GiB it gives 3000 IOPS and 131 MB/s where the source gives 3006 IOPS and 147 MB/s"},
		// a 10 GiB pd-balanced may have had 3,060 IOPS and 142.8 MiB/s, a P3 gives 120 and 25 MB/s
		{"pd-balanced 10Gi to Premium SSD", "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-balanced}", platform.GKE, platform.AKS, false, []string{"10Gi"}, "at 10 GiB it gives 120 IOPS and 25 MB/s where the source gives 3060 IOPS and 149 MB/s"},
		// pd-ssd's baseline of 6,000 IOPS and 240 MiB/s, 6,300 and 244.8 at 10 GiB
		{"pd-ssd 10Gi to Premium SSD", "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-ssd}", platform.GKE, platform.AKS, false, []string{"10Gi"}, "where the source gives 6300 IOPS and 256 MB/s"},
		{"a claim above Premium SSD's table", "provisioner: disk.csi.azure.com\nparameters: {skuName: Premium_LRS}", platform.AKS, platform.EKS, true, []string{"40000Gi"}, "at 40000 GiB it gives 3000 IOPS and 131 MB/s where the source gives performance SetDrift doesn't know"},
		// its throughput there isn't known, so the IOPS alone are said
		{"gp2 between 170 and 334 GiB", "provisioner: ebs.csi.aws.com\nparameters: {type: gp2}", platform.EKS, platform.AKS, true, []string{"250Gi"}, "where the source gives 750 IOPS. A disk"},
		// st1 gives 40 MiB/s a TiB, 640 at 16 TiB, capped at 500, 524 MB/s
		{"st1 at its throughput's most", "provisioner: ebs.csi.aws.com\nparameters: {type: st1}", platform.EKS, platform.AKS, false, []string{"16Ti"}, "where the source gives 500 IOPS and 524 MB/s"},
		// pd-standard's reads, 0.75 IOPS a GiB, are what the target gives, 375 at 500 GiB, not its writes' 750
		{"st1 to pd-standard", "provisioner: ebs.csi.aws.com\nparameters: {type: st1}", platform.EKS, platform.GKE, false, []string{"500Gi"}, "at 500 GiB it gives 375 IOPS and 62 MB/s where the source gives 500 IOPS"},
		// Standard HDD's 768 IOPS and 122 MiB/s at 1 TiB on pd-standard hold Standard HDD's 500 and 60 MB/s
		{"Standard HDD to pd-standard", "provisioner: disk.csi.azure.com\nparameters: {skuName: Standard_LRS}", platform.AKS, platform.GKE, false, []string{"1Ti"}, ""},
		// Standard HDD by its size, S50's 500 and 60, S60's 1,300 and 300, S70's and S80's 2,000 and 500, against st1's 500 IOPS and 40 MiB/s a TiB
		{"Standard HDD 1Ti to st1", "provisioner: disk.csi.azure.com\nparameters: {skuName: Standard_LRS}", platform.AKS, platform.EKS, false, []string{"1Ti"}, "where the source gives 500 IOPS and 60 MB/s"},
		{"Standard HDD 6Ti to st1", "provisioner: disk.csi.azure.com\nparameters: {skuName: Standard_LRS}", platform.AKS, platform.EKS, false, []string{"6Ti"}, "where the source gives 1300 IOPS and 300 MB/s"},
		{"Standard HDD 12Ti to st1", "provisioner: disk.csi.azure.com\nparameters: {skuName: Standard_LRS}", platform.AKS, platform.EKS, false, []string{"12Ti"}, "where the source gives 2000 IOPS and 500 MB/s"},
		{"Standard HDD 20Ti to st1", "provisioner: disk.csi.azure.com\nparameters: {skuName: Standard_LRS}", platform.AKS, platform.EKS, false, []string{"20Ti"}, "at 20480 GiB it gives performance SetDrift doesn't know where the source gives 2000 IOPS and 500 MB/s"},
		// a class without type on the open-source driver is gp3, whose 3,000 IOPS and 125 MiB/s Hyperdisk Balanced holds
		{"an EBS class without type", "provisioner: ebs.csi.aws.com\nparameters: {encrypted: \"true\"}", platform.EKS, platform.GKE, true, []string{"100Gi"}, ""},
		// EBS's previous-generation magnetic volumes, which the map gives no numbers for
		{"EBS standard", "provisioner: ebs.csi.aws.com\nparameters: {type: standard}", platform.EKS, platform.AKS, true, []string{"500Gi"}, "where the source gives performance SetDrift doesn't know"},
		{"a type with no table", "provisioner: pd.csi.storage.gke.io\nparameters: {type: hyperdisk-throughput}", platform.GKE, platform.AKS, true, []string{"500Gi"}, "where the source gives performance SetDrift doesn't know"},
		{"an EBS class without type on Auto Mode's driver", "provisioner: ebs.csi.eks.amazonaws.com\nparameters: {encrypted: \"true\"}", platform.EKS, platform.GKE, true, []string{"100Gi"}, "where the source gives performance SetDrift doesn't know"},
		{"skuName-less, Standard SSD, 100Gi", "provisioner: disk.csi.azure.com", platform.AKS, platform.EKS, true, []string{"100Gi"}, ""},
		{"skuName-less, Standard SSD, 8Ti", "provisioner: disk.csi.azure.com", platform.AKS, platform.EKS, true, []string{"8Ti"}, ""},
		// Azure rounds a disk up to the next size, 512 GiB is P20's 2,300 IOPS and 513 GiB P30's 5,000
		{"gp3 at 512Gi", "provisioner: ebs.csi.aws.com\nparameters: {type: gp3}", platform.EKS, platform.AKS, false, []string{"512Gi"}, "at 512 GiB it gives 2300 IOPS"},
		{"gp3 at 513Gi", "provisioner: ebs.csi.aws.com\nparameters: {type: gp3}", platform.EKS, platform.AKS, false, []string{"513Gi"}, ""},
		// a byte over 512 GiB is rounded up to 513, a P30
		{"gp3 a byte over 512Gi", "provisioner: ebs.csi.aws.com\nparameters: {type: gp3}", platform.EKS, platform.AKS, false, []string{"549755813889"}, ""},
		// IOPS alone less, and throughput alone less, at a P30's 5,000 IOPS and 200 MB/s
		{"IOPS alone", "provisioner: ebs.csi.aws.com\nparameters: {type: gp3, iops: \"6000\"}", platform.EKS, platform.AKS, false, []string{"1Ti"}, "it gives 5000 IOPS and 200 MB/s where the source gives 6000 IOPS"},
		{"throughput alone", "provisioner: ebs.csi.aws.com\nparameters: {type: gp3, throughput: \"250\"}", platform.EKS, platform.AKS, false, []string{"1Ti"}, "it gives 5000 IOPS and 200 MB/s where the source gives 3000 IOPS and 262 MB/s"},
		// equal at the boundary isn't less, a P30's 5,000 IOPS and 200 MB/s for gp3 set to the same
		{"equal", "provisioner: ebs.csi.aws.com\nparameters: {type: gp3, iops: \"5000\", throughput: \"190\"}", platform.EKS, platform.AKS, false, []string{"1Ti"}, ""},
	} {
		var prof *targetprofile.Profile
		if c.zones {
			prof = zonal(c.to)
		}
		d := sizeFloorCase(t, c.class, c.from, c.to, prof, c.sizes...)
		switch {
		case c.ask == "" && d != nil:
			t.Errorf("%s: asked %s", c.name, d.What)
		case c.ask != "" && d == nil:
			t.Errorf("%s: didn't ask", c.name)
		case c.ask != "" && (d.Default != "" || !strings.Contains(d.What, c.ask)):
			t.Errorf("%s: %s", c.name, d.What)
		}
	}
}

// check that a claim's VolumeAttributesClass counts as its source's performance, so a class whose target can't give what the claim's attributes set asks, with no default
// 100,000 IOPS on a VolumeAttributesClass, above the 50,000 a 100 GiB Premium SSD v2 takes at 500 a GiB, its class gp3's 3,000 the same on both
func TestSizeFloorCountsVAC(t *testing.T) {
	objs := []*unstructured.Unstructured{
		u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: ebs.csi.aws.com\nparameters: {type: gp3}"),
		u(t, "apiVersion: storage.k8s.io/v1\nkind: VolumeAttributesClass\nmetadata: {name: faster}\ndriverName: ebs.csi.aws.com\nparameters: {iops: \"100000\"}"),
		u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: {storageClassName: fast, volumeAttributesClassName: faster, resources: {requests: {storage: 100Gi}}}"),
	}
	r, err := Translate(objs, platform.EKS, platform.AKS, load(t), nil, Source{Profile: zonal(platform.AKS)})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "storage-floor/fast"); d == nil || d.Default != "" || !strings.Contains(d.What, "at 100 GiB with VolumeAttributesClass faster it gives 50000 IOPS") {
		t.Errorf("decision %+v", d)
	}
	// without it, gp3's 3,000 IOPS and 125 MiB/s are Premium SSD v2's own
	r, _ = Translate(objs[:1], platform.EKS, platform.AKS, load(t), nil, Source{Profile: zonal(platform.AKS)})
	if d := decisionOf(r, "storage-floor/fast"); d != nil {
		t.Errorf("asked without it %+v", d)
	}
}

// check that a claim's VolumeAttributesClass whose performance SetDrift doesn't know, st1's, which sets none, asks, with no default, as the source's claim gets what SetDrift can't say
// a 100 GiB Hyperdisk Balanced that sets none gets 6 x 100 + 3,000 IOPS and 1.5 x 100 + 140 MiB/s, 304 MB/s, https://docs.cloud.google.com/compute/docs/disks/hd-types/hyperdisk-balanced read 2026-12-29
func TestSizeFloorUnknownVAC(t *testing.T) {
	objs := []*unstructured.Unstructured{
		u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: ebs.csi.aws.com\nparameters: {type: gp3}"),
		u(t, "apiVersion: storage.k8s.io/v1\nkind: VolumeAttributesClass\nmetadata: {name: slow}\ndriverName: ebs.csi.aws.com\nparameters: {type: st1}"),
		u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: {storageClassName: fast, volumeAttributesClassName: slow, resources: {requests: {storage: 100Gi}}}"),
	}
	r, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "storage-floor/fast"); d == nil || d.Default != "" || !strings.Contains(d.What, "with VolumeAttributesClass slow it gives 3600 IOPS and 304 MB/s where the source gives performance SetDrift doesn't know") {
		t.Errorf("decision %+v", d)
	}
}

// check that a VolumeAttributesClass decided leave-out doesn't count for its claims on the target, whichever comes first in the export, the StorageClass or it
// gp3 with 16,000 IOPS and 600 MiB/s on a 100 GiB claim, GKE's class giving 3,600 IOPS without them, its default at 100 GiB
func TestSizeFloorVACLeftOutAnyOrder(t *testing.T) {
	sc := u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: ebs.csi.aws.com\nparameters: {type: gp3}")
	vac := u(t, "apiVersion: storage.k8s.io/v1\nkind: VolumeAttributesClass\nmetadata: {name: faster}\ndriverName: ebs.csi.aws.com\nparameters: {iops: \"16000\", throughput: \"600\"}")
	claim := u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: {storageClassName: fast, volumeAttributesClassName: faster, resources: {requests: {storage: 100Gi}}}")
	out := []Decision{{Feature: "storage-attributes/faster", Choose: LeaveOut}}
	for name, objs := range map[string][]*unstructured.Unstructured{"StorageClass first": {sc, vac, claim}, "VolumeAttributesClass first": {vac, sc, claim}} {
		r, err := Translate(objs, platform.EKS, platform.GKE, load(t), out, Source{})
		if err != nil {
			t.Fatal(err)
		}
		if d := decisionOf(r, "storage-floor/fast"); d == nil || d.Default != "" || !strings.Contains(d.What, "at 100 GiB with VolumeAttributesClass faster it gives 3600 IOPS") {
			t.Errorf("%s: decision %+v", name, d)
		}
	}
}

// check that a claim naming no class counts for the class the source marks default, and one naming "" for none
// a 257 GiB P20's 150 MB/s raises gp3 to 144 MiB/s, and a 4 TiB claim naming "" would ask for 7,500 IOPS on a class of no size
func TestSizeFloorDefaultClassClaims(t *testing.T) {
	objs := []*unstructured.Unstructured{
		u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast, annotations: {storageclass.kubernetes.io/is-default-class: \"true\"}}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: Premium_LRS}"),
		u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: {resources: {requests: {storage: 257Gi}}}"),
		u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: bound, namespace: shop}\nspec: {storageClassName: \"\", resources: {requests: {storage: 4Ti}}}"),
	}
	r, err := Translate(objs, platform.AKS, platform.EKS, load(t), nil, Source{Profile: zonal(platform.EKS)})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "StorageClass", "fast")
	if d := decisionOf(r, "storage-floor/fast"); d != nil || p == nil || opAt(p, "/parameters").Value.(map[string]any)["throughput"] != "144" {
		t.Errorf("decision %+v patch %+v", d, p)
	}
}

// check that a file share moved to another cloud's asks, with no default, the capability map describing no share's performance, so SetDrift can't say the target's holds the source's
func TestSizeFloorShares(t *testing.T) {
	for _, c := range []struct {
		name     string
		class    string
		from, to platform.Distribution
	}{
		{"Azure Files Premium to EFS", "provisioner: file.csi.azure.com\nparameters: {skuName: Premium_LRS, protocol: nfs}", platform.AKS, platform.EKS},
		{"Filestore to AKS", "provisioner: filestore.csi.storage.gke.io\nparameters: {tier: enterprise}", platform.GKE, platform.AKS},
		{"Filestore to EKS", "provisioner: filestore.csi.storage.gke.io\nparameters: {tier: zonal}", platform.GKE, platform.EKS},
		{"EFS to AKS", "provisioner: efs.csi.aws.com\nparameters: {provisioningMode: efs-ap, fileSystemId: fs-0123}", platform.EKS, platform.AKS},
	} {
		d := sizeFloorCase(t, c.class, c.from, c.to, nil, "100Gi")
		if d == nil || d.Default != "" || !strings.Contains(d.What, "its file shares', which the capability map doesn't describe") || strings.Contains(d.What, "A disk whose") {
			t.Errorf("%s: decision %+v", c.name, d)
		}
	}
}

// check the docs' Premium SSD to gp3 boundary, a 256 GiB P15's 125 MB/s gp3 holds as it is, and a 257 GiB P20's 150 MB/s it's raised to, 144 MiB/s
func TestPremiumToGP3Boundary(t *testing.T) {
	class := "provisioner: disk.csi.azure.com\nparameters: {skuName: Premium_LRS}"
	if params, r := raised(t, class, platform.AKS, platform.EKS, "256Gi"); params["throughput"] != nil || decisionOf(r, "storage-floor/fast") != nil {
		t.Errorf("256Gi %+v", params)
	}
	if params, r := raised(t, class, platform.AKS, platform.EKS, "257Gi"); params["throughput"] != "144" || params["iops"] != nil || decisionOf(r, "storage-floor/fast") != nil {
		t.Errorf("257Gi %+v", params)
	}
}

// raised translates a class named fast with a claim of each size, the target's zones named, and gives back the parameters written and the result
func raised(t *testing.T, class string, from, to platform.Distribution, sizes ...string) (map[string]any, *Result) {
	t.Helper()
	objs := []*unstructured.Unstructured{u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\n"+class)}
	for i, size := range sizes {
		objs = append(objs, u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: c"+string(rune('a'+i))+", namespace: shop}\nspec: {storageClassName: fast, resources: {requests: {storage: \""+size+"\"}}}"))
	}
	r, err := Translate(objs, from, to, load(t), nil, Source{Profile: zonal(to)})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "StorageClass", "fast")
	if p == nil || opAt(p, "/parameters") == nil {
		t.Fatalf("patch %+v", p)
	}
	return opAt(p, "/parameters").Value.(map[string]any), r
}

// check that a class moved from a disk whose performance goes by its size to gp3 or Premium SSD v2 is raised to what the source gives at its largest claim, not asked about,
// its throughput's IOPS raised with it, 0.25 MiB/s or MB/s a set IOPS, https://docs.aws.amazon.com/ebs/latest/userguide/general-purpose.html#gp3-performance
func TestSizeFloorRaises(t *testing.T) {
	for _, c := range []struct {
		name        string
		class       string
		from, to    platform.Distribution
		sizes       []string
		iopsK, thrK string
		iops, thr   any
	}{
		// pd-balanced at 1,000 GiB gives its shared 3,000 IOPS and 140 MiB/s and 6,000 and 280 by size, its smaller claim taking them too
		{"pd-balanced to gp3", "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-balanced}", platform.GKE, platform.EKS, []string{"100Gi", "1000Gi"}, "iops", "throughput", "9000", "420"},
		// 6,000 and 30,000 IOPS, 240 and 480 MiB/s, 720 MiB/s is 754.98 MB/s, rounded up
		{"pd-ssd to Premium SSD v2", "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-ssd}", platform.GKE, platform.AKS, []string{"1000Gi"}, "DiskIOPSReadWrite", "DiskMBpsReadWrite", "36000", "755"},
		// a 7 GiB pd-balanced's 3,042 IOPS and 141.96 MiB/s, 149 MB/s, a 7 GiB Premium SSD v2 takes, above Azure's 6 GiB
		{"pd-balanced 7Gi to Premium SSD v2", "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-balanced}", platform.GKE, platform.AKS, []string{"7Gi"}, "DiskIOPSReadWrite", "DiskMBpsReadWrite", "3042", "149"},
		// P50's 7,500 IOPS and 250 MB/s, 239 MiB/s
		{"Premium ZRS 2Ti to gp3", "provisioner: disk.csi.azure.com\nparameters: {skuName: Premium_ZRS}", platform.AKS, platform.EKS, []string{"2Ti"}, "iops", "throughput", "7500", "239"},
		// pd-balanced at 5,000 GiB gives 33,000 IOPS and its most, 1,200 MiB/s
		{"pd-balanced at its throughput's most", "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-balanced}", platform.GKE, platform.EKS, []string{"5000Gi"}, "iops", "throughput", "33000", "1200"},
		// gp2's 9,000 IOPS at 3,000 GiB and 250 MiB/s
		{"gp2 to Premium SSD v2", "provisioner: ebs.csi.aws.com\nparameters: {type: gp2}", platform.EKS, platform.AKS, []string{"3000Gi"}, "DiskIOPSReadWrite", "DiskMBpsReadWrite", "9000", "263"},
	} {
		params, r := raised(t, c.class, c.from, c.to, c.sizes...)
		if params[c.iopsK] != c.iops || params[c.thrK] != c.thr || decisionOf(r, "storage-floor/fast") != nil {
			t.Errorf("%s: %+v %+v", c.name, params, decisionOf(r, "storage-floor/fast"))
		}
	}
	// a throughput above gp3's 0.25 MiB/s an IOPS raises its IOPS too, a P30 E's 750 MB/s at 3,000 IOPS isn't, but Standard SSD at 32 TiB, 6,000 IOPS and 750 MB/s, 716 MiB/s, needs 2,864, under its 6,000
	params, _ := raised(t, "provisioner: disk.csi.azure.com\nparameters: {skuName: StandardSSD_LRS}", platform.AKS, platform.EKS, "32000Gi")
	if params["iops"] != "6000" || params["throughput"] != "716" {
		t.Errorf("Standard SSD %+v", params)
	}
}

// check that Azure's Standard SSD and Standard HDD, whose figures are "up to", give what their size gives as the source and nothing SetDrift can say as the target
// https://learn.microsoft.com/azure/virtual-machines/disks-types#standard-ssds read 2026-12-29
func TestUpToNotTarget(t *testing.T) {
	aks := load(t).For(platform.AKS)
	tier := &capability.StorageTier{Tier: "general-ssd", Parameter: "skuName"}
	for _, sku := range []string{"StandardSSD_LRS", "StandardSSD_ZRS", "Standard_LRS"} {
		params := map[string]string{"skuName": sku}
		if src := gives(&aks.Translate, tier, params, 100, false); !src.iopsOK || src.iops != 500 {
			t.Errorf("%s as the source %+v", sku, src)
		}
		if tgt := gives(&aks.Translate, tier, params, 100, true); tgt.iopsOK || tgt.thrOK || !tgt.sized {
			t.Errorf("%s as the target %+v", sku, tgt)
		}
	}
}

// check raise's limits on a made-up source disk of 1,000 IOPS and the throughput given, to a gp3-like target, 500 IOPS a GiB and 0.25 MiB/s an IOPS, 80,000 and 2,000 at most
func TestRaiseLimits(t *testing.T) {
	pf := &capability.Performance{IOPS: "iops", Throughput: "throughput", MaxIOPS: 80000, MaxThroughput: 2000, BaseIOPS: 3000, BaseThroughput: 125, MaxIOPSPerGi: 500, MaxThroughputPerIOPS: 0.25}
	tt := &capability.StorageTier{Tier: "general-ssd", Parameter: "type", Performance: pf}
	src := &capability.StorageTier{Tier: "general-ssd", Parameter: "type"}
	tr := &translator{tgt: &capability.Platform{}}
	for _, c := range []struct {
		name      string
		thr, gi   int
		iops, out any
	}{
		// 1,000 MiB/s needs 4,000 IOPS at 0.25 an IOPS
		{"throughput raises IOPS", 1000, 100, "4000", "1000"},
		// a 7 GiB disk takes 3,500 IOPS, less than the 4,000 the throughput needs
		{"above the smallest claim's IOPS", 1000, 7, nil, nil},
		// 3,000 MiB/s is above 2,000, the most it takes
		{"above the most", 3000, 100, nil, nil},
		// 500 MiB/s needs 2,000 IOPS, under the 3,000 it has
		{"throughput alone", 500, 100, nil, "500"},
	} {
		srcTr := &capability.Translate{StorageBySize: map[string]capability.SizePerformance{"slow": {Sizes: []capability.DiskSize{{UpToGi: 1000, IOPS: 1000, Throughput: c.thr}}}}}
		newParams := map[string]any{}
		tr.raise(srcTr, src, tt, map[string]string{"type": "slow"}, map[string]string{"type": "gp3"}, newParams, []claimAt{{gi: c.gi}}, nil)
		if newParams["iops"] != c.iops || newParams["throughput"] != c.out {
			t.Errorf("%s: %+v", c.name, newParams)
		}
	}
}

// check that a class raised to Premium SSD v2 for a claim of 6 GiB or less isn't, Azure's rates applying only "After 6 GiB", so it's asked with no default, and the reason says a smaller claim made later may be refused
// https://learn.microsoft.com/azure/virtual-machines/disks-types#premium-ssd-v2-performance read 2026-12-29
func TestRaiseAboveSixGiB(t *testing.T) {
	class := "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-balanced}"
	// a 6 GiB pd-balanced's 3,036 IOPS and 142 MiB/s, 148 MB/s, are above the 3,000 and 125 a 6 GiB Premium SSD v2 takes
	if d := sizeFloorCase(t, class, platform.GKE, platform.AKS, zonal(platform.AKS), "6Gi"); d == nil || d.Default != "" || !strings.Contains(d.What, "at 6 GiB it gives 3000 IOPS and 125 MB/s where the source gives 3036 IOPS and 148 MB/s") {
		t.Errorf("6Gi %+v", d)
	}
	// pd-ssd at 1,000 GiB raised, a 5 GiB claim beside it isn't
	if d := sizeFloorCase(t, "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-ssd}", platform.GKE, platform.AKS, zonal(platform.AKS), "5Gi", "1000Gi"); d == nil || !strings.Contains(d.What, "at 1000 GiB it gives 3000 IOPS and 125 MB/s") {
		t.Errorf("5Gi and 1000Gi %+v", d)
	}
	_, r := raised(t, class, platform.GKE, platform.AKS, "7Gi")
	if p := patchFor(r, "StorageClass", "fast"); !strings.Contains(strings.Join(p.Why, "\n"), "A smaller claim made later on AKS may be refused: a disk below 7 GiB doesn't take them") {
		t.Errorf("reason %v", p.Why)
	}
}

// check that carried IOPS and throughput are made ones the class's smallest claim takes on gp3 and Premium SSD v2, the IOPS raised for the throughput's 0.25 an IOPS,
// and asked with no default where they can't be, below 7 GiB, above 500 IOPS a GiB, or with a claim of a size SetDrift can't read
// https://learn.microsoft.com/azure/virtual-machines/disks-types#premium-ssd-v2-performance read 2026-12-29
func TestCarryFits(t *testing.T) {
	for _, c := range []struct {
		name      string
		class     string
		size      string
		iops, thr any
		ask       string
	}{
		// 700 MiB/s is 735 MB/s, which a 4 GiB Premium SSD v2 doesn't take, so its 125 is written and asked
		{"gp3 700 at 4Gi", "provisioner: ebs.csi.aws.com\nparameters: {type: gp3, throughput: \"700\"}", "4Gi", "3000", "125", "at 4 GiB, its smallest claim, it takes 3000 IOPS and 125 MB/s where the source's class sets 3000 IOPS and 735 MB/s"},
		{"gp3 700 at 7Gi", "provisioner: ebs.csi.aws.com\nparameters: {type: gp3, throughput: \"700\"}", "7Gi", "3000", "735", ""},
		// 1,000 MiB/s is 1,049 MB/s, which needs 4,196 IOPS, and a 7 GiB disk takes 3,500, so 875 MB/s
		{"gp3 1000 at 7Gi", "provisioner: ebs.csi.aws.com\nparameters: {type: gp3, throughput: \"1000\"}", "7Gi", "3500", "875", "at 7 GiB, its smallest claim, it takes 3500 IOPS and 875 MB/s where the source's class sets 3000 IOPS and 1049 MB/s"},
		// gp2's 128 MiB/s up to 170 GiB, 135 MB/s, which a 5 GiB Premium SSD v2 doesn't take
		{"gp2 at 5Gi", "provisioner: ebs.csi.aws.com\nparameters: {type: gp2}", "5Gi", "3000", "125", "at 5 GiB it gives 3000 IOPS and 125 MB/s where the source gives 100 IOPS and 134 MB/s"},
		// 750 MiB/s is 787 MB/s, which needs 3,148 IOPS at 0.25 MB/s an IOPS
		{"gp3 750 raises IOPS", "provisioner: ebs.csi.aws.com\nparameters: {type: gp3, throughput: \"750\"}", "100Gi", "3148", "787", ""},
		// a 10 GiB Premium SSD v2 takes 5,000 IOPS
		// io2's 10,000 IOPS give 2,560 MiB/s, 0.256 an IOPS, 2,685 MB/s, above the 2,000 Premium SSD v2 takes, so it's capped and asked
		// https://docs.aws.amazon.com/ebs/latest/userguide/provisioned-iops.html read 2026-12-29
		{"io2 10000 at 10Gi", "provisioner: ebs.csi.aws.com\nparameters: {type: io2, iops: \"10000\"}", "10Gi", "5000", "1250", "at 10 GiB, its smallest claim, it takes 5000 IOPS and 1250 MB/s"},
		{"io2 10000 at 20Gi", "provisioner: ebs.csi.aws.com\nparameters: {type: io2, iops: \"10000\"}", "20Gi", "10000", "2000", "2560 MiB/s (2685 MB/s) is above 2000, the most AKS's premium-ssd class takes"},
		// io2's 3,000 IOPS give 768 MiB/s, 806 MB/s, which needs 3,224 IOPS at 0.25 MB/s an IOPS
		{"io2 3000 at 20Gi", "provisioner: ebs.csi.aws.com\nparameters: {type: io2, iops: \"3000\"}", "20Gi", "3224", "806", ""},
		// gp3's own 125 MiB/s, which the class doesn't set, is 132 MB/s rounded up, above Premium SSD v2's 125
		{"a size SetDrift can't read", "provisioner: ebs.csi.aws.com\nparameters: {type: gp3, iops: \"6000\"}", "lots", "6000", "132", "with a claim of a size SetDrift can't read, which may be smaller than the 12 GiB a disk needs"},
	} {
		objs := []*unstructured.Unstructured{
			u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\n"+c.class),
			u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: {storageClassName: fast, resources: {requests: {storage: \""+c.size+"\"}}}"),
		}
		r, err := Translate(objs, platform.EKS, platform.AKS, load(t), nil, Source{Profile: zonal(platform.AKS)})
		if err != nil {
			t.Fatal(err)
		}
		d := decisionOf(r, "storage-floor/fast")
		switch {
		case c.ask == "" && d != nil:
			t.Errorf("%s: asked %s", c.name, d.What)
		case c.ask != "" && (d == nil || d.Default != "" || !strings.Contains(d.What, c.ask)):
			t.Errorf("%s: decision %+v", c.name, d)
		}
		// with it decided, the values written are ones the claim takes
		r, _ = Translate(objs, platform.EKS, platform.AKS, load(t), []Decision{{Feature: "storage-floor/fast", Choose: BelowSource}}, Source{Profile: zonal(platform.AKS)})
		p := patchFor(r, "StorageClass", "fast")
		if p == nil || opAt(p, "/parameters") == nil {
			t.Fatalf("%s: patch %+v", c.name, p)
		}
		params := opAt(p, "/parameters").Value.(map[string]any)
		if params["DiskIOPSReadWrite"] != c.iops || params["DiskMBpsReadWrite"] != c.thr {
			t.Errorf("%s: %+v", c.name, params)
		}
	}
}

// check that a claim naming a VolumeAttributesClass counts toward the smallest claim raise fits, unless its attributes class sets both IOPS and throughput and is kept,
// gp2 at 3,000 GiB is 9,000 IOPS and 250 MiB/s, which a 7 GiB Premium SSD v2 doesn't take, it takes 3,500 IOPS
func TestRaiseCountsVACClaims(t *testing.T) {
	for _, c := range []struct {
		name, vac string
		raised    bool
	}{
		{"sets IOPS alone", "{iops: \"3500\"}", false},
		{"sets both", "{iops: \"3500\", throughput: \"130\"}", true},
		// within Premium SSD v2's own 3,000 and 125 MB/s, so it's left out, as decided, and its claim gets the StorageClass's
		{"sets both, left out", "{iops: \"3000\", throughput: \"100\"}", false},
		// 3,000 IOPS is the baseline, so only its 125 MiB/s, 132 MB/s, is written, and the claim's IOPS are the StorageClass's
		{"sets both, IOPS within the baseline", "{iops: \"3000\", throughput: \"125\"}", false},
	} {
		objs := []*unstructured.Unstructured{
			u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: ebs.csi.aws.com\nparameters: {type: gp2}"),
			u(t, "apiVersion: storage.k8s.io/v1\nkind: VolumeAttributesClass\nmetadata: {name: tuned}\ndriverName: ebs.csi.aws.com\nparameters: "+c.vac),
			u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: big, namespace: shop}\nspec: {storageClassName: fast, resources: {requests: {storage: 3000Gi}}}"),
			u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: small, namespace: shop}\nspec: {storageClassName: fast, volumeAttributesClassName: tuned, resources: {requests: {storage: 7Gi}}}"),
		}
		r, err := Translate(objs, platform.EKS, platform.AKS, load(t), []Decision{{Feature: "storage-floor/VolumeAttributesClass/tuned", Choose: BelowSource}}, Source{Profile: zonal(platform.AKS)})
		if err != nil {
			t.Fatal(err)
		}
		p := patchFor(r, "StorageClass", "fast")
		params := opAt(p, "/parameters").Value.(map[string]any)
		d := decisionOf(r, "storage-floor/fast")
		if c.raised && (params["DiskIOPSReadWrite"] != "9000" || d != nil) || !c.raised && (params["DiskIOPSReadWrite"] == "9000" || d == nil || d.Default != "") {
			t.Errorf("%s: %+v %+v", c.name, params, d)
		}
	}
}

// check that a claim naming no class counts for every class the source marks default, by either the annotation or its beta name, which Kubernetes still honors
// a 257 GiB P20's 150 MB/s raises both to 144 MiB/s
func TestSizeFloorSeveralDefaults(t *testing.T) {
	objs := []*unstructured.Unstructured{
		u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast, annotations: {storageclass.kubernetes.io/is-default-class: \"true\"}}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: Premium_LRS}"),
		u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: older, annotations: {storageclass.beta.kubernetes.io/is-default-class: \"true\"}}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: Premium_LRS}"),
		u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: {resources: {requests: {storage: 257Gi}}}"),
	}
	r, err := Translate(objs, platform.AKS, platform.EKS, load(t), nil, Source{Profile: zonal(platform.EKS)})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"fast", "older"} {
		p := patchFor(r, "StorageClass", name)
		if p == nil || opAt(p, "/parameters").Value.(map[string]any)["throughput"] != "144" {
			t.Errorf("%s: patch %+v", name, p)
		}
	}
}

// check that gp2's 128 MiB/s up to 170 GiB, which AWS gives as its maximum, counts on the source and isn't known on the target, its IOPS known on both
// https://docs.aws.amazon.com/ebs/latest/userguide/general-purpose.html#gp2-performance read 2026-12-29
func TestGP2ThroughputUpTo(t *testing.T) {
	eks := load(t).For(platform.EKS)
	tier := &capability.StorageTier{Tier: "general-ssd", Parameter: "type"}
	params := map[string]string{"type": "gp2"}
	if src := gives(&eks.Translate, tier, params, 100, false); !src.thrOK || src.thr != 128<<20 || src.iops != 300 {
		t.Errorf("as the source %+v", src)
	}
	if tgt := gives(&eks.Translate, tier, params, 100, true); tgt.thrOK || !tgt.iopsOK || tgt.iops != 300 {
		t.Errorf("as the target %+v", tgt)
	}
	if tgt := gives(&eks.Translate, tier, params, 400, true); !tgt.thrOK || tgt.thr != 250<<20 {
		t.Errorf("at 400 GiB as the target %+v", tgt)
	}
}

// check that a VolumeAttributesClass's carried IOPS are fitted to the claims naming it, and one setting only throughput keeps its claims' StorageClass's IOPS, asked when they may be too few
// a 10 GiB Premium SSD v2 takes 5,000 IOPS, and 750 MiB/s, 787 MB/s, needs 3,148 IOPS at 0.25 MB/s an IOPS
func TestVACCarryFits(t *testing.T) {
	for _, c := range []struct {
		name, vac string
		iops, thr any
		ask       string
	}{
		{"IOPS above the claim's", "{iops: \"10000\"}", "5000", nil, "at 10 GiB, its smallest claim, it takes 5000 IOPS and 125 MB/s where the source's class sets 10000 IOPS"},
		{"throughput alone", "{throughput: \"750\"}", nil, "787", "needs more than 3000 IOPS"},
		{"throughput within the baseline's", "{throughput: \"700\"}", nil, "735", ""},
	} {
		objs := []*unstructured.Unstructured{
			u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: ebs.csi.aws.com\nparameters: {type: gp3}"),
			u(t, "apiVersion: storage.k8s.io/v1\nkind: VolumeAttributesClass\nmetadata: {name: tuned}\ndriverName: ebs.csi.aws.com\nparameters: "+c.vac),
			u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: {storageClassName: fast, volumeAttributesClassName: tuned, resources: {requests: {storage: 10Gi}}}"),
		}
		r, err := Translate(objs, platform.EKS, platform.AKS, load(t), nil, Source{Profile: zonal(platform.AKS)})
		if err != nil {
			t.Fatal(err)
		}
		d := decisionOf(r, "storage-floor/VolumeAttributesClass/tuned")
		switch {
		case c.ask == "" && d != nil:
			t.Errorf("%s: asked %s", c.name, d.What)
		case c.ask != "" && (d == nil || d.Default != "" || !strings.Contains(d.What, c.ask)):
			t.Errorf("%s: decision %+v", c.name, d)
		}
		r, _ = Translate(objs, platform.EKS, platform.AKS, load(t), []Decision{{Feature: "storage-floor/VolumeAttributesClass/tuned", Choose: BelowSource}, {Feature: "storage-floor/fast", Choose: BelowSource}}, Source{Profile: zonal(platform.AKS)})
		p := patchFor(r, "VolumeAttributesClass", "tuned")
		if p == nil || opAt(p, "/parameters") == nil {
			t.Fatalf("%s: patch %+v", c.name, p)
		}
		params := opAt(p, "/parameters").Value.(map[string]any)
		if params["DiskIOPSReadWrite"] != c.iops || params["DiskMBpsReadWrite"] != c.thr {
			t.Errorf("%s: %+v", c.name, params)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

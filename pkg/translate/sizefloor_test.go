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

// floorCase translates a class named fast, with a claim of each size on it, and gives back the storage-floor decision, nil when it isn't asked
func floorCase(t *testing.T, class string, from, to platform.Distribution, prof *targetprofile.Profile, sizes ...string) *Decision {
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
		{"pd-ssd 500Gi to Premium SSD", "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-ssd}", platform.GKE, platform.AKS, false, []string{"500Gi"}, "at 500 GiB it gives 2300 IOPS and 150 MB/s where the source gives 15000 IOPS and 251 MB/s"},
		{"io2 16000 to pd-ssd 100Gi", "provisioner: ebs.csi.aws.com\nparameters: {type: io2, iops: \"16000\"}", platform.EKS, platform.GKE, true, []string{"100Gi"}, "at 100 GiB it gives 3000 IOPS and 50 MB/s where the source gives 16000 IOPS"},
		// gp3 is raised to hold them, see TestSizeFloorRaises
		{"Premium ZRS 2Ti to gp3", "provisioner: disk.csi.azure.com\nparameters: {skuName: Premium_ZRS}", platform.AKS, platform.EKS, true, []string{"2Ti"}, ""},
		{"Standard SSD 16Ti to gp3", "provisioner: disk.csi.azure.com\nparameters: {skuName: StandardSSD_LRS}", platform.AKS, platform.EKS, true, []string{"16Ti"}, ""},
		// a 2 GiB gp3 takes 3,000 IOPS at most, so the class can't be raised to the 2 TiB claim's 7,500
		{"Premium ZRS 2Gi and 2Ti to gp3", "provisioner: disk.csi.azure.com\nparameters: {skuName: Premium_ZRS}", platform.AKS, platform.EKS, true, []string{"2Gi", "2Ti"}, "at 2048 GiB it gives 3000 IOPS and 131 MB/s where the source gives 7500 IOPS and 250 MB/s"},
		// Standard SSD and HDD give "up to" their figures, so on the target SetDrift can't say they hold anything
		{"st1 to Standard HDD", "provisioner: ebs.csi.aws.com\nparameters: {type: st1}", platform.EKS, platform.AKS, false, []string{"1Ti"}, "at 1024 GiB it gives performance SetDrift doesn't know where the source gives 500 IOPS and 41 MB/s"},
		// pd-standard writes at 1.5 IOPS a GiB, its reads' 0.75, so a 1 TiB disk's 1,536 is the source's, more than st1's 500, which counts the reads on the target
		{"pd-standard to st1", "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-standard}", platform.GKE, platform.EKS, false, []string{"1Ti"}, "at 1024 GiB it gives 500 IOPS and 41 MB/s where the source gives 1536 IOPS and 127 MB/s"},
		// pd-standard's 15,000 write IOPS at most, reached at 10,000 GiB
		{"pd-standard writes capped", "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-standard}", platform.GKE, platform.EKS, false, []string{"12000Gi"}, "where the source gives 15000 IOPS"},
		// pd-balanced's 3,000 IOPS and 140 MiB/s baseline is shared by the instance's disks, so a 1 GiB disk is sure only of its 6 IOPS, which gp3 holds
		{"standard-rwo 1Gi to gp3", "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-balanced}", platform.GKE, platform.EKS, false, []string{"1Gi"}, ""},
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
		d := floorCase(t, c.class, c.from, c.to, prof, c.sizes...)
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
// 100,000 IOPS on a VolumeAttributesClass, above the 80,000 Premium SSD v2 takes, its class gp3's 3,000 the same on both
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
	if d := decisionOf(r, "storage-floor/fast"); d == nil || d.Default != "" || !strings.Contains(d.What, "at 100 GiB with VolumeAttributesClass faster it gives 80000 IOPS") {
		t.Errorf("decision %+v", d)
	}
	// without it, gp3's 3,000 IOPS and 125 MiB/s are Premium SSD v2's own
	r, _ = Translate(objs[:1], platform.EKS, platform.AKS, load(t), nil, Source{Profile: zonal(platform.AKS)})
	if d := decisionOf(r, "storage-floor/fast"); d != nil {
		t.Errorf("asked without it %+v", d)
	}
}

// check that a claim's VolumeAttributesClass whose performance SetDrift doesn't know, st1's, which sets none, asks, with no default, as the source's claim gets what SetDrift can't say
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
	if d := decisionOf(r, "storage-floor/fast"); d == nil || d.Default != "" || !strings.Contains(d.What, "with VolumeAttributesClass slow it gives 3000 IOPS and 146 MB/s where the source gives performance SetDrift doesn't know") {
		t.Errorf("decision %+v", d)
	}
}

// check that a VolumeAttributesClass decided leave-out doesn't count for its claims on the target, whichever comes first in the export, the StorageClass or it
// gp3 with 16,000 IOPS and 600 MiB/s on a 100 GiB claim, GKE's class giving 3,000 IOPS without them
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
		if d := decisionOf(r, "storage-floor/fast"); d == nil || d.Default != "" || !strings.Contains(d.What, "at 100 GiB with VolumeAttributesClass faster it gives 3000 IOPS") {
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
		d := floorCase(t, c.class, c.from, c.to, nil, "100Gi")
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
		// pd-balanced at 1,000 GiB gives 6,000 IOPS and 280 MiB/s, its smaller claim taking them too
		{"pd-balanced to gp3", "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-balanced}", platform.GKE, platform.EKS, []string{"100Gi", "1000Gi"}, "iops", "throughput", "6000", "280"},
		// 480 MiB/s is 503.3 MB/s, rounded up
		{"pd-ssd to Premium SSD v2", "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-ssd}", platform.GKE, platform.AKS, []string{"1000Gi"}, "DiskIOPSReadWrite", "DiskMBpsReadWrite", "30000", "504"},
		// P50's 7,500 IOPS and 250 MB/s, 239 MiB/s
		{"Premium ZRS 2Ti to gp3", "provisioner: disk.csi.azure.com\nparameters: {skuName: Premium_ZRS}", platform.AKS, platform.EKS, []string{"2Ti"}, "iops", "throughput", "7500", "239"},
		// pd-balanced at 5,000 GiB gives 30,000 IOPS and its most, 1,200 MiB/s
		{"pd-balanced at its throughput's most", "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-balanced}", platform.GKE, platform.EKS, []string{"5000Gi"}, "iops", "throughput", "30000", "1200"},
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

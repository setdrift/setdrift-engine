// tests that a class moved to or from a disk whose performance goes by its size asks wherever SetDrift can't say the target holds the source's

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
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
		{"pd-ssd 500Gi to Premium SSD", "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-ssd}", platform.GKE, platform.AKS, false, []string{"500Gi"}, "at 500 GiB it gives 2300 IOPS and 150 MB/s where the source gives 21000 IOPS"},
		{"io2 16000 to pd-ssd 100Gi", "provisioner: ebs.csi.aws.com\nparameters: {type: io2, iops: \"16000\"}", platform.EKS, platform.GKE, true, []string{"100Gi"}, "at 100 GiB it gives 9000 IOPS"},
		{"Premium ZRS 2Ti to gp3", "provisioner: disk.csi.azure.com\nparameters: {skuName: Premium_ZRS}", platform.AKS, platform.EKS, true, []string{"2Ti"}, "where the source gives 7500 IOPS and 250 MB/s"},
		{"Standard SSD 16Ti to gp3", "provisioner: disk.csi.azure.com\nparameters: {skuName: StandardSSD_LRS}", platform.AKS, platform.EKS, true, []string{"16Ti"}, "where the source gives 4000 IOPS and 600 MB/s"},
		{"a claim above Premium SSD's table", "provisioner: disk.csi.azure.com\nparameters: {skuName: Premium_LRS}", platform.AKS, platform.EKS, true, []string{"40000Gi"}, "at 40000 GiB it gives 3000 IOPS and 131 MB/s where the source gives performance SetDrift doesn't know"},
		{"gp2 between 170 and 334 GiB", "provisioner: ebs.csi.aws.com\nparameters: {type: gp2}", platform.EKS, platform.AKS, true, []string{"250Gi"}, "where the source gives 750 IOPS"},
		{"a type with no table", "provisioner: pd.csi.storage.gke.io\nparameters: {type: hyperdisk-throughput}", platform.GKE, platform.AKS, true, []string{"500Gi"}, "where the source gives performance SetDrift doesn't know"},
		{"an EBS class without type on Auto Mode's driver", "provisioner: ebs.csi.eks.amazonaws.com\nparameters: {encrypted: \"true\"}", platform.EKS, platform.GKE, true, []string{"100Gi"}, "where the source gives performance SetDrift doesn't know"},
		{"skuName-less, Standard SSD, 100Gi", "provisioner: disk.csi.azure.com", platform.AKS, platform.EKS, true, []string{"100Gi"}, ""},
		{"skuName-less, Standard SSD, 8Ti", "provisioner: disk.csi.azure.com", platform.AKS, platform.EKS, true, []string{"8Ti"}, "where the source gives 2000 IOPS and 400 MB/s"},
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

// check the docs' Premium SSD to gp3 boundary, a 256 GiB P15's 125 MB/s gp3 holds and a 257 GiB P20's 150 MB/s it doesn't
func TestPremiumToGP3Boundary(t *testing.T) {
	class := "provisioner: disk.csi.azure.com\nparameters: {skuName: Premium_LRS}"
	if d := floorCase(t, class, platform.AKS, platform.EKS, zonal(platform.EKS), "256Gi"); d != nil {
		t.Errorf("256Gi asked %s", d.What)
	}
	if d := floorCase(t, class, platform.AKS, platform.EKS, zonal(platform.EKS), "257Gi"); d == nil || !strings.Contains(d.What, "where the source gives 2300 IOPS and 150 MB/s") {
		t.Errorf("257Gi decision %+v", d)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

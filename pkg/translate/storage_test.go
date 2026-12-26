// tests how a StorageClass translates between platforms, its tier, its performance settings and what cant carry over

package translate

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// storageCase takes a class's YAML, two platforms and claim sizes, translates the class with claims of those sizes, and gives back its new parameters, provisioner and the result
func storageCase(t *testing.T, class string, from, to platform.Distribution, claims ...string) (map[string]any, string, *Result) {
	t.Helper()
	objs := []*unstructured.Unstructured{u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\n"+class)}
	// adding a claim of each size on the class
	for i, size := range claims {
		objs = append(objs, u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: c"+string(rune('a'+i))+", namespace: shop}\nspec: {storageClassName: fast, resources: {requests: {storage: "+size+"}}}"))
	}
	// invoking Translate, its defined in translate.go
	r, err := Translate(objs, from, to, load(t), nil, Source{})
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

// notes takes a result and joins its notes, for the checks
func notes(r *Result) string { return strings.Join(r.Notes, "\n") }

// check that gp3's IOPS and throughput carry over to Premium SSD v2 and back, the same model on both, and what doesnt carry is said
func TestStorageCarriesPerformance(t *testing.T) {
	p, prov, r := storageCase(t, "provisioner: ebs.csi.eks.amazonaws.com\nparameters: {type: gp3, iops: \"6000\", throughput: \"250\", encrypted: \"true\", csi.storage.k8s.io/fstype: xfs}", platform.EKS, platform.AKS)
	// checking if the class became Premium SSD v2 with the same IOPS, throughput and filesystem type
	if prov != "disk.csi.azure.com" || p["skuName"] != "PremiumV2_LRS" || p["DiskIOPSReadWrite"] != "6000" || p["DiskMBpsReadWrite"] != "250" || p["csi.storage.k8s.io/fstype"] != "xfs" {
		t.Errorf("to AKS %s %+v", prov, p)
	}
	// checking if the encryption setting is said as not carried over
	if !strings.Contains(notes(r), "settings encrypted=true don't carry over") {
		t.Errorf("encrypted isn't said:\n%s", notes(r))
	}
	p, _, _ = storageCase(t, "provisioner: disk.csi.azure.com\nparameters: {skuName: PremiumV2_LRS, cachingMode: None, DiskIOPSReadWrite: \"6000\", DiskMBpsReadWrite: \"250\"}", platform.AKS, platform.EKS)
	// checking if Premium SSD v2 comes back to EKS as gp3 with the same performance
	if p["type"] != "gp3" || p["iops"] != "6000" || p["throughput"] != "250" {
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
	// checking if Ultra at 300000 IOPS becomes io2 capped at 256000, with a note
	if p["type"] != "io2" || p["iops"] != "256000" || !strings.Contains(notes(r), "capped at 256000") {
		t.Errorf("Ultra 300000 %+v\n%s", p, notes(r))
	}
	// io2 without carried IOPS still sets them, io2 needs them
	p, _, _ = storageCase(t, "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-ssd}", platform.GKE, platform.EKS)
	// checking if pd-ssd becomes io2 with 3000 IOPS
	if p["type"] != "io2" || p["iops"] != "3000" {
		t.Errorf("pd-ssd %+v", p)
	}
	// IOPS per GiB isnt read elsewhere, and is said
	_, _, r = storageCase(t, "provisioner: ebs.csi.aws.com\nparameters: {type: io1, iopsPerGB: \"50\"}", platform.EKS, platform.AKS)
	// checking if the IOPS per GiB are said
	if !strings.Contains(notes(r), "sets 50 IOPS per GiB") {
		t.Errorf("per GiB %s", notes(r))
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
	_, _, r := storageCase(t, "provisioner: disk.csi.azure.com\nparameters: {skuName: StandardSSD_ZRS}", platform.AKS, platform.EKS)
	// checking if the translation stops for the choice, with no note or lost item yet
	d := decisionFor(r, "zone-redundancy/fast")
	if d == nil || !slices.Equal(d.Options, []string{MultiAZ, SingleZone}) || d.Default != "" || len(r.Undecided()) != 1 || len(r.Lost) != 0 {
		t.Fatalf("%+v\n%s", r.Decisions, notes(r))
	}
	// checking if multi-az gives the class gp3 with the loud note and one lost item
	objs := []*unstructured.Unstructured{u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: StandardSSD_ZRS}")}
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
	if !strings.Contains(notes(r), "sets 20000 IOPS, which GKE's premium-ssd class doesn't take") {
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
	p, _, r := storageCase(t, "provisioner: disk.csi.azure.com\nparameters: {skuName: UltraSSD_LRS, cachingMode: None, DiskIOPSReadWrite: \"380000\"}", platform.AKS, platform.GKE)
	// checking if Ultra at 380000 IOPS becomes Hyperdisk Extreme capped at 350000, with a note
	if p["type"] != "hyperdisk-extreme" || p["provisioned-iops-on-create"] != "350000" || !strings.Contains(notes(r), "capped at 350000") {
		t.Errorf("to GKE extreme %+v\n%s", p, notes(r))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

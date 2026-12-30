// tests that a disk type needing nodes most clusters don't have is never written without asking, and that a class is written within the sizes its cloud takes

package translate

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// ebsClass gives back an EBS StorageClass named fast with the parameters given
func ebsClass(params string) string {
	return "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: ebs.csi.aws.com\nparameters: {" + params + "}"
}

// fastClaim gives back a claim of the class fast of size
func fastClaim(size string) string {
	return "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: {storageClassName: fast, accessModes: [ReadWriteOnce], resources: {requests: {storage: " + size + "}}}"
}

// check that Hyperdisk Extreme and Ultra Disk are asked about in every mode, naming their nodes, smallest disk and cost, and each choice writes what it says
func TestSpecialTierAsked(t *testing.T) {
	for _, c := range []struct {
		what    string
		to      platform.Distribution
		mode    string
		class   string
		says    []string
		special string
		below   string
		typeKey string
	}{
		{"gp3 16000/1000 to GKE", platform.GKE, ModeSourceFloor, ebsClass(`type: gp3, iops: "16000", throughput: "1000"`), []string{"60 vCPUs", "64 GiB", "2 to 1200 IOPS per GiB", "bills"}, "hyperdisk-extreme", "pd-ssd", "type"},
		{"io2 6000 to GKE", platform.GKE, ModeSourceFloor, ebsClass(`type: io2, iops: "6000"`), []string{"60 vCPUs"}, "hyperdisk-extreme", "pd-ssd", "type"},
		{"io2 100000 to AKS in match", platform.AKS, ModeMatch, ebsClass(`type: io2, iops: "100000"`), []string{"--enable-ultra-ssd", "reservation charge"}, "UltraSSD_LRS", "PremiumV2_LRS", "skuName"},
		{"io2 20000 to AKS under source-floor", platform.AKS, ModeSourceFloor, ebsClass(`type: io2, iops: "20000"`), []string{"--enable-ultra-ssd"}, "UltraSSD_LRS", "PremiumV2_LRS", "skuName"},
	} {
		// AKS's profile names its zones, Ultra Disk and Premium SSD v2 attach only to VMs in a zone, so without them it's Premium SSD
		src := Source{Mode: c.mode}
		if c.to == platform.AKS {
			src = zonedAKS(src)
		}
		r := translateObjs(t, platform.EKS, c.to, nil, src, c.class)
		d := decisionFor(r, "storage-tier/fast")
		if d == nil || !slices.Equal(d.Options, []string{WithNodes, BelowSource, LeaveOut}) {
			t.Errorf("%s: not asked: %+v", c.what, r.Decisions)
			continue
		}
		for _, w := range c.says {
			if !strings.Contains(d.What, w) {
				t.Errorf("%s: the decision doesn't say %q: %s", c.what, w, d.What)
			}
		}
		for choice, want := range map[string]string{WithNodes: c.special, BelowSource: c.below} {
			earlier := []Decision{{Feature: "storage-tier/fast", Choose: choice, Basis: d.Basis}}
			r := translateObjs(t, platform.EKS, c.to, earlier, src, c.class)
			if got := fmt.Sprint(zoneClassParams(r, "fast")[c.typeKey]); got != want {
				t.Errorf("%s, %s: wrote %s, want %s: %+v", c.what, choice, got, want, zoneClassParams(r, "fast"))
			}
			if choice == WithNodes && !strings.Contains(notes(r), "bills by") {
				t.Errorf("%s, %s: no cost note: %q", c.what, choice, notes(r))
			}
		}
		earlier := []Decision{{Feature: "storage-tier/fast", Choose: LeaveOut, Basis: d.Basis}}
		if p := patchFor(translateObjs(t, platform.EKS, c.to, earlier, src, c.class), "StorageClass", "fast"); p == nil || !p.Delete {
			t.Errorf("%s: leave-out didn't leave it out: %+v", c.what, p)
		}
	}
	// a class whose tier any node attaches isn't asked about
	if r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{Mode: ModeSourceFloor}, ebsClass(`type: gp3, iops: "5000"`)); decisionFor(r, "storage-tier/fast") != nil {
		t.Errorf("%+v", r.Decisions)
	}
}

// check that a class written for claims of a size its cloud refuses says so, that the IOPS a large claim needs are raised, and that a claim of a built-in that would need special nodes is asked about
func TestSizeFit(t *testing.T) {
	// gp3 takes 500 IOPS per GiB, so 20,000 IOPS need 40 GiB on AKS's Premium SSD v2 too, and a smaller claim's class is capped at what it takes and asked about
	zonedMatch := zonedAKS(Source{Mode: ModeMatch})
	r := translateObjs(t, platform.EKS, platform.AKS, nil, zonedMatch, ebsClass(`type: gp3, iops: "20000"`), fastClaim("10Gi"))
	if d := decisionFor(r, "storage-floor/fast"); d == nil || !strings.Contains(d.What, "at 10 GiB, its smallest claim, it takes 5000 IOPS") {
		t.Errorf("%+v", r.Decisions)
	}
	if r := translateObjs(t, platform.EKS, platform.AKS, nil, zonedMatch, ebsClass(`type: gp3, iops: "20000"`), fastClaim("40Gi")); decisionFor(r, "storage-floor/fast") != nil || strings.Contains(notes(r), "stays Pending") {
		t.Errorf("%+v %q", r.Decisions, notes(r))
	}
	// Hyperdisk Extreme takes 2 IOPS per GiB at least, and 64 GiB at least
	earlier := func(r *Result) []Decision {
		d := decisionFor(r, "storage-tier/fast")
		if d == nil {
			t.Fatalf("not asked: %+v", r.Decisions)
		}
		return []Decision{{Feature: d.Feature, Choose: WithNodes, Basis: d.Basis}}
	}
	src := Source{Mode: ModeSourceFloor}
	class := ebsClass(`type: io2, iops: "6000"`)
	r = translateObjs(t, platform.EKS, platform.GKE, nil, src, class, fastClaim("4000Gi"))
	r = translateObjs(t, platform.EKS, platform.GKE, earlier(r), src, class, fastClaim("4000Gi"))
	if got := zoneClassParams(r, "fast")["provisioned-iops-on-create"]; got != "8000" {
		t.Errorf("IOPS %v, want 8000: %q", got, notes(r))
	}
	r = translateObjs(t, platform.EKS, platform.GKE, nil, src, class, fastClaim("20Gi"))
	r = translateObjs(t, platform.EKS, platform.GKE, earlier(r), src, class, fastClaim("20Gi"))
	if n := notes(r); !strings.Contains(n, "64 GiB at least") || !strings.Contains(n, "stays Pending") {
		t.Errorf("%q", n)
	}
}

// check the low findings: io2's throughput from its IOPS is said under match when the target gives less, Hyperdisk Throughput's IOPS from its throughput are its floor, and throughput above the free baseline costs more
func TestStorageLows(t *testing.T) {
	r := translateObjs(t, platform.EKS, platform.AKS, nil, zonedAKS(Source{Mode: ModeMatch}), ebsClass(`type: io2, iops: "20000"`))
	if !strings.Contains(notes(r), "--mode match doesn't carry") {
		t.Errorf("io2 to AKS: %q", notes(r))
	}
	r = translateObjs(t, platform.EKS, platform.GKE, nil, Source{Mode: ModeMatch}, ebsClass(`type: gp3, iops: "6000"`))
	if strings.Contains(notes(r), "--mode match doesn't carry") {
		t.Errorf("gp3 to GKE: %q", notes(r))
	}
	// Hyperdisk Throughput at 2,400 MiB/s gives 9,600 IOPS, so io2 gets them, not only the 9,375 its throughput needs
	r = translateObjs(t, platform.GKE, platform.EKS, nil, Source{Mode: ModeSourceFloor}, gkeClass("fast", "type: hyperdisk-throughput, provisioned-throughput-on-create: 2400Mi"))
	if p := zoneClassParams(r, "fast"); p["type"] != "io2" || p["iops"] != "9600" {
		t.Errorf("hyperdisk-throughput 2400Mi: %+v, want io2 at 9600: %q", p, notes(r))
	}
	r = translateObjs(t, platform.EKS, platform.AKS, nil, zonedAKS(Source{Mode: ModeSourceFloor}), ebsClass(`type: io1, iops: "3000"`))
	if !strings.Contains(notes(r), "DiskMBpsReadWrite 525 MB/s is above its free 125") {
		t.Errorf("io1 to AKS: %q", notes(r))
	}
}

// check that a class written as a tier whose disks need something of the node some clusters don't have says so, on every path that writes one, like Premium SSD v2's zonal nodes
func TestAttachNote(t *testing.T) {
	const zonal = "attach only to nodes in a zone"
	const gp3Default = "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast, annotations: {storageclass.kubernetes.io/is-default-class: \"true\"}}\nprovisioner: ebs.csi.aws.com\nparameters: {type: gp3, iops: \"5000\"}"
	const noClass = "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 20Gi}}}"
	for what, r := range map[string]*Result{
		"a class translated in match":        translateObjs(t, platform.EKS, platform.AKS, nil, zonedAKS(Source{Mode: ModeMatch}), ebsClass(`type: gp3`), fastClaim("20Gi")),
		"a class translated in source-floor": translateObjs(t, platform.EKS, platform.AKS, nil, zonedAKS(Source{Mode: ModeSourceFloor}), ebsClass(`type: gp3, iops: "5000"`), fastClaim("20Gi")),
		"a built-in class a claim names":     translateObjs(t, platform.EKS, platform.AKS, nil, zonedAKS(Source{}), claimOf("gp3", "20Gi")),
		"the source's default class":         translateObjs(t, platform.EKS, platform.AKS, nil, zonedAKS(Source{Mode: ModeSourceFloor, ZonesRead: true}), gp3Default, noClass),
		"a class for claims naming none":     translateObjs(t, platform.GKE, platform.AKS, nil, zonedAKS(Source{Mode: ModeSourceFloor, ZonesRead: true}), noClass),
	} {
		if n := notes(r); !strings.Contains(n, zonal) {
			t.Errorf("%s: no attach note: %q", what, n)
		}
	}
	// a tier any node attaches says nothing
	if n := notes(translateObjs(t, platform.AKS, platform.EKS, nil, Source{Mode: ModeMatch}, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: PremiumV2_LRS}")); strings.Contains(n, zonal) {
		t.Errorf("to EKS: %q", n)
	}
}

// check the add-default write in defaultClass says a zonal tier attaches only in a zone, on a target variant with no default class whose general-ssd tier is zonal
// no shipped map reaches it today, only EKS's variants come with no default class and its tiers attach anywhere, so the test gives AKS's variants none
func TestAttachNoteAddDefault(t *testing.T) {
	m := load(t)
	for i := range m.For(platform.AKS).Variants {
		m.For(platform.AKS).Variants[i].NoDefaultClass = true
	}
	claim := "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 20Gi}}}"
	src := Source{Profile: &targetprofile.Profile{Target: targetprofile.Target{Platform: "aks", NoDefaultClass: true, Zones: []string{"1", "2", "3"}}}}
	r, err := Translate([]*unstructured.Unstructured{u(t, claim)}, platform.GKE, platform.AKS, m, nil, src)
	if err != nil {
		t.Fatal(err)
	}
	n := notes(r)
	if !strings.Contains(n, "marked the default, so they bind") || !strings.Contains(n, "StorageClass general-ssd: in most regions with availability zones") {
		t.Errorf("the class add-default wrote has no attach note: %q", n)
	}
}

// check a zone-redundant class source-floor writes carries no attach note of the tier's zonal class, which its disks dont have
// no shipped tier has both today, so the test gives GKE's general-ssd tier one
func TestAttachNoteRedundant(t *testing.T) {
	const zonal = "ZONAL CLASS ONLY"
	m := load(t)
	for i, tt := range m.For(platform.GKE).Translate.Storage {
		if tt.Tier == "general-ssd" {
			m.For(platform.GKE).Translate.Storage[i].Attach = zonal
		}
	}
	tr := func(class, mode string) (map[string]any, string) {
		r, err := Translate([]*unstructured.Unstructured{u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\n"+class)}, platform.AKS, platform.GKE, m, nil, Source{Mode: mode})
		if err != nil {
			t.Fatal(err)
		}
		return opAt(patchFor(r, "StorageClass", "fast"), "/parameters").Value.(map[string]any), notes(r)
	}
	if p, n := tr("provisioner: disk.csi.azure.com\nparameters: {skuName: Premium_ZRS}", ModeSourceFloor); p["replication-type"] != "regional-pd" || strings.Contains(n, zonal) {
		t.Errorf("the regional class: %+v %q", p, n)
	}
	if _, n := tr("provisioner: disk.csi.azure.com\nparameters: {skuName: StandardSSD_LRS}", ModeMatch); !strings.Contains(n, zonal) {
		t.Errorf("the zonal class has no attach note: %q", n)
	}
}

// check that a class written with more IOPS than a small Hyperdisk Balanced disk takes is capped at what its smallest claim takes and asked about, and a class that sets none, which gets what its size gives, isn't said to stay Pending
func TestSizeFitSmallHyperdisk(t *testing.T) {
	for size, refused := range map[string]bool{"4Gi": true, "7Gi": true, "8Gi": false} {
		r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{Mode: ModeMatch}, ebsClass(`type: gp3, iops: "4000"`), fastClaim(size))
		if d := decisionFor(r, "storage-floor/fast"); (d != nil && strings.Contains(d.What, "its smallest claim")) != refused {
			t.Errorf("%s: refused %v, want %v: %+v", size, !refused, refused, r.Decisions)
		}
	}
	if n := notes(translateObjs(t, platform.EKS, platform.GKE, nil, Source{Mode: ModeMatch}, ebsClass(`type: gp3`), fastClaim("4Gi"))); strings.Contains(n, "stays Pending") {
		t.Errorf("no IOPS: %q", n)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

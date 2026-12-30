// tests that a disk type needing nodes most clusters don't have is never written without asking, and that a class is written within the sizes its cloud takes

package translate

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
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
		r := translateObjs(t, platform.EKS, c.to, nil, Source{Mode: c.mode}, c.class)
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
			r := translateObjs(t, platform.EKS, c.to, earlier, Source{Mode: c.mode}, c.class)
			if got := fmt.Sprint(zoneClassParams(r, "fast")[c.typeKey]); got != want {
				t.Errorf("%s, %s: wrote %s, want %s: %+v", c.what, choice, got, want, zoneClassParams(r, "fast"))
			}
			if choice == WithNodes && !strings.Contains(notes(r), "bills by") {
				t.Errorf("%s, %s: no cost note: %q", c.what, choice, notes(r))
			}
		}
		earlier := []Decision{{Feature: "storage-tier/fast", Choose: LeaveOut, Basis: d.Basis}}
		if p := patchFor(translateObjs(t, platform.EKS, c.to, earlier, Source{Mode: c.mode}, c.class), "StorageClass", "fast"); p == nil || !p.Delete {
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
	// gp3 takes 500 IOPS per GiB, so 20,000 IOPS need 40 GiB on AKS's Premium SSD v2 too
	r := translateObjs(t, platform.EKS, platform.AKS, nil, Source{Mode: ModeMatch}, ebsClass(`type: gp3, iops: "20000"`), fastClaim("10Gi"))
	if n := notes(r); !strings.Contains(n, "20000 IOPS need 40 GiB") || !strings.Contains(n, "stays Pending") {
		t.Errorf("%q", n)
	}
	if n := notes(translateObjs(t, platform.EKS, platform.AKS, nil, Source{Mode: ModeMatch}, ebsClass(`type: gp3, iops: "20000"`), fastClaim("40Gi"))); strings.Contains(n, "stays Pending") {
		t.Errorf("%q", n)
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
	r := translateObjs(t, platform.EKS, platform.AKS, nil, Source{Mode: ModeMatch}, ebsClass(`type: io2, iops: "20000"`))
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
	r = translateObjs(t, platform.EKS, platform.AKS, nil, Source{Mode: ModeSourceFloor}, ebsClass(`type: io1, iops: "3000"`))
	if !strings.Contains(notes(r), "DiskMBpsReadWrite 525 MB/s is above its free 125") {
		t.Errorf("io1 to AKS: %q", notes(r))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// check that a class written as a tier whose disks need something of the node some clusters don't have says so, on every path that writes one, like Premium SSD v2's zonal nodes
func TestAttachNote(t *testing.T) {
	const zonal = "attach only to nodes in a zone"
	const gp3Default = "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast, annotations: {storageclass.kubernetes.io/is-default-class: \"true\"}}\nprovisioner: ebs.csi.aws.com\nparameters: {type: gp3, iops: \"5000\"}"
	const noClass = "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 20Gi}}}"
	for what, r := range map[string]*Result{
		"a class translated in match":        translateObjs(t, platform.EKS, platform.AKS, nil, Source{Mode: ModeMatch}, ebsClass(`type: gp3`), fastClaim("20Gi")),
		"a class translated in source-floor": translateObjs(t, platform.EKS, platform.AKS, nil, Source{Mode: ModeSourceFloor}, ebsClass(`type: gp3, iops: "5000"`), fastClaim("20Gi")),
		"a built-in class a claim names":     translateObjs(t, platform.EKS, platform.AKS, nil, Source{}, claimOf("gp3", "20Gi")),
		"the source's default class":         translateObjs(t, platform.EKS, platform.AKS, nil, Source{Mode: ModeSourceFloor, ZonesRead: true}, gp3Default, noClass),
		"a class for claims naming none":     translateObjs(t, platform.GKE, platform.AKS, nil, Source{Mode: ModeSourceFloor, ZonesRead: true}, noClass),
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

// check that a class written with more IOPS than a small Hyperdisk Balanced disk takes says so, and a class that sets none, which gets what its size gives, doesn't
func TestSizeFitSmallHyperdisk(t *testing.T) {
	for size, refused := range map[string]bool{"4Gi": true, "7Gi": true, "8Gi": false} {
		r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{Mode: ModeMatch}, ebsClass(`type: gp3, iops: "4000"`), fastClaim(size))
		if n := notes(r); strings.Contains(n, "4000 IOPS need 8 GiB") != refused {
			t.Errorf("%s: refused %v, want %v: %q", size, !refused, refused, n)
		}
	}
	if n := notes(translateObjs(t, platform.EKS, platform.GKE, nil, Source{Mode: ModeMatch}, ebsClass(`type: gp3`), fastClaim("4Gi"))); strings.Contains(n, "stays Pending") {
		t.Errorf("no IOPS: %q", n)
	}
}

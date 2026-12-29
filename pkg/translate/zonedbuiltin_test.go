// tests that a built-in class with a form on clusters in availability zones, like AKS's ZRS disks from 1.29, is read in the form the source had, never dropped to one zone silently

package translate

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/platform"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that an AKS claim of managed-csi is asked about its zone redundancy on EKS when the source ran in zones from 1.29, or the export doesn't say, and isn't otherwise
func TestZonedBuiltinClassSource(t *testing.T) {
	for name, c := range map[string]struct {
		src  Source
		asks bool
		sku  string
	}{
		"zoned, 1.29":             {Source{Zones: 3, ZonesRead: true, KubernetesVersion: "v1.29.4"}, true, "StandardSSD_ZRS"},
		"zoned, 1.33":             {Source{Zones: 1, ZonesRead: true, KubernetesVersion: "1.33.2"}, true, "StandardSSD_ZRS"},
		"zones unknown":           {Source{KubernetesVersion: "v1.33.2"}, true, "StandardSSD_ZRS"},
		"version unknown":         {Source{Zones: 3, ZonesRead: true}, true, "StandardSSD_ZRS"},
		"nothing known":           {Source{}, true, "StandardSSD_ZRS"},
		"zoned, 1.28":             {Source{Zones: 3, ZonesRead: true, KubernetesVersion: "v1.28.9"}, false, "StandardSSD_LRS"},
		"no availability zones":   {Source{Zones: 0, ZonesRead: true, KubernetesVersion: "v1.33.2"}, false, "StandardSSD_LRS"},
		"no zones, version unset": {Source{Zones: 0, ZonesRead: true}, false, "StandardSSD_LRS"},
	} {
		r := translateObjs(t, platform.AKS, platform.EKS, nil, c.src, claimOf("managed-csi", "10Gi"))
		d := decisionFor(r, "zone-redundancy/managed-csi")
		if (d != nil) != c.asks || (d != nil && d.Default != "") {
			t.Errorf("%s: decision %+v", name, d)
		}
		if !strings.Contains(strings.Join(r.Notes, " "), c.sku) {
			t.Errorf("%s: no %s in %q", name, c.sku, r.Notes)
		}
	}
	// answered single-zone, the class is written and the answer said
	r := translateObjs(t, platform.AKS, platform.EKS, []Decision{{Feature: "zone-redundancy/managed-csi", Choose: SingleZone}}, Source{Zones: 3, ZonesRead: true, KubernetesVersion: "v1.33.2"}, claimOf("managed-csi", "10Gi"))
	if addedClass(r, "managed-csi") == nil || !strings.Contains(strings.Join(r.Notes, " "), "one zone on EKS, as decided") {
		t.Errorf("%+v %q", r.Added, r.Notes)
	}
	// target-defaults takes the target's one zone without asking and says what's lost
	r = translateObjs(t, platform.AKS, platform.EKS, nil, Source{Zones: 3, ZonesRead: true, KubernetesVersion: "v1.33.2", Mode: ModeTargetDefaults}, claimOf("managed-csi", "10Gi"))
	if decisionFor(r, "zone-redundancy/managed-csi") != nil || len(r.Lost) == 0 {
		t.Errorf("%+v %+v", r.Decisions, r.Lost)
	}
	// managed-csi-premium has the same zoned form
	r = translateObjs(t, platform.AKS, platform.EKS, nil, Source{Zones: 3, ZonesRead: true, KubernetesVersion: "v1.33.2"}, claimOf("managed-csi-premium", "10Gi"))
	if decisionFor(r, "zone-redundancy/managed-csi-premium") == nil {
		t.Errorf("%+v", r.Decisions)
	}
}

// check that a class named managed-csi on an AKS target is left out in either of AKS's documented forms, LRS or ZRS, and the reason names both
func TestZonedBuiltinClassTarget(t *testing.T) {
	for _, sku := range []string{"StandardSSD_LRS", "StandardSSD_ZRS"} {
		r := translateObjs(t, platform.GKE, platform.AKS, nil, Source{},
			"apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: managed-csi}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: "+sku+"}", claimOf("managed-csi", "10Gi"))
		p := patchFor(r, "StorageClass", "managed-csi")
		if p == nil || !p.Delete || decisionFor(r, "builtin-class/managed-csi") != nil {
			t.Errorf("%s: %+v %+v", sku, p, r.Decisions)
			continue
		}
		if why := strings.Join(p.Why, " "); !strings.Contains(why, "skuName=StandardSSD_LRS, or skuName=StandardSSD_ZRS on a cluster in availability zones from Kubernetes 1.29") {
			t.Errorf("%s: %q", sku, why)
		}
	}
	// another SKU is asked about
	r := translateObjs(t, platform.GKE, platform.AKS, nil, Source{},
		"apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: managed-csi}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: Premium_ZRS}", claimOf("managed-csi", "10Gi"))
	if decisionFor(r, "builtin-class/managed-csi") == nil {
		t.Errorf("%+v", r.Decisions)
	}
}

// check that managed-csi-premium-v2, which AKS clusters come with from 1.35, is never written over on AKS, its claims bind with a note on the version, and from AKS its claims map to the target's class
func TestPremiumV2Builtin(t *testing.T) {
	r := translateObjs(t, platform.EKS, platform.AKS, nil, Source{}, claimOf("managed-csi-premium-v2", "10Gi"))
	if len(r.Decisions) != 0 || addedClass(r, "managed-csi-premium-v2") != nil || !strings.Contains(strings.Join(r.Notes, " "), "from Kubernetes 1.35") {
		t.Errorf("%+v %+v %q", r.Decisions, r.Added, r.Notes)
	}
	r = translateObjs(t, platform.GKE, platform.AKS, nil, Source{},
		"apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: managed-csi-premium-v2}\nprovisioner: pd.csi.storage.gke.io\nparameters: {type: hyperdisk-balanced}", claimOf("managed-csi-premium-v2", "10Gi"))
	if d := decisionFor(r, "builtin-class/managed-csi-premium-v2"); d == nil || d.Default != "" {
		t.Errorf("%+v", r.Decisions)
	}
	r = translateObjs(t, platform.AKS, platform.EKS, nil, Source{Zones: 3, ZonesRead: true, KubernetesVersion: "v1.35.0"}, claimOf("managed-csi-premium-v2", "10Gi"))
	if decisionFor(r, "claim-class/managed-csi-premium-v2") != nil || decisionFor(r, "zone-redundancy/managed-csi-premium-v2") != nil || addedClass(r, "managed-csi-premium-v2") == nil {
		t.Errorf("%+v %+v", r.Decisions, r.Added)
	}
}

// check that a class named like a built-in whose driver and parameters aren't documented, like GKE's standard, is asked about on the target, never left out as if it were that class
func TestUndocumentedBuiltinAsks(t *testing.T) {
	r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{},
		"apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: standard}\nprovisioner: ebs.csi.eks.amazonaws.com\nparameters: {type: gp3}", claimOf("standard", "10Gi"))
	d := decisionFor(r, "builtin-class/standard")
	if d == nil || !strings.Contains(d.What, "aren't documented") {
		t.Errorf("%+v", r.Decisions)
	}
}

// check that the shape counts availability zones, not the fault domain number AKS labels a node in a pool without zones with
func TestShapeAvailabilityZones(t *testing.T) {
	for name, c := range map[string]struct {
		zones map[string]int32
		want  int
	}{
		"AKS in zones":     {map[string]int32{"eastus2-1": 1, "eastus2-2": 1}, 2},
		"AKS fault domain": {map[string]int32{"0": 3}, 0},
		"EKS":              {map[string]int32{"us-east-1a": 2}, 1},
	} {
		s := &snapshotv1alpha1.Snapshot{Inventory: &snapshotv1alpha1.Inventory{Nodes: &snapshotv1alpha1.NodeSummary{Count: 3, Zones: c.zones}}}
		if got := ShapeOf(s).AvailabilityZones; got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
}

// check that the export's source carries the availability zones, whether the nodes were read and the Kubernetes version, which pick a built-in class's form
func TestExportSourceZones(t *testing.T) {
	src, err := exportSource(t.TempDir(), &kustomize.ExportInfo{KubernetesVersion: "v1.33.2"}, Shape{Nodes: 3, Zones: 1, AvailabilityZones: 0}, Options{})
	if err != nil || src.Zones != 0 || !src.ZonesRead || src.KubernetesVersion != "v1.33.2" {
		t.Errorf("%+v %v", src, err)
	}
	if src, _ := exportSource(t.TempDir(), nil, Shape{}, Options{}); src.ZonesRead {
		t.Errorf("no nodes read: %+v", src)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

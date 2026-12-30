// tests that a built-in class with a form on clusters in availability zones, like AKS's ZRS disks from 1.29, is read in the form the source had, never dropped to one zone silently

package translate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/capability"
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
	// a class of ZRS disks is asked about its zone redundancy, AKS's managed-csi is ZRS only on a cluster in zones from 1.29, which the target profile doesn't say, and LRS isn't
	for sku, asks := range map[string]bool{"StandardSSD_LRS": false, "StandardSSD_ZRS": true} {
		r := translateObjs(t, platform.GKE, platform.AKS, nil, Source{},
			"apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: managed-csi}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: "+sku+"}", claimOf("managed-csi", "10Gi"))
		if d := decisionFor(r, "zone-redundancy/managed-csi"); (d != nil) != asks || (d != nil && (d.Default != "" || !strings.Contains(d.What, "the target profile doesn't say the target's zones or version"))) {
			t.Errorf("%s: %+v", sku, d)
		}
	}
	// target-defaults binds them to AKS's class without asking and says what may be lost
	r := translateObjs(t, platform.GKE, platform.AKS, nil, Source{Mode: ModeTargetDefaults},
		"apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: managed-csi}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: StandardSSD_ZRS}", claimOf("managed-csi", "10Gi"))
	if p := patchFor(r, "StorageClass", "managed-csi"); p == nil || !p.Delete || decisionFor(r, "zone-redundancy/managed-csi") != nil || len(r.Lost) == 0 {
		t.Errorf("target-defaults: %+v %+v %+v", p, r.Decisions, r.Lost)
	}
	// from a zoned AKS cluster to AKS, a claim of managed-csi, which the export doesn't hold, is asked about too, but not from a cluster without zones
	prof := profile(t, "target:\n  platform: aks\n  region: westus3\n")
	for name, c := range map[string]struct {
		src  Source
		asks bool
	}{
		"zoned":        {Source{Zones: 3, ZonesRead: true, KubernetesVersion: "v1.33.2"}, true},
		"source-floor": {Source{Zones: 3, ZonesRead: true, KubernetesVersion: "v1.33.2", Mode: ModeSourceFloor}, true},
		"no zones":     {Source{Zones: 0, ZonesRead: true, KubernetesVersion: "v1.33.2"}, false},
	} {
		c.src.Profile = prof
		r := translateObjs(t, platform.AKS, platform.AKS, nil, c.src, claimOf("managed-csi", "10Gi"))
		if d := decisionFor(r, "zone-redundancy/managed-csi"); (d != nil) != c.asks || addedClass(r, "managed-csi") != nil {
			t.Errorf("AKS to AKS, %s: %+v %+v", name, r.Decisions, r.Added)
		}
	}
	r = translateObjs(t, platform.AKS, platform.AKS, nil, Source{Zones: 3, ZonesRead: true, KubernetesVersion: "v1.33.2", Mode: ModeTargetDefaults, Profile: prof}, claimOf("managed-csi", "10Gi"))
	if decisionFor(r, "zone-redundancy/managed-csi") != nil || len(r.Lost) == 0 {
		t.Errorf("AKS to AKS, target-defaults: %+v %+v", r.Decisions, r.Lost)
	}
	// another SKU is asked about
	r = translateObjs(t, platform.GKE, platform.AKS, nil, Source{},
		"apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: managed-csi}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: Premium_ZRS}", claimOf("managed-csi", "10Gi"))
	if decisionFor(r, "builtin-class/managed-csi") == nil {
		t.Errorf("%+v", r.Decisions)
	}
}

// check that source-floor keeps a zoned AKS source's disks in several zones where the target has a redundant class, GKE's regional disks, and says when the zoned form was assumed
func TestZonedBuiltinSourceFloor(t *testing.T) {
	r := translateObjs(t, platform.AKS, platform.GKE, nil, Source{Zones: 3, ZonesRead: true, KubernetesVersion: "v1.33.2", Mode: ModeSourceFloor}, claimOf("managed-csi", "10Gi"))
	sc := addedClass(r, "managed-csi")
	if decisionFor(r, "zone-redundancy/managed-csi") != nil || sc == nil || sc.Object["parameters"].(map[string]any)["replication-type"] != "regional-pd" {
		t.Errorf("%+v %+v", r.Decisions, r.Added)
	}
	if strings.Contains(strings.Join(r.Notes, " "), "taken to be") {
		t.Errorf("zones and version known, but said assumed: %q", r.Notes)
	}
	r = translateObjs(t, platform.AKS, platform.GKE, nil, Source{Mode: ModeSourceFloor}, claimOf("managed-csi", "10Gi"))
	if !strings.Contains(strings.Join(r.Notes, " "), "taken to be skuName=StandardSSD_ZRS, its form on a cluster in availability zones from Kubernetes 1.29, since the export doesn't say the source's zones or version") {
		t.Errorf("assumed form not said: %q", r.Notes)
	}
}

// check that a claim of AKS's default class, from a zoned AKS cluster, is asked about its zone redundancy on EKS like managed-csi
func TestZonedDefaultClass(t *testing.T) {
	r := translateObjs(t, platform.AKS, platform.EKS, nil, Source{Zones: 3, ZonesRead: true, KubernetesVersion: "v1.33.2"}, claimOf("default", "10Gi"))
	if d := decisionFor(r, "zone-redundancy/default"); d == nil || d.Default != "" {
		t.Errorf("%+v", r.Decisions)
	}
}

// check that the StorageClasses the source's snapshot records come before its nodes and version, and one by the name with another driver isn't read as the built-in
func TestZonedBuiltinRecorded(t *testing.T) {
	zoned := Source{Zones: 3, ZonesRead: true, KubernetesVersion: "v1.33.2"}
	for name, c := range map[string]struct {
		src  Source
		cls  capability.StorageClass
		asks string
	}{
		"recorded LRS on a zoned cluster": {zoned, capability.StorageClass{Provisioner: "disk.csi.azure.com", Parameters: map[string]string{"skuName": "StandardSSD_LRS"}}, ""},
		"recorded ZRS without zones":      {Source{Zones: 0, ZonesRead: true, KubernetesVersion: "v1.33.2"}, capability.StorageClass{Provisioner: "disk.csi.azure.com", Parameters: map[string]string{"skuName": "StandardSSD_ZRS"}}, "zone-redundancy/managed-csi"},
		"recorded with another driver":    {zoned, capability.StorageClass{Provisioner: "ebs.csi.aws.com", Parameters: map[string]string{"type": "gp3"}}, "claim-class/managed-csi"},
		"recorded closed to the network":  {zoned, capability.StorageClass{Provisioner: "disk.csi.azure.com", Parameters: map[string]string{"skuName": "StandardSSD_LRS", "networkAccessPolicy": "DenyAll"}}, "claim-class/managed-csi"},
		"recorded with its own key":       {zoned, capability.StorageClass{Provisioner: "disk.csi.azure.com", Parameters: map[string]string{"skuName": "StandardSSD_LRS", "diskEncryptionSetID": "<des>"}}, "claim-class/managed-csi"},
		"recorded with an unknown SKU":    {Source{Zones: 0, ZonesRead: true, KubernetesVersion: "v1.33.2"}, capability.StorageClass{Provisioner: "disk.csi.azure.com", Parameters: map[string]string{"skuName": "PremiumV3_ZRS"}}, "claim-class/managed-csi"},
		"recorded with no parameters":     {zoned, capability.StorageClass{Provisioner: "disk.csi.azure.com"}, "claim-class/managed-csi"},
	} {
		c.src.StorageClasses = map[string]capability.StorageClass{"managed-csi": c.cls}
		r := translateObjs(t, platform.AKS, platform.EKS, nil, c.src, claimOf("managed-csi", "10Gi"))
		var got []string
		for _, d := range r.Decisions {
			got = append(got, d.Feature)
		}
		if strings.Join(got, ",") != c.asks {
			t.Errorf("%s: asked %v, want %q", name, got, c.asks)
		}
		if n := strings.Join(r.Notes, " "); strings.Contains(n, ", )") || strings.Contains(n, ", ,") || (len(c.cls.Parameters) == 0 && !strings.Contains(n, "as disk.csi.azure.com with no parameters")) || (c.asks == "claim-class/managed-csi" && !strings.Contains(n, "The source's snapshot records StorageClass managed-csi as "+classText(c.cls)+", which isn't AKS's managed-csi")) {
			t.Errorf("%s: %q", name, n)
		}
	}
}

// check that the export's source carries the StorageClasses its snapshot's profile records, and which it marked default
func TestShapeStorageClasses(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{Inventory: &snapshotv1alpha1.Inventory{Profile: &snapshotv1alpha1.Profile{StorageClasses: []*snapshotv1alpha1.ProfileStorageClass{{Name: "managed-csi", Provisioner: "disk.csi.azure.com", Parameters: map[string]string{"skuName": "StandardSSD_ZRS"}, Default: true}}}}}
	src, err := exportSource(t.TempDir(), nil, ShapeOf(s), nil, Options{})
	if c := src.StorageClasses["managed-csi"]; err != nil || c.Provisioner != "disk.csi.azure.com" || c.Parameters["skuName"] != "StandardSSD_ZRS" || !c.Default {
		t.Errorf("%+v %v", src.StorageClasses, err)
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
	src, err := exportSource(t.TempDir(), &kustomize.ExportInfo{KubernetesVersion: "v1.33.2"}, Shape{Nodes: 3, Zones: 1, AvailabilityZones: 0}, nil, Options{})
	if err != nil || src.Zones != 0 || !src.ZonesRead || src.KubernetesVersion != "v1.33.2" {
		t.Errorf("%+v %v", src, err)
	}
	if src, _ := exportSource(t.TempDir(), nil, Shape{}, nil, Options{}); src.ZonesRead {
		t.Errorf("no nodes read: %+v", src)
	}
}

// aksDRClasses gives back the StorageClasses of the AKS fixture pkg/diff/testdata/oneside/aks-dr.json as a snapshot's profile records them, with AKS's own lowercase skuname
func aksDRClasses(t *testing.T) (map[string]capability.StorageClass, []string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "diff", "testdata", "oneside", "aks-dr.json"))
	if err != nil {
		t.Fatal(err)
	}
	var snap struct {
		Resources []struct {
			Manifest map[string]any `json:"manifest"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(b, &snap); err != nil {
		t.Fatal(err)
	}
	out := map[string]capability.StorageClass{}
	var docs []string
	for _, r := range snap.Resources {
		o := &unstructured.Unstructured{Object: r.Manifest}
		if o.GetKind() != "StorageClass" {
			continue
		}
		params, _, _ := unstructured.NestedStringMap(o.Object, "parameters")
		prov, _, _ := unstructured.NestedString(o.Object, "provisioner")
		out[o.GetName()] = capability.StorageClass{Provisioner: prov, Parameters: params, Default: o.GetAnnotations()[defaultClassAnnotation] == "true"}
		// the export's class, its metadata only its name, so only its driver and parameters are read against the built-in's
		held := o.DeepCopy()
		held.Object["metadata"] = map[string]any{"name": o.GetName()}
		y, err := yaml.Marshal(held.Object)
		if err != nil {
			t.Fatal(err)
		}
		docs = append(docs, string(y))
	}
	if _, ok := out["managed-csi"].Parameters["skuname"]; !ok {
		t.Fatalf("the fixture's managed-csi isn't written skuname: %+v", out["managed-csi"])
	}
	return out, docs
}

// check that AKS's built-in classes as a real AKS cluster records them, skuname in lowercase, are read as the built-ins, not asked about as other classes
// from AKS, recorded in the source's snapshot, and on AKS, held in the export with only its driver, parameters and fields
func TestBuiltinClassAKSLowercase(t *testing.T) {
	classes, docs := aksDRClasses(t)
	src := Source{Zones: 0, ZonesRead: true, KubernetesVersion: "v1.33.2", StorageClasses: classes}
	for _, cls := range []string{"managed-csi", "managed-csi-premium"} {
		r := translateObjs(t, platform.AKS, platform.EKS, nil, src, claimOf(cls, "10Gi"))
		if len(r.Decisions) != 0 || strings.Contains(strings.Join(r.Notes, " "), "isn't AKS's") || addedClass(r, cls) == nil {
			t.Errorf("%s from AKS: %+v %q", cls, r.Decisions, r.Notes)
		}
	}
	for i, doc := range docs {
		o := u(t, doc)
		r := translateObjs(t, platform.GKE, platform.AKS, nil, Source{}, doc, claimOf(o.GetName(), "10Gi"))
		if p := patchFor(r, "StorageClass", o.GetName()); p == nil || !p.Delete || decisionFor(r, "builtin-class/"+o.GetName()) != nil {
			t.Errorf("%d %s on AKS: %+v %+v", i, o.GetName(), p, r.Decisions)
		}
	}
}

// check that a class whose SKU is written twice with different values, skuName and skuname, is asked about, not read as either or as the default tier
func TestClassConflictingSKU(t *testing.T) {
	r := translateObjs(t, platform.AKS, platform.EKS, nil, Source{}, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: Premium_ZRS, skuname: StandardSSD_LRS}", claimOf("fast", "10Gi"))
	if decisionFor(r, "storage/fast") == nil {
		t.Errorf("%+v", r.Decisions)
	}
}

// check that on AKS a class with AKS's own driver and parameters and the addon manager's labels AKS puts on its classes is left out as AKS's own, and any other label is asked about by name
func TestBuiltinClassAddonLabels(t *testing.T) {
	for labels, asks := range map[string]bool{
		"{addonmanager.kubernetes.io/mode: EnsureExists, kubernetes.io/cluster-service: \"true\"}": false,
		"{addonmanager.kubernetes.io/mode: EnsureExists, team: shop}":                              true,
	} {
		r := translateObjs(t, platform.GKE, platform.AKS, nil, Source{},
			"apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: managed-csi, labels: "+labels+"}\nprovisioner: disk.csi.azure.com\nparameters: {skuname: StandardSSD_LRS}", claimOf("managed-csi", "10Gi"))
		d := decisionFor(r, "builtin-class/managed-csi")
		if (d != nil) != asks || (d != nil && (!strings.Contains(d.What, "label team=shop") || strings.Contains(d.What, "addonmanager"))) {
			t.Errorf("%s: %+v", labels, d)
		}
	}
}

// check that a class setting its zone parameter twice in different cases with different values, GKE's replication-type, is asked about, not read as either
func TestClassConflictingZoneParameter(t *testing.T) {
	r := translateObjs(t, platform.GKE, platform.EKS, nil, Source{}, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: pd.csi.storage.gke.io\nparameters: {type: pd-balanced, replication-type: regional-pd, Replication-Type: none}", claimOf("fast", "10Gi"))
	if decisionFor(r, "storage/fast") == nil {
		t.Errorf("%+v %+v", r.Decisions, r.Patches)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests the translation's mode: match by default and recorded, the planned modes refused, and a decision asked again in another mode

package translate

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that no mode is match, the other two are taken and recorded, and an unknown one is refused, naming all three
func TestModeChecked(t *testing.T) {
	objs := []*unstructured.Unstructured{u(t, "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a, namespace: shop}")}
	r, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil || r.Mode != ModeMatch {
		t.Fatalf("mode %q, %v", r.Mode, err)
	}
	for _, mode := range []string{ModeTargetDefaults, ModeSourceFloor} {
		if r, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{Mode: mode}); err != nil || r.Mode != mode {
			t.Errorf("%s: %q, %v", mode, r.Mode, err)
		}
	}
	if _, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{Mode: "closest"}); err == nil || !strings.Contains(err.Error(), `mode "closest" isn't one`) || !strings.Contains(err.Error(), ModeSourceFloor) {
		t.Errorf("closest: %v", err)
	}
}

// modeClass takes a class's YAML, two platforms and a mode, and gives back the class's new parameters, nil when it got none, and the result
func modeClass(t *testing.T, class string, from, to platform.Distribution, mode string) (map[string]any, *Result) {
	t.Helper()
	objs := []*unstructured.Unstructured{u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\n"+class)}
	r, err := Translate(objs, from, to, load(t), nil, Source{Mode: mode, Profile: zonal(to)})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "StorageClass", "fast")
	if p == nil || opAt(p, "/parameters") == nil {
		return nil, r
	}
	return opAt(p, "/parameters").Value.(map[string]any), r
}

// check that target-defaults writes the target's default class and carries no performance, saying so, and that match still carries it
func TestTargetDefaultsStorage(t *testing.T) {
	gp3 := "provisioner: ebs.csi.eks.amazonaws.com\nparameters: {type: gp3, iops: \"6000\"}"
	p, r := modeClass(t, gp3, platform.EKS, platform.AKS, ModeTargetDefaults)
	if p["skuName"] != "StandardSSD_LRS" || p["DiskIOPSReadWrite"] != nil || !strings.Contains(notes(r), "doesn't carry") {
		t.Errorf("to AKS %+v\n%s", p, notes(r))
	}
	if p, _ := modeClass(t, gp3, platform.EKS, platform.GKE, ModeTargetDefaults); p["type"] != "pd-balanced" {
		t.Errorf("to GKE %+v", p)
	}
	// checking if EKS, which marks no class default, gets its general-purpose class
	if p, r := modeClass(t, "provisioner: disk.csi.azure.com\nparameters: {skuName: Premium_LRS}", platform.AKS, platform.EKS, ModeTargetDefaults); p["type"] != "gp3" || !strings.Contains(strings.Join(patchFor(r, "StorageClass", "fast").Why, " "), "mark no class default") {
		t.Errorf("to EKS %+v", p)
	}
	if p, _ := modeClass(t, gp3, platform.EKS, platform.AKS, ModeMatch); p["DiskIOPSReadWrite"] != "6000" {
		t.Errorf("match %+v", p)
	}
}

// check that source-floor raises a class to the lowest tier that holds the source's IOPS, and asks when none does
func TestSourceFloorStorage(t *testing.T) {
	p, r := modeClass(t, "provisioner: ebs.csi.eks.amazonaws.com\nparameters: {type: gp3, iops: \"90000\"}", platform.EKS, platform.AKS, ModeSourceFloor)
	if p["skuName"] != "UltraSSD_LRS" || p["DiskIOPSReadWrite"] != "90000" {
		t.Errorf("raised %+v\n%+v", p, r.Patches)
	}
	// checking if a class no target tier holds is a decision with no default
	ultra := "provisioner: disk.csi.azure.com\nparameters: {skuName: UltraSSD_LRS, cachingMode: None, DiskIOPSReadWrite: \"400000\"}"
	_, r = modeClass(t, ultra, platform.AKS, platform.GKE, ModeSourceFloor)
	d := decisionFor(r, "storage-floor/fast")
	if d == nil || !slices.Equal(d.Options, []string{BelowSource, LeaveOut}) || d.Default != "" {
		t.Fatalf("%+v", r.Decisions)
	}
	// match caps it at Hyperdisk Extreme's 350,000, less than the source's, so it asks too, with no default
	if _, r := modeClass(t, ultra, platform.AKS, platform.GKE, ModeMatch); decisionFor(r, "storage-floor/fast") == nil || decisionFor(r, "storage-floor/fast").Default != "" {
		t.Errorf("match didn't ask: %+v", r.Decisions)
	}
}

// check that a decisions file choosing below-source reads, a choice the reader didnt know would be refused as a typo
func TestBelowSourceReads(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, DecisionsFile), []byte("- feature: storage-floor/fast\n  choose: below-source\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ds, err := ReadDecisions(dir); err != nil || len(ds) != 1 {
		t.Errorf("%+v %v", ds, err)
	}
}

// check that zone-redundant disks stay redundant under source-floor where the target can, are a decision where it can't, and go to one zone under target-defaults
func TestModeZoneRedundancy(t *testing.T) {
	zrs := "provisioner: disk.csi.azure.com\nparameters: {skuName: Premium_ZRS}"
	if p, r := modeClass(t, zrs, platform.AKS, platform.GKE, ModeSourceFloor); p["replication-type"] != "regional-pd" || decisionFor(r, "zone-redundancy/fast") != nil {
		t.Errorf("to GKE %+v %+v", p, r.Decisions)
	}
	if _, r := modeClass(t, zrs, platform.AKS, platform.EKS, ModeSourceFloor); decisionFor(r, "zone-redundancy/fast") == nil {
		t.Errorf("to EKS: no decision")
	}
	if _, r := modeClass(t, zrs, platform.AKS, platform.EKS, ModeTargetDefaults); decisionFor(r, "zone-redundancy/fast") != nil || !slices.ContainsFunc(r.Lost, func(l Lost) bool { return l.What == "StorageClass fast's zone redundancy" }) {
		t.Errorf("target-defaults %+v %+v", r.Decisions, r.Lost)
	}
}

// check that target-defaults writes the target's default exposure, but never makes an internal load balancer public, asking nothing
func TestTargetDefaultsExposure(t *testing.T) {
	svc := func(ann string) *unstructured.Unstructured {
		return u(t, "apiVersion: v1\nkind: Service\nmetadata: {name: web, namespace: shop, annotations: {"+ann+"}}\nspec: {type: LoadBalancer}")
	}
	internal := svc(`service.beta.kubernetes.io/azure-load-balancer-internal: "true"`)
	// checking if EKS's class defaults to internal, if so an internal one stays internal with no question
	r, err := Translate([]*unstructured.Unstructured{internal}, platform.AKS, platform.EKS, load(t), nil, Source{Mode: ModeTargetDefaults})
	if err != nil || decisionFor(r, "exposure/shop/web") != nil || opAt(patchFor(r, "Service", "web"), "/metadata/annotations/service.beta.kubernetes.io~1aws-load-balancer-scheme").Value != "internal" {
		t.Errorf("to EKS %v %+v", err, r.Decisions)
	}
	// checking if GKE's default, external, leaves an internal one internal, with nothing asked
	r, _ = Translate([]*unstructured.Unstructured{internal}, platform.AKS, platform.GKE, load(t), nil, Source{Mode: ModeTargetDefaults})
	if decisionFor(r, "exposure/shop/web") != nil || opAt(patchFor(r, "Service", "web"), "/metadata/annotations/networking.gke.io~1load-balancer-type").Value != "Internal" {
		t.Errorf("to GKE %+v", r.Decisions)
	}
	// checking if an external one takes EKS's default, internal
	ext := svc(`service.beta.kubernetes.io/azure-load-balancer-internal: "false"`)
	r, _ = Translate([]*unstructured.Unstructured{ext}, platform.AKS, platform.EKS, load(t), nil, Source{Mode: ModeTargetDefaults})
	if v := opAt(patchFor(r, "Service", "web"), "/metadata/annotations/service.beta.kubernetes.io~1aws-load-balancer-scheme").Value; v != "internal" {
		t.Errorf("external to EKS: %v", v)
	}
}

// check that the network policy decisions default by mode: require under match, accept-unenforced under target-defaults, nothing under source-floor
func TestModePolicyDefault(t *testing.T) {
	for mode, want := range map[string]string{ModeMatch: Require, ModeTargetDefaults: AcceptUnenforced, ModeSourceFloor: ""} {
		if got := (&translator{mode: mode}).policyDefault(Require); got != want {
			t.Errorf("%s: %q, want %q", mode, got, want)
		}
	}
}

// check that source-floor asks about an EKS ServiceAccount with no role, which a Pod Identity association may give one the export can't see, as match does, and --cloud doesn't
func TestSourceFloorIdentity(t *testing.T) {
	sa := "apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: orders, namespace: shop}"
	dep := "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: orders, namespace: shop}\nspec: {template: {spec: {serviceAccountName: orders, containers: [{name: app, image: nginx}]}}}"
	r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{Mode: ModeSourceFloor}, sa, dep)
	if d := decisionFor(r, "identity-trace/shop/orders"); d == nil || !strings.Contains(d.What, "Pod Identity") || !strings.Contains(d.What, "AWS API") {
		t.Fatalf("%+v", r.Decisions)
	}
	if r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{}, sa, dep); decisionFor(r, "identity-trace/shop/orders") == nil {
		t.Errorf("match: %+v", r.Decisions)
	}
	if r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{Mode: ModeSourceFloor, CloudRead: true}, sa, dep); decisionFor(r, "identity-trace/shop/orders") != nil {
		t.Errorf("--cloud: %+v", r.Decisions)
	}
}

// check that match leaves a decision's basis as earlier versions wrote it, so their choices carry over, and another mode asks again
func TestModeInDecisionBasis(t *testing.T) {
	d := Decision{Feature: "exposure/shop/web", Options: []string{"internal", "external"}, Basis: "abc123"}
	earlier := map[string]Decision{d.Feature: {Feature: d.Feature, Choose: "internal", Basis: "abc123"}}
	match := &translator{mode: ModeMatch, chosen: earlier, r: &Result{}}
	if got := match.decide(d); got != "internal" {
		t.Errorf("match: %q, want the earlier choice", got)
	}
	other := &translator{mode: ModeSourceFloor, chosen: earlier, r: &Result{}}
	if got := other.decide(d); got != "" || other.r.Decisions[0].Previous != "internal" {
		t.Errorf("source-floor: %q %+v, want it asked again", got, other.r.Decisions[0])
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests that claims naming no class, which the source's default class served, keep its zone redundancy or have it decided, like a claim naming the class

package translate

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/verify"
)

// shopDB is a StatefulSet whose claim template names no class, so the source's default class served it
const shopDB = "apiVersion: apps/v1\nkind: StatefulSet\nmetadata: {name: db, namespace: shop}\nspec:\n  serviceName: db\n  selector: {matchLabels: {app: db}}\n  template:\n    metadata: {labels: {app: db}}\n    spec: {containers: [{name: db, image: postgres}]}\n  volumeClaimTemplates:\n  - metadata: {name: data}\n    spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 10Gi}}}"

// check that from a zoned AKS cluster a claim template naming no class is asked about its zone redundancy on each target in match and source-floor,
// that source-floor on GKE writes its regional disks and names the class on the template, that target-defaults says what's lost, and that a source outside zones needs none of it
func TestDefaultClassZones(t *testing.T) {
	aks := profile(t, "target:\n  platform: aks\n  region: westus3\n")
	for _, to := range []platform.Distribution{platform.EKS, platform.GKE, platform.AKS} {
		for _, mode := range []string{ModeMatch, ModeSourceFloor, ModeTargetDefaults} {
			src := Source{Zones: 3, ZonesRead: true, KubernetesVersion: "v1.33.2", Mode: mode}
			if to == platform.AKS {
				src.Profile = aks
			}
			r := translateObjs(t, platform.AKS, to, nil, src, shopDB)
			d := decisionFor(r, "zone-redundancy/default")
			keeps := mode == ModeSourceFloor && to == platform.GKE
			switch {
			case mode == ModeTargetDefaults:
				if d != nil || len(r.Lost) == 0 {
					t.Errorf("%s %s: %+v %+v", to, mode, d, r.Lost)
				}
			case keeps:
				sc := addedClass(r, "default")
				p := patchFor(r, "StatefulSet", "db")
				if d != nil || sc == nil || sc.Object["parameters"].(map[string]any)["replication-type"] != "regional-pd" || p == nil || !strings.Contains(opsText(p), "/spec/volumeClaimTemplates/0/spec/storageClassName=default") {
					t.Errorf("%s %s: %+v %+v %+v", to, mode, d, r.Added, p)
				}
			default:
				// on AKS the claims get its own default, which keeps disks in several zones only on a cluster in zones, which the target profile doesn't say
				if d == nil || d.Default != "" || (to == platform.AKS) != strings.Contains(d.What, "the target profile doesn't say the target's zones or version") {
					t.Errorf("%s %s: %+v", to, mode, r.Decisions)
				}
			}
			// a source outside availability zones kept its disks in one zone, so nothing is said
			src.Zones = 0
			if r := translateObjs(t, platform.AKS, to, nil, src, shopDB); decisionFor(r, "zone-redundancy/default") != nil || len(r.Lost) != 0 || addedClass(r, "default") != nil {
				t.Errorf("%s %s, no zones: %+v %+v", to, mode, r.Decisions, r.Lost)
			}
		}
	}
}

// opsText gives back a patch's operations as path=value, for a test to look for one
func opsText(p *Patch) string {
	var out []string
	for _, op := range p.Ops {
		out = append(out, fmt.Sprintf("%s=%v", op.Path, op.Value))
	}
	return strings.Join(out, " ")
}

// zoned is an AKS source in availability zones on a Kubernetes version whose built-in classes keep disks in several
func zoned(mode string) Source {
	return Source{Zones: 3, ZonesRead: true, KubernetesVersion: "v1.33.2", Mode: mode}
}

// overlayBuilds takes yaml documents, translates them and writes the overlay, and fails the test unless kustomize builds it, giving back what it built
func overlayBuilds(t *testing.T, from, to platform.Distribution, earlier []Decision, src Source, docs ...string) []*unstructured.Unstructured {
	t.Helper()
	var objs []*unstructured.Unstructured
	for _, d := range docs {
		objs = append(objs, u(t, d))
	}
	root := writeSet(t, objs)
	r, err := Translate(objs, from, to, load(t), earlier, src)
	if err != nil {
		t.Fatal(err)
	}
	if und := r.Undecided(); len(und) > 0 {
		t.Fatalf("stopped for decisions: %+v", und)
	}
	if err := Write(root, r, []string{"set"}, "test", RestoreInfo{}); err != nil {
		t.Fatal(err)
	}
	// invoking verify.Build to build the overlay as kustomize does, its defined in pkg/verify/dryrun.go
	out, err := verify.Build(root, filepath.Join(root, filepath.FromSlash(r.Dir)))
	if err != nil {
		t.Fatalf("the overlay doesn't build: %v", err)
	}
	return out
}

// templateClass takes what kustomize built and gives back the class StatefulSet shop/db's claim template names
func templateClass(objs []*unstructured.Unstructured) string {
	db := find(objs, "StatefulSet", "db")
	if db == nil {
		return ""
	}
	tpls, _, _ := unstructured.NestedSlice(db.Object, "spec", "volumeClaimTemplates")
	if len(tpls) == 0 {
		return ""
	}
	s, _, _ := unstructured.NestedString(tpls[0].(map[string]any), "spec", "storageClassName")
	return s
}

// check that under source-floor a claim naming default and a claim template naming no class get one StorageClass default, not two, and the overlay builds with the template naming it
// and that an unmarked default the export holds, which the base patches, isn't written again: the overlay builds and the template's zone redundancy is asked
func TestDefaultZonesSourceFloorBuilds(t *testing.T) {
	// a regional pd-balanced disk is sure only of its rates a GiB, its baseline is the node's, so it gives a 10 GiB claim less than Standard SSD's 500 IOPS, and below-source answers it
	floor := []Decision{{Feature: "storage-floor/default", Choose: BelowSource}}
	r := translateObjs(t, platform.AKS, platform.GKE, floor, zoned(ModeSourceFloor), claimOf("default", "10Gi"), shopDB)
	n := 0
	for _, o := range r.Added {
		if o.GetKind() == "StorageClass" && o.GetName() == "default" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("added StorageClass default %d times: %+v", n, r.Added)
	}
	out := overlayBuilds(t, platform.AKS, platform.GKE, floor, zoned(ModeSourceFloor), claimOf("default", "10Gi"), shopDB)
	if got := templateClass(out); got != "default" {
		t.Errorf("the template names %q, want default", got)
	}
	held := "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: default}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: StandardSSD_ZRS}"
	r = translateObjs(t, platform.AKS, platform.GKE, nil, zoned(ModeSourceFloor), held, shopDB)
	if addedClass(r, "default") != nil || decisionFor(r, "zone-redundancy/default") == nil {
		t.Errorf("export's own default: %+v %+v", r.Added, r.Decisions)
	}
	// no claim names the held class, and it isn't marked default, so no size of it can be read, and below-source answers its floor
	overlayBuilds(t, platform.AKS, platform.GKE, append([]Decision{{Feature: "zone-redundancy/default", Choose: SingleZone}}, floor...), zoned(ModeSourceFloor), held, shopDB)
}

// check that source-floor never writes over a class the target profile names default, or marks a default, honors them as a claim naming the class does, and asks the zone redundancy of a class SetDrift can't see into
func TestDefaultZonesProfile(t *testing.T) {
	for name, c := range map[string]struct {
		storage, names string
		asks           bool
	}{
		"names default for the tier": {"general-ssd: {class: default}", "default", true},
		"names default for another":  {"premium-ssd: {class: default}", "", true},
		"marks a default":            {"premium-ssd: {class: fast, default: true}", "", true},
		"names a class for the tier": {"general-ssd: {class: balanced}", "balanced", true},
	} {
		src := zoned(ModeSourceFloor)
		src.Profile = profile(t, "target:\n  platform: gke\n  storage:\n    "+c.storage+"\n")
		r := translateObjs(t, platform.AKS, platform.GKE, nil, src, shopDB)
		p := patchFor(r, "StatefulSet", "db")
		got := ""
		if p != nil {
			for _, op := range p.Ops {
				if strings.HasSuffix(op.Path, "/storageClassName") {
					got = fmt.Sprint(op.Value)
				}
			}
		}
		d := decisionFor(r, "zone-redundancy/default")
		// a class the profile names or marks is one SetDrift can't see into, so its zones are asked
		if addedClass(r, "default") != nil || got != c.names || (d != nil) != c.asks || (name != "names default for another") != (d != nil && strings.Contains(d.What, "which SetDrift can't see into")) {
			t.Errorf("%s: added %+v, template names %q, decisions %+v", name, r.Added, got, r.Decisions)
		}
	}
}

// check that what the template's patch says of the class it names is true of it: several zones only for a class that keeps them, not EKS's gp3 after a single-zone answer
// and that a claim naming default shares its zone redundancy decision with the template, asked once, and the template names the class the translation adds for it
func TestDefaultZonesShared(t *testing.T) {
	r := translateObjs(t, platform.AKS, platform.EKS, nil, zoned(ModeMatch), claimOf("default", "10Gi"), shopDB)
	n := 0
	for _, d := range r.Decisions {
		if d.Feature == "zone-redundancy/default" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("zone-redundancy/default asked %d times: %+v", n, r.Decisions)
	}
	r = translateObjs(t, platform.AKS, platform.EKS, []Decision{{Feature: "zone-redundancy/default", Choose: SingleZone}}, zoned(ModeMatch), claimOf("default", "10Gi"), shopDB)
	p := patchFor(r, "StatefulSet", "db")
	if p == nil || !strings.Contains(opsText(p), "/spec/volumeClaimTemplates/0/spec/storageClassName=default") {
		t.Fatalf("the template doesn't name default: %+v", p)
	}
	if why := strings.Join(p.Why, " "); strings.Contains(why, "several zones") || !strings.Contains(why, "which the translation adds as EKS's ebs.csi.eks.amazonaws.com, encrypted=true, type=gp3") {
		t.Errorf("single zone said as several: %q", why)
	}
	r = translateObjs(t, platform.AKS, platform.GKE, nil, zoned(ModeSourceFloor), shopDB)
	if why := strings.Join(patchFor(r, "StatefulSet", "db").Why, " "); !strings.Contains(why, "replication-type=regional-pd, type=pd-balanced, so its disks stay in several zones") {
		t.Errorf("regional class not said: %q", why)
	}
}

// check that under target-defaults a claim naming default and a template naming no class give one row of lost zone redundancy, not one each
func TestDefaultZonesOneLost(t *testing.T) {
	r := translateObjs(t, platform.AKS, platform.EKS, nil, zoned(ModeTargetDefaults), claimOf("default", "10Gi"), shopDB)
	n := 0
	for _, l := range r.Lost {
		if strings.Contains(l.What, "StorageClass default") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d rows for default: %+v", n, r.Lost)
	}
}

// check that a template naming no class is asked about when the source's snapshot records the default class in a form that isn't AKS's, like closed to the network, as a claim naming it is
// with no default, leave-out leaves it out, a claim naming it shares the decision and its answer, and target-defaults says what may be lost
func TestDefaultZonesUnread(t *testing.T) {
	src := zoned(ModeMatch)
	src.StorageClasses = map[string]capability.StorageClass{"default": {Provisioner: "disk.csi.azure.com", Parameters: map[string]string{"skuName": "StandardSSD_LRS", "networkAccessPolicy": "DenyAll"}}}
	for _, to := range []platform.Distribution{platform.GKE, platform.EKS} {
		r := translateObjs(t, platform.AKS, to, nil, src, shopDB)
		d := decisionFor(r, "claim-class/default")
		if d == nil || d.Default != "" || !slices.Equal(d.Options, []string{KeepSource, LeaveOut}) || !strings.Contains(strings.Join(r.Notes, " ")+d.What, "records StorageClass default as disk.csi.azure.com, networkAccessPolicy=DenyAll, skuName=StandardSSD_LRS") {
			t.Errorf("%s: %+v %q", to, r.Decisions, r.Notes)
			continue
		}
		d.Choose = LeaveOut
		if p := patchFor(translateObjs(t, platform.AKS, to, []Decision{*d}, src, shopDB), "StatefulSet", "db"); p == nil || !p.Delete {
			t.Errorf("%s: leave-out: %+v", to, p)
		}
	}
	r := translateObjs(t, platform.AKS, platform.GKE, nil, src, claimOf("default", "10Gi"), shopDB)
	n := 0
	for _, d := range r.Decisions {
		if d.Feature == "claim-class/default" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("claim-class/default asked %d times: %+v", n, r.Decisions)
	}
	// leave-out for the claim naming it leaves the template out too
	d := *decisionFor(r, "claim-class/default")
	d.Choose = LeaveOut
	r = translateObjs(t, platform.AKS, platform.GKE, []Decision{d}, src, claimOf("default", "10Gi"), shopDB)
	if p := patchFor(r, "StatefulSet", "db"); p == nil || !p.Delete {
		t.Errorf("shared leave-out: %+v", p)
	}
	src.Mode = ModeTargetDefaults
	r = translateObjs(t, platform.AKS, platform.GKE, nil, src, shopDB)
	if decisionFor(r, "claim-class/default") != nil || !slices.ContainsFunc(r.Lost, func(l Lost) bool { return strings.Contains(l.What, "the source's default class") }) {
		t.Errorf("target-defaults: %+v %+v", r.Decisions, r.Lost)
	}
}

// check that the class the source's snapshot records marked default is the one read, zrs-fast's ZRS disks over default's LRS, and the other way round nothing is asked
func TestDefaultZonesMarked(t *testing.T) {
	lrs := capability.StorageClass{Provisioner: "disk.csi.azure.com", Parameters: map[string]string{"skuName": "StandardSSD_LRS"}}
	zrs := capability.StorageClass{Provisioner: "disk.csi.azure.com", Parameters: map[string]string{"skuName": "Premium_ZRS"}, Default: true}
	src := zoned(ModeMatch)
	src.StorageClasses = map[string]capability.StorageClass{"default": lrs, "zrs-fast": zrs}
	r := translateObjs(t, platform.AKS, platform.EKS, nil, src, shopDB)
	if decisionFor(r, "zone-redundancy/zrs-fast") == nil || decisionFor(r, "zone-redundancy/default") != nil {
		t.Errorf("%+v", r.Decisions)
	}
	src.Mode = ModeSourceFloor
	r = translateObjs(t, platform.AKS, platform.GKE, nil, src, shopDB)
	if sc := addedClass(r, "zrs-fast"); sc == nil || sc.Object["parameters"].(map[string]any)["replication-type"] != "regional-pd" || !strings.Contains(strings.Join(r.Notes, " "), "default class zrs-fast served it, which kept its disks in several zones (Premium_ZRS)") {
		t.Errorf("source-floor: %+v %q", r.Added, r.Notes)
	}
	lrs.Default, zrs.Default = true, false
	src.Mode, src.StorageClasses = ModeMatch, map[string]capability.StorageClass{"default": {Provisioner: "disk.csi.azure.com", Parameters: map[string]string{"skuName": "StandardSSD_ZRS"}}, "lrs-fast": {Provisioner: "disk.csi.azure.com", Parameters: map[string]string{"skuName": "Premium_LRS"}, Default: true}}
	if r := translateObjs(t, platform.AKS, platform.EKS, nil, src, shopDB); decisionFor(r, "zone-redundancy/default") != nil || decisionFor(r, "zone-redundancy/lrs-fast") != nil {
		t.Errorf("LRS marked default: %+v", r.Decisions)
	}
}

// check that under source-floor AKS to EKS a template naming no class is asked both questions, the default class EKS lacks and the zone redundancy it can't keep, since neither answer settles the other
func TestDefaultZonesEKSAsksBoth(t *testing.T) {
	r := translateObjs(t, platform.AKS, platform.EKS, []Decision{{Feature: LoadBalancerClassFeature, Choose: "auto-mode"}}, zoned(ModeSourceFloor), shopDB)
	if decisionFor(r, DefaultClassFeature) == nil || decisionFor(r, "zone-redundancy/default") == nil {
		t.Errorf("%+v", r.Decisions)
	}
}

// check that when the source's snapshot records several classes marked default, which served a claim naming none isn't known, so its asked
func TestDefaultZonesSeveralMarked(t *testing.T) {
	src := zoned(ModeMatch)
	src.StorageClasses = map[string]capability.StorageClass{
		"default":  {Provisioner: "disk.csi.azure.com", Parameters: map[string]string{"skuName": "StandardSSD_LRS"}, Default: true},
		"zrs-fast": {Provisioner: "disk.csi.azure.com", Parameters: map[string]string{"skuName": "Premium_ZRS"}, Default: true},
	}
	r := translateObjs(t, platform.AKS, platform.GKE, nil, src, shopDB)
	if d := decisionFor(r, "claim-class/default,zrs-fast"); d == nil || d.Default != "" || !strings.Contains(d.What, "records StorageClasses default, zrs-fast all marked default") {
		t.Errorf("%+v", r.Decisions)
	}
}

// check that a claim naming a built-in of another cloud never has it written over a class the target profile names by that name, for another tier or for shared files, and is asked about, and that the profile's class for its own tier by that name takes the claims
func TestBuiltinClassProfileNamesIt(t *testing.T) {
	for storage, asks := range map[string]bool{"premium-ssd: {class: managed-csi}": true, "shared-file: {class: managed-csi}": true, "general-ssd: {class: managed-csi}": false} {
		src := Source{Zones: 0, ZonesRead: true, KubernetesVersion: "v1.33.2", Profile: profile(t, "target:\n  platform: gke\n  storage:\n    "+storage+"\n")}
		r := translateObjs(t, platform.AKS, platform.GKE, nil, src, claimOf("managed-csi", "10Gi"))
		// the profile's class for the claim's own tier is where the claims move, by the same name, so nothing is written or asked
		if addedClass(r, "managed-csi") != nil || (decisionFor(r, "claim-class/managed-csi") != nil) != asks {
			t.Errorf("%s: %+v %+v", storage, r.Added, r.Decisions)
		}
	}
}

// check that under source-floor a zoned claim moving to the profile's class for its tier is asked its zone redundancy, SetDrift can't see into that class
// and that claims naming no class follow a claim naming the source's default class to the profile's class, sharing its decision
func TestBuiltinClassProfileZones(t *testing.T) {
	src := zoned(ModeSourceFloor)
	src.Profile = profile(t, "target:\n  platform: gke\n  storage:\n    general-ssd: {class: balanced}\n")
	r := translateObjs(t, platform.AKS, platform.GKE, nil, src, claimOf("managed-csi", "10Gi"))
	if d := decisionFor(r, "zone-redundancy/managed-csi"); d == nil || !strings.Contains(d.What, "which SetDrift can't see into") || addedClass(r, "managed-csi") != nil {
		t.Errorf("%+v %+v", r.Decisions, r.Added)
	}
	src.Mode = ModeMatch
	r = translateObjs(t, platform.AKS, platform.GKE, nil, src, claimOf("default", "10Gi"), shopDB)
	n := 0
	for _, d := range r.Decisions {
		if d.Feature == "zone-redundancy/default" {
			n++
		}
	}
	if p := patchFor(r, "StatefulSet", "db"); n != 1 || p == nil || !strings.Contains(opsText(p), "/spec/volumeClaimTemplates/0/spec/storageClassName=balanced") {
		t.Errorf("%d decisions %+v, template %+v", n, r.Decisions, p)
	}
}

// check that a map.storageClasses entry for an AKS built-in the export doesn't hold still has its zone redundancy decided, the profile's class is one SetDrift can't see into, asked in match and source-floor and listed under target-defaults
// and that under source-floor an entry for the source's default class takes the claims naming no class to its class, adding no class named default
func TestDefaultZonesMapEntry(t *testing.T) {
	prof := profile(t, "target:\n  platform: gke\nmap:\n  storageClasses:\n    managed-csi: fast\n    default: fast\n")
	for _, mode := range []string{ModeMatch, ModeSourceFloor, ModeTargetDefaults} {
		src := zoned(mode)
		src.Profile = prof
		r := translateObjs(t, platform.AKS, platform.GKE, nil, src, claimOf("managed-csi", "10Gi"))
		d := decisionFor(r, "zone-redundancy/managed-csi")
		lost := slices.ContainsFunc(r.Lost, func(l Lost) bool {
			return strings.Contains(l.What, "managed-csi") && strings.Contains(l.Why, "may keep each disk in one zone")
		})
		if (mode == ModeTargetDefaults) != (d == nil) || (mode == ModeTargetDefaults) != lost || (d != nil && !strings.Contains(d.What, "which SetDrift can't see into")) || addedClass(r, "managed-csi") != nil {
			t.Errorf("%s: %+v %+v", mode, r.Decisions, r.Lost)
		}
		if p := patchFor(r, "PersistentVolumeClaim", "data"); p == nil || !strings.Contains(opsText(p), "storageClassName=fast") {
			t.Errorf("%s: the claim doesn't move to fast: %+v", mode, p)
		}
	}
	src := zoned(ModeSourceFloor)
	src.Profile = prof
	r := translateObjs(t, platform.AKS, platform.GKE, nil, src, shopDB)
	p := patchFor(r, "StatefulSet", "db")
	if addedClass(r, "default") != nil || p == nil || !strings.Contains(opsText(p), "/spec/volumeClaimTemplates/0/spec/storageClassName=fast") || decisionFor(r, "zone-redundancy/default") == nil {
		t.Errorf("%+v %+v %+v", r.Added, p, r.Decisions)
	}
	// a recorded form SetDrift can't read isn't moved, its asked about
	src.StorageClasses = map[string]capability.StorageClass{"managed-csi": {Provisioner: "disk.csi.azure.com", Parameters: map[string]string{"skuName": "StandardSSD_LRS", "networkAccessPolicy": "DenyAll"}}}
	if r := translateObjs(t, platform.AKS, platform.GKE, nil, src, claimOf("managed-csi", "10Gi")); decisionFor(r, "claim-class/managed-csi") == nil {
		t.Errorf("recorded other: %+v", r.Decisions)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

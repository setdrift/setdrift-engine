// tests generic ephemeral volumes as claims, their class moved, decided or defaulted like a claim's, and never left out with their workload

package translate

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// webWith is a Deployment shop/web whose Pod spec has the given volumes, written as YAML flow items
func webWith(vols ...string) string {
	return "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web, namespace: shop}\nspec: {template: {spec: {containers: [{name: web, image: nginx:1.27}], volumes: [" + strings.Join(vols, ", ") + "]}}}"
}

// scratch is an ephemeral volume named scratch with the given class, none when empty, and access mode
func scratch(cls, mode string) string {
	c := ""
	if cls != "" {
		c = "storageClassName: " + cls + ", "
	}
	return fmt.Sprintf("{name: scratch, ephemeral: {volumeClaimTemplate: {spec: {%saccessModes: [%s], resources: {requests: {storage: 1Gi}}}}}}", c, mode)
}

const scratchPath = "/spec/template/spec/volumes/0/ephemeral/volumeClaimTemplate/spec/storageClassName"

// check that a map entry for a class only an ephemeral volume names, and the export doesnt hold, moves it and isnt said to match nothing
func TestEphemeralMissingClassMapped(t *testing.T) {
	prof := &targetprofile.Profile{Target: targetprofile.Target{Platform: "eks"}, Map: targetprofile.Map{StorageClasses: map[string]string{"fast-ssd": "gp3"}}}
	r := translateObjs(t, platform.AKS, platform.EKS, nil, Source{Profile: prof}, webWith(scratch("fast-ssd", "ReadWriteOnce")))
	if p := patchFor(r, "Deployment", "web"); p == nil || opAt(p, scratchPath) == nil || opAt(p, scratchPath).Value != "gp3" {
		t.Errorf("%+v", patchFor(r, "Deployment", "web"))
	}
	if strings.Contains(notes(r), "map.storageClasses.fast-ssd matches no") {
		t.Errorf("notes:\n%s", notes(r))
	}
}

// check that a missing class only ephemeral volumes name offers no leave-out, and with a claim too leave-out takes the claim out and not the workload
func TestEphemeralMissingClassNotLeftOut(t *testing.T) {
	web := webWith(scratch("fast-local", "ReadWriteOnce"))
	r := translateObjs(t, platform.AKS, platform.EKS, nil, Source{}, web)
	d := decisionFor(r, "claim-class/fast-local")
	if d == nil || !slices.Equal(d.Options, []string{KeepSource}) || !strings.Contains(d.What, "Deployment shop/web's ephemeral volume scratch") || !strings.Contains(d.What, "An ephemeral volume isn't left out, since that would leave out its workload") {
		t.Fatalf("%+v", r.Decisions)
	}
	// checking keep-source says the pods wait for the class, not claims
	d.Choose = KeepSource
	if r := translateObjs(t, platform.AKS, platform.EKS, []Decision{*d}, Source{}, web); !strings.Contains(notes(r), "or its pods stay Pending") {
		t.Errorf("notes:\n%s", notes(r))
	}
	r = translateObjs(t, platform.AKS, platform.EKS, nil, Source{}, web, missingClaim)
	d = decisionFor(r, "claim-class/fast-local")
	if d == nil || !slices.Equal(d.Options, []string{KeepSource, LeaveOut}) || !strings.Contains(d.What, "leave-out doesn't leave out Deployment shop/web's ephemeral volume scratch, since that would leave out its workload, and it keeps naming fast-local") {
		t.Fatalf("%+v", r.Decisions)
	}
	d.Choose = LeaveOut
	r = translateObjs(t, platform.AKS, platform.EKS, []Decision{*d}, Source{}, web, missingClaim)
	if p := patchFor(r, "PersistentVolumeClaim", "data"); p == nil || !p.Delete {
		t.Errorf("claim: %+v", p)
	}
	if p := patchFor(r, "Deployment", "web"); p != nil && p.Delete {
		t.Errorf("Deployment left out: %+v", p)
	}
	if !strings.Contains(notes(r), "isn't left out with the claims") {
		t.Errorf("notes:\n%s", notes(r))
	}
}

// check that leave-out on a StatefulSet whose claim template and ephemeral volume both name the missing class takes the StatefulSet out, saying nothing of the volume
func TestEphemeralMissingClassSameStatefulSet(t *testing.T) {
	sts := "apiVersion: apps/v1\nkind: StatefulSet\nmetadata: {name: db, namespace: shop}\nspec:\n  serviceName: db\n  volumeClaimTemplates:\n  - metadata: {name: data}\n    spec: {storageClassName: fast-local, accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}}\n  template: {spec: {containers: [{name: db, image: postgres:16}], volumes: [" + scratch("fast-local", "ReadWriteOnce") + "]}}"
	r := translateObjs(t, platform.AKS, platform.EKS, nil, Source{}, sts)
	d := decisionFor(r, "claim-class/fast-local")
	if d == nil || !slices.Equal(d.Options, []string{KeepSource, LeaveOut}) {
		t.Fatalf("%+v", r.Decisions)
	}
	d.Choose = LeaveOut
	r = translateObjs(t, platform.AKS, platform.EKS, []Decision{*d}, Source{}, sts)
	if p := patchFor(r, "StatefulSet", "db"); p == nil || !p.Delete {
		t.Errorf("StatefulSet: %+v", p)
	}
	if strings.Contains(notes(r), "ephemeral volume") {
		t.Errorf("notes:\n%s", notes(r))
	}
}

// check that a shared ephemeral volume on a disk class is decided without leave-out, and as-is keeps the workload
func TestEphemeralSharedOnDisk(t *testing.T) {
	web := webWith(scratch("disk", "ReadWriteMany"))
	r := translateObjs(t, platform.AKS, platform.EKS, nil, Source{}, diskClass, web)
	d := decisionFor(r, "shared-claim/shop/deployment/web/scratch")
	if d == nil || !slices.Equal(d.Options, []string{AsIs}) || d.Default != AsIs || len(r.Undecided()) != 0 || !strings.Contains(d.What, "Deployment shop/web's ephemeral volume scratch is shared") {
		t.Fatalf("%+v", r.Decisions)
	}
	r = translateObjs(t, platform.AKS, platform.EKS, nil, Source{Profile: sharedProfile(false)}, diskClass, web)
	if d = decisionFor(r, "shared-claim/shop/deployment/web/scratch"); d == nil || !slices.Equal(d.Options, []string{SharedFile, AsIs}) || d.Default != "" || len(r.Undecided()) != 1 {
		t.Fatalf("%+v", r.Decisions)
	}
	d.Choose = SharedFile
	r = translateObjs(t, platform.AKS, platform.EKS, []Decision{*d}, Source{Profile: sharedProfile(false)}, diskClass, web)
	if p := patchFor(r, "Deployment", "web"); p == nil || opAt(p, scratchPath) == nil || opAt(p, scratchPath).Value != "efs-sc" {
		t.Errorf("%+v", patchFor(r, "Deployment", "web"))
	}
	// checking a shared one with no class and no shared-file class to offer still has an option, as-is, with a profile that answers the default class
	noDefault := Source{Profile: &targetprofile.Profile{Target: targetprofile.Target{Platform: "eks", NoDefaultClass: true}}}
	r = translateObjs(t, platform.GKE, platform.EKS, nil, noDefault, webWith(scratch("", "ReadWriteMany")))
	if d = decisionFor(r, "shared-claim/shop/deployment/web/scratch"); d == nil || !slices.Equal(d.Options, []string{AsIs}) || d.Default != AsIs || len(r.Undecided()) != 0 {
		t.Fatalf("%+v", r.Decisions)
	}
}

// check that a Deployment and a StatefulSet both named shop/web, each with a shared ephemeral volume scratch, get decisions of their own
func TestEphemeralKeysByKind(t *testing.T) {
	sts := strings.Replace(strings.Replace(webWith(scratch("disk", "ReadWriteMany")), "kind: Deployment", "kind: StatefulSet", 1), "spec: {template:", "spec: {serviceName: web, template:", 1)
	r := translateObjs(t, platform.AKS, platform.EKS, nil, Source{}, diskClass, webWith(scratch("disk", "ReadWriteMany")), sts)
	for _, key := range []string{"shared-claim/shop/deployment/web/scratch", "shared-claim/shop/statefulset/web/scratch"} {
		if decisionFor(r, key) == nil {
			t.Errorf("no %s: %+v", key, r.Decisions)
		}
	}
	if n := len(slices.DeleteFunc(slices.Clone(r.Decisions), func(d Decision) bool { return !strings.HasPrefix(d.Feature, "shared-claim/") })); n != 2 {
		t.Errorf("%d shared-claim decisions: %+v", n, r.Decisions)
	}
}

// check that an ephemeral volume naming no class gets EKS's default class, as a claim does
func TestEphemeralDefaultClass(t *testing.T) {
	noDefault := Source{Profile: &targetprofile.Profile{Target: targetprofile.Target{Platform: "eks", NoDefaultClass: true}}}
	r := translateObjs(t, platform.AKS, platform.EKS, nil, noDefault, webWith(scratch("", "ReadWriteOnce")))
	if len(r.Added) != 1 || r.Added[0].GetName() != "general-ssd" || !strings.Contains(notes(r), "Deployment shop/web's ephemeral volume scratch names no StorageClass") {
		t.Errorf("added %+v notes:\n%s", r.Added, notes(r))
	}
}

// check that in a Pod with several volumes, a configMap first, the ephemeral one of the moved class moves at its own index, and one naming no class doesnt
func TestEphemeralPodVolumes(t *testing.T) {
	prof := &targetprofile.Profile{Target: targetprofile.Target{Platform: "eks"}, Map: targetprofile.Map{StorageClasses: map[string]string{"fast-ssd": "gp3"}}}
	pod := "apiVersion: v1\nkind: Pod\nmetadata: {name: worker, namespace: shop}\nspec: {containers: [{name: worker, image: busybox:1.36}], volumes: [{name: settings, configMap: {name: settings}}, " +
		scratch("fast-ssd", "ReadWriteOnce") + ", " + strings.Replace(scratch("", "ReadWriteOnce"), "scratch", "plain", 1) + "]}"
	r := translateObjs(t, platform.AKS, platform.EKS, nil, Source{Profile: prof}, pod)
	p := patchFor(r, "Pod", "worker")
	if p == nil {
		t.Fatal("Pod worker has no patch")
	}
	if op := opAt(p, "/spec/volumes/1/ephemeral/volumeClaimTemplate/spec/storageClassName"); op == nil || op.Value != "gp3" || op.Op != "replace" {
		t.Fatalf("%+v", p)
	}
	for _, op := range p.Ops {
		if strings.HasPrefix(op.Path, "/spec/volumes/0/") || (strings.HasPrefix(op.Path, "/spec/volumes/2/") && op.Op == "replace") {
			t.Errorf("op %+v", op)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests a target profile's target part in a translation, its storage and ingress classes and its registry in place of the capability map's

package translate

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// profile takes the test and a profile's YAML after its header, and gives back the profile, checked as the loader checks it
func profile(t *testing.T, body string) *targetprofile.Profile {
	t.Helper()
	p, err := targetprofile.Parse([]byte("apiVersion: setdrift.io/v1alpha1\nkind: TargetProfile\nmetadata: {name: prod}\n"+body), load(t))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// the AKS export the profile tests translate, a zone-redundant Premium class at set IOPS, a claim and a StatefulSet of it, and an internal Ingress
func profileObjects(t *testing.T) []*unstructured.Unstructured {
	return []*unstructured.Unstructured{
		u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: managed-fast}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: PremiumV2_LRS, DiskIOPSReadWrite: \"6000\"}"),
		u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: files}\nprovisioner: file.csi.azure.com\nparameters: {skuName: Premium_LRS, protocol: nfs}"),
		u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: {storageClassName: managed-fast, resources: {requests: {storage: 100Gi}}}"),
		u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: other, namespace: shop}\nspec: {storageClassName: their-own, resources: {requests: {storage: 1Gi}}}"),
		u(t, "apiVersion: apps/v1\nkind: StatefulSet\nmetadata: {name: db, namespace: shop}\nspec:\n  volumeClaimTemplates:\n  - metadata: {name: a}\n    spec: {storageClassName: files}\n  - metadata: {name: b}\n    spec: {storageClassName: managed-fast}\n  template: {spec: {containers: [{name: db, image: postgres:16}]}}"),
		u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop}\nspec: {ingressClassName: webapprouting.kubernetes.azure.com, rules: [{host: shop.acme.com}]}"),
	}
}

// check that a tier the profile names leaves the source class out and moves its claims and claim templates to the profile's class, saying the IOPS arent carried
// and that a tier it doesnt name is rewritten as without a profile
func TestProfileStorageClasses(t *testing.T) {
	prof := profile(t, "target:\n  platform: eks\n  storage:\n    general-ssd: {class: gp3-encrypted, default: true}\n")
	r, err := Translate(profileObjects(t), platform.AKS, platform.EKS, load(t), nil, Source{Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	// checking the general-ssd class is left out for the profile's
	if p := patchFor(r, "StorageClass", "managed-fast"); p == nil || !p.Delete || !strings.Contains(strings.Join(p.Why, " "), "gp3-encrypted") {
		t.Errorf("managed-fast: %+v", p)
	}
	// checking the claim moves to it
	if p := patchFor(r, "PersistentVolumeClaim", "data"); p == nil || opAt(p, "/spec/storageClassName") == nil || opAt(p, "/spec/storageClassName").Value != "gp3-encrypted" {
		t.Errorf("claim data: %+v", p)
	}
	// checking the StatefulSet's second template moves and its first, of the shared tier the profile doesnt name, doesnt
	p := patchFor(r, "StatefulSet", "db")
	if p == nil || opAt(p, "/spec/volumeClaimTemplates/1/spec/storageClassName") == nil || opAt(p, "/spec/volumeClaimTemplates/0/spec/storageClassName") != nil {
		t.Errorf("StatefulSet db: %+v", p)
	}
	// checking a claim of a class that isnt another platform's is left alone
	if p := patchFor(r, "PersistentVolumeClaim", "other"); p != nil {
		t.Errorf("claim other was changed: %+v", p)
	}
	// checking the shared-file class is rewritten in place as without a profile
	if p := patchFor(r, "StorageClass", "files"); p == nil || p.Delete || opAt(p, "/provisioner").Value != "efs.csi.aws.com" {
		t.Errorf("files: %+v", p)
	}
	// checking the IOPS the profile's class doesnt carry are said
	if !strings.Contains(notes(r), "managed-fast's performance (6000 IOPS) isn't carried") {
		t.Errorf("notes:\n%s", notes(r))
	}
}

// the AKS export's workloads with generic ephemeral volumes, a Deployment and a CronJob naming the moved class and a Deployment naming another
func ephemeralObjects(t *testing.T) []*unstructured.Unstructured {
	vol := func(cls string) string {
		return "volumes:\n      - name: scratch\n        ephemeral: {volumeClaimTemplate: {spec: {storageClassName: " + cls + ", accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}}}}"
	}
	return append(profileObjects(t),
		u(t, "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web, namespace: shop}\nspec:\n  template:\n    spec:\n      containers: [{name: web, image: nginx:1.27}]\n      "+vol("managed-fast")),
		u(t, "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: cache, namespace: shop}\nspec:\n  template:\n    spec:\n      containers: [{name: cache, image: redis:7}]\n      "+vol("their-own")),
		u(t, "apiVersion: batch/v1\nkind: CronJob\nmetadata: {name: report, namespace: shop}\nspec:\n  schedule: \"0 * * * *\"\n  jobTemplate:\n    spec:\n      template:\n        spec:\n          containers: [{name: report, image: busybox:1.36}]\n          "+strings.ReplaceAll(vol("managed-fast"), "\n      ", "\n          ")),
	)
}

// check that an ephemeral volume's claim template of a moved class moves with it, in a Deployment and a CronJob, and one of another class doesnt
func TestProfileEphemeralClaims(t *testing.T) {
	prof := profile(t, "target:\n  platform: eks\n  storage:\n    general-ssd: {class: gp3-encrypted, default: true}\n")
	r, err := Translate(ephemeralObjects(t), platform.AKS, platform.EKS, load(t), nil, Source{Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	for kind, path := range map[string]string{
		"Deployment/web": "/spec/template/spec/volumes/0/ephemeral/volumeClaimTemplate/spec/storageClassName",
		"CronJob/report": "/spec/jobTemplate/spec/template/spec/volumes/0/ephemeral/volumeClaimTemplate/spec/storageClassName",
	} {
		k, name, _ := strings.Cut(kind, "/")
		// checking the ephemeral volume's class moves to the profile's
		if p := patchFor(r, k, name); p == nil || opAt(p, path) == nil || opAt(p, path).Value != "gp3-encrypted" {
			t.Errorf("%s: %+v", kind, p)
		}
	}
	// checking the one of another class is left alone
	if p := patchFor(r, "Deployment", "cache"); p != nil && slices.ContainsFunc(p.Ops, func(o Op) bool { return strings.HasSuffix(o.Path, "/storageClassName") }) {
		t.Errorf("Deployment cache was moved: %+v", p)
	}
}

// check that without a move of the class they name no ephemeral volume's class is changed, with no profile and with one moving only another class
// without moveClaims' check that a claim's own class moved, both runs would write a class onto every ephemeral volume
func TestEphemeralClaimsNoMove(t *testing.T) {
	for name, src := range map[string]Source{
		"no profile":    {},
		"another class": {Profile: profile(t, "target:\n  platform: eks\nmap:\n  storageClasses:\n    files: efs-sc\n")},
	} {
		r, err := Translate(ephemeralObjects(t), platform.AKS, platform.EKS, load(t), nil, src)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range r.Patches {
			if slices.ContainsFunc(p.Ops, func(o Op) bool { return strings.Contains(o.Path, "/ephemeral/") }) {
				t.Errorf("%s: %s %s changed: %+v", name, p.Kind, p.Name, p.Ops)
			}
		}
	}
}

// check that a zone-redundant source class moving to a profile class is still said loudly
func TestProfileStorageZoneRedundancy(t *testing.T) {
	prof := profile(t, "target:\n  platform: eks\n  storage:\n    general-ssd: {class: gp3}\n")
	objs := []*unstructured.Unstructured{u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: zrs}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: Premium_ZRS}")}
	r, err := Translate(objs, platform.AKS, platform.EKS, load(t), nil, Source{Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	// checking if it stops for the choice, then multi-az says it loudly with one lost item
	d := decisionFor(r, "zone-redundancy/zrs")
	if d == nil || len(r.Undecided()) != 1 {
		t.Fatalf("zone redundancy not asked: %+v", r.Decisions)
	}
	d.Choose = MultiAZ
	if r, err = Translate(objs, platform.AKS, platform.EKS, load(t), []Decision{*d}, Source{Profile: prof}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(notes(r), "ZONE REDUNDANCY BY HAND") || len(r.Lost) != 1 {
		t.Errorf("zone redundancy not said: %s %+v", notes(r), r.Lost)
	}
}

// check that the profile's ingress class takes the place of the map's, and the map's own entry is left as it was for the next translation
func TestProfileIngressClass(t *testing.T) {
	prof := profile(t, "target:\n  platform: eks\n  ingress: {className: alb-internal}\n")
	m := load(t)
	// the export doesn't hold application routing's NginxIngressController, so its exposure is decided
	r, err := Translate(profileObjects(t), platform.AKS, platform.EKS, m, []Decision{{Feature: "ingress-class/webapprouting.kubernetes.azure.com", Choose: External}}, Source{Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "Ingress", "shop")
	// checking the class added is the profile's, after the source's is removed
	if p == nil || !slices.ContainsFunc(p.Ops, func(o Op) bool {
		return o.Op == "add" && o.Path == "/spec/ingressClassName" && o.Value == "alb-internal"
	}) {
		t.Errorf("Ingress: %+v", p)
	}
	if got := m.For(platform.EKS).Translate.Ingress.ClassName; got != "alb" {
		t.Errorf("the map's own class changed to %s", got)
	}
}

// check that the profile's registry goes into RESTORE.md's copy commands and the overlay's images, and the translation's id changes with it
func TestProfileRegistry(t *testing.T) {
	prof := profile(t, "target:\n  platform: eks\n  registry: 123456789012.dkr.ecr.us-east-1.amazonaws.com/acme\n")
	objs := []*unstructured.Unstructured{u(t, "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web, namespace: shop}\nspec: {template: {spec: {containers: [{name: web, image: acmeprod.azurecr.io/shop/web:1.4}]}}}")}
	r, err := Translate(objs, platform.AKS, platform.EKS, load(t), nil, Source{Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	imagesStep(load(t), &b, r.Images, platform.EKS, r.Dir, profileRegistry(r), "")
	if s := b.String(); !strings.Contains(s, "REGISTRY=123456789012.dkr.ecr.us-east-1.amazonaws.com/acme   # the target profile's registry") || !strings.Contains(s, "already points the Pods at the copies") || strings.Contains(s, "<registry>") {
		t.Errorf("RESTORE.md step:\n%s", s)
	}
	es := imageEntries(r.Images, profileRegistry(r))
	if len(es) != 1 || es[0]["name"] != "acmeprod.azurecr.io/shop/web" || es[0]["newName"] != "123456789012.dkr.ecr.us-east-1.amazonaws.com/acme/shop/web" {
		t.Errorf("images: %+v", es)
	}
	// Azure's import takes the registry's name, the host's first label
	if got := setupLines([]string{"ACR=<your registry name>   # attach it"}, "acmeprod.azurecr.io", ""); got[0] != "ACR=acmeprod   # the target profile's registry" {
		t.Errorf("ACR line %q", got[0])
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests a target profile's map and objects parts in a translation, each layer winning in order and a disagreement with required stopping

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that a map entry moves a class's claims to the class it names, ahead of the target part's class for its tier, and keep has the class rewritten as without a profile
func TestMapStorageClasses(t *testing.T) {
	prof := profile(t, "target:\n  platform: eks\n  storage:\n    general-ssd: {class: gp3}\n    shared-file: {class: efs-sc}\nmap:\n  storageClasses:\n    managed-fast: io2-fast\n    files: keep\n    gone: gp3\n")
	r, err := Translate(profileObjects(t), platform.AKS, platform.EKS, load(t), nil, Source{Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	// checking the map's class wins over the target part's gp3
	if p := patchFor(r, "StorageClass", "managed-fast"); p == nil || !p.Delete || !strings.Contains(strings.Join(p.Why, " "), "map moves its claims to io2-fast") {
		t.Errorf("managed-fast: %+v", p)
	}
	if p := patchFor(r, "PersistentVolumeClaim", "data"); p == nil || opAt(p, "/spec/storageClassName").Value != "io2-fast" {
		t.Errorf("claim data: %+v", p)
	}
	// checking keep has the shared-file class rewritten in place, not moved to efs-sc
	if p := patchFor(r, "StorageClass", "files"); p == nil || p.Delete || opAt(p, "/provisioner").Value != "efs.csi.aws.com" {
		t.Errorf("files: %+v", p)
	}
	if p := patchFor(r, "StatefulSet", "db"); p == nil || opAt(p, "/spec/volumeClaimTemplates/0/spec/storageClassName") != nil {
		t.Errorf("StatefulSet db: %+v", p)
	}
	// checking a map entry that matches nothing is said
	if !strings.Contains(notes(r), "map.storageClasses.gone matches no StorageClass") {
		t.Errorf("notes:\n%s", notes(r))
	}
}

// check that a map entry disagreeing with a required class stops the translation, naming both, and agreeing with it doesnt
func TestMapRequiredStops(t *testing.T) {
	prof := profile(t, "target:\n  platform: eks\n  storage:\n    general-ssd: {class: gp3, required: true}\nmap:\n  storageClasses:\n    managed-fast: io2-fast\n")
	_, err := Translate(profileObjects(t), platform.AKS, platform.EKS, load(t), nil, Source{Profile: prof})
	if err == nil || !strings.Contains(err.Error(), "map.storageClasses.managed-fast says io2-fast, but target.storage.general-ssd requires gp3") {
		t.Errorf("err = %v", err)
	}
	prof = profile(t, "target:\n  platform: eks\n  storage:\n    general-ssd: {class: gp3, required: true}\nmap:\n  storageClasses:\n    managed-fast: gp3\n")
	if _, err := Translate(profileObjects(t), platform.AKS, platform.EKS, load(t), nil, Source{Profile: prof}); err != nil {
		t.Errorf("agreeing map entry: %v", err)
	}
}

// the GKE export the identity tests translate, a ServiceAccount with a Google identity, one with none, and a Deployment using the first
func identityObjects(t *testing.T) []*unstructured.Unstructured {
	return []*unstructured.Unstructured{
		u(t, "apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: orders, namespace: shop, annotations: {iam.gke.io/gcp-service-account: orders@example-project.iam.gserviceaccount.com}}"),
		u(t, "apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: cart, namespace: shop, annotations: {iam.gke.io/gcp-service-account: cart@example-project.iam.gserviceaccount.com}}"),
		u(t, "apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: web, namespace: shop}"),
		u(t, "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: orders, namespace: shop}\nspec: {template: {metadata: {labels: {app: orders}}, spec: {serviceAccountName: orders, containers: [{name: orders, image: nginx:1.27}]}}}"),
	}
}

// check that the map gives a ServiceAccount the target cloud's identity in place of the source's, a short role its ARN, and none takes the source's out
func TestMapIdentities(t *testing.T) {
	prof := profile(t, "target:\n  platform: eks\n  account: \"123456789012\"\nmap:\n  identities:\n    shop/orders: role/shop-orders\n    shop/cart: none\n    shop/web: arn:aws:iam::123456789012:role/web\n")
	r, err := Translate(identityObjects(t), platform.GKE, platform.EKS, load(t), nil, Source{Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "ServiceAccount", "orders")
	if p == nil || opAt(p, "/metadata/annotations/iam.gke.io~1gcp-service-account") == nil || opAt(p, "/metadata/annotations/eks.amazonaws.com~1role-arn").Value != "arn:aws:iam::123456789012:role/shop-orders" {
		t.Errorf("orders: %+v", p)
	}
	if p := patchFor(r, "ServiceAccount", "cart"); p == nil || len(p.Ops) != 1 || p.Ops[0].Op != "remove" {
		t.Errorf("cart: %+v", p)
	}
	// checking a ServiceAccount with no annotations gets the map of them
	if p := patchFor(r, "ServiceAccount", "web"); p == nil || opAt(p, "/metadata/annotations") == nil {
		t.Errorf("web: %+v", p)
	}
	// checking no keep-source decision was asked for the mapped ones, and the Deployment gets no federation for an identity it no longer keeps
	for _, d := range r.Decisions {
		if strings.HasPrefix(d.Feature, "identity/") {
			t.Errorf("decision %s asked", d.Feature)
		}
	}
	if len(r.Identities) != 0 {
		t.Errorf("identities kept: %+v", r.Identities)
	}
}

// check that on AKS a Pod whose ServiceAccount the map gives an identity gets the label AKS's webhook needs
func TestMapIdentityAKSLabel(t *testing.T) {
	prof := profile(t, "target:\n  platform: aks\nmap:\n  identities:\n    shop/orders: 11111111-2222-3333-4444-555555555555\n")
	r, err := Translate(identityObjects(t), platform.GKE, platform.AKS, load(t), nil, Source{Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	if p := patchFor(r, "ServiceAccount", "orders"); p == nil || opAt(p, "/metadata/annotations/azure.workload.identity~1client-id").Value != "11111111-2222-3333-4444-555555555555" {
		t.Errorf("orders ServiceAccount: %+v", p)
	}
	if p := patchFor(r, "Deployment", "orders"); p == nil || opAt(p, "/spec/template/metadata/labels/azure.workload.identity~1use") == nil {
		t.Errorf("orders Deployment: %+v", p)
	}
}

// check that a decision in translate-decisions.yaml comes before the map, and its said
func TestMapDecisionFirst(t *testing.T) {
	prof := profile(t, "target:\n  platform: eks\n  account: \"123456789012\"\nmap:\n  identities:\n    shop/orders: role/shop-orders\n")
	earlier := []Decision{{Feature: "identity/shop/orders", Choose: LeaveOut}}
	r, err := Translate(identityObjects(t), platform.GKE, platform.EKS, load(t), earlier, Source{Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	if p := patchFor(r, "ServiceAccount", "orders"); p != nil && opAt(p, "/metadata/annotations/eks.amazonaws.com~1role-arn") != nil {
		t.Errorf("the map answered: %+v", p)
	}
	if !strings.Contains(notes(r), "comes before the target profile's map.identities") {
		t.Errorf("notes:\n%s", notes(r))
	}
}

// check that the map copies a registry's images to the profile's registry or the one it names, and keep leaves them where they are
func TestMapRegistries(t *testing.T) {
	prof := profile(t, "target:\n  platform: eks\n  registry: 123456789012.dkr.ecr.us-east-1.amazonaws.com\nmap:\n  registries:\n    acmeprod.azurecr.io: target\n    acmeold.azurecr.io: 123456789012.dkr.ecr.us-west-2.amazonaws.com\n    acmebase.azurecr.io: keep\n")
	objs := []*unstructured.Unstructured{u(t, "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web, namespace: shop}\nspec: {template: {spec: {containers: [{name: a, image: acmeprod.azurecr.io/shop/web:1.4}, {name: b, image: acmeold.azurecr.io/shop/old:2}, {name: c, image: acmebase.azurecr.io/base:1}]}}}")}
	r, err := Translate(objs, platform.AKS, platform.EKS, load(t), nil, Source{Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Images) != 2 {
		t.Fatalf("images: %+v", r.Images)
	}
	es := imageEntries(r.Images, profileRegistry(r))
	want := map[string]string{"acmeprod.azurecr.io/shop/web": "123456789012.dkr.ecr.us-east-1.amazonaws.com/shop/web", "acmeold.azurecr.io/shop/old": "123456789012.dkr.ecr.us-west-2.amazonaws.com/shop/old"}
	for _, e := range es {
		if want[e["name"].(string)] != e["newName"] {
			t.Errorf("entry %+v", e)
		}
	}
	var b strings.Builder
	imagesStep(load(t), &b, r.Images, platform.EKS, r.Dir, profileRegistry(r), "")
	if s := b.String(); !strings.Contains(s, "crane copy acmeold.azurecr.io/shop/old:2 123456789012.dkr.ecr.us-west-2.amazonaws.com/shop/old:2") || !strings.Contains(s, `"$REGISTRY"/shop/web:1.4`) || strings.Contains(s, "<registry>") {
		t.Errorf("RESTORE.md step:\n%s", s)
	}
	if !strings.Contains(notes(r), "images from acmebase.azurecr.io aren't copied") {
		t.Errorf("notes:\n%s", notes(r))
	}
}

// check that objects sets and keeps fields over what the layers below wrote, an annotation key with dots being one key
func TestObjectsSetAndKeep(t *testing.T) {
	prof := profile(t, "target:\n  platform: eks\n  storage:\n    general-ssd: {class: gp3}\nobjects:\n  PersistentVolumeClaim/shop/data:\n    keep: [spec.storageClassName]\n  PersistentVolumeClaim/shop/other:\n    set:\n      metadata.annotations.acme.com/owner: shop\n      metadata.labels.tier: gold\n")
	r, err := Translate(profileObjects(t), platform.AKS, platform.EKS, load(t), nil, Source{Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	// checking the moved claim keeps its source class
	if p := patchFor(r, "PersistentVolumeClaim", "data"); p != nil && opAt(p, "/spec/storageClassName") != nil {
		t.Errorf("data: %+v", p)
	}
	p := patchFor(r, "PersistentVolumeClaim", "other")
	if p == nil {
		t.Fatal("other has no patch")
	}
	if op := opAt(p, "/metadata/annotations"); op == nil || op.Value.(map[string]any)["acme.com/owner"] != "shop" {
		t.Errorf("annotation: %+v", p.Ops)
	}
	if op := opAt(p, "/metadata/labels"); op == nil || op.Value.(map[string]any)["tier"] != "gold" {
		t.Errorf("label: %+v", p.Ops)
	}
}

// check that objects stops on an object the export doesnt have, one the translation leaves out, and a change to what a required class wrote
func TestObjectsStops(t *testing.T) {
	cases := []struct{ name, objects, want string }{
		{"missing", "  PersistentVolumeClaim/shop/nope:\n    set: {metadata.labels.a: b}\n", "objects.PersistentVolumeClaim/shop/nope: the export has no such object"},
		{"left out", "  StorageClass/managed-fast:\n    set: {metadata.labels.a: b}\n", "objects.StorageClass/managed-fast: the translation leaves it out"},
		{"required", "  PersistentVolumeClaim/shop/data:\n    set: {spec.storageClassName: io2}\n", "objects.PersistentVolumeClaim/shop/data sets spec.storageClassName to io2, but target.storage.general-ssd requires gp3"},
		{"list", "  StatefulSet/shop/db:\n    set: {spec.volumeClaimTemplates.a: b}\n", "goes through a list"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			prof := profile(t, "target:\n  platform: eks\n  storage:\n    general-ssd: {class: gp3, required: true}\nobjects:\n"+c.objects)
			_, err := Translate(profileObjects(t), platform.AKS, platform.EKS, load(t), nil, Source{Profile: prof})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want %q", err, c.want)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

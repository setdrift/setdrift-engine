// tests the misshapen inputs, each stopping with its options instead of a value picked silently

package translate

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// decisionFor gives back the result's decision for a feature, nil when it has none
func decisionFor(r *Result, feature string) *Decision {
	for i := range r.Decisions {
		if r.Decisions[i].Feature == feature {
			return &r.Decisions[i]
		}
	}
	return nil
}

// translateObjs takes yaml documents and translates them, failing the test on an error
func translateObjs(t *testing.T, from, to platform.Distribution, earlier []Decision, src Source, docs ...string) *Result {
	t.Helper()
	var objs []*unstructured.Unstructured
	for _, d := range docs {
		objs = append(objs, u(t, d))
	}
	r, err := Translate(objs, from, to, load(t), earlier, src)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// sharedProfile is an EKS profile naming a shared-file class, with default making it the class for claims that name none
func sharedProfile(def bool) *targetprofile.Profile {
	return &targetprofile.Profile{Target: targetprofile.Target{Platform: "eks", Storage: map[string]targetprofile.StorageTier{"shared-file": {Class: "efs-sc", Default: def}}}}
}

const (
	missingClaim = "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: {storageClassName: fast-local, accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}}"
	diskClass    = "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: disk}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: Premium_LRS}"
	sharedOnDisk = "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: files, namespace: shop}\nspec: {storageClassName: disk, accessModes: [ReadWriteMany], resources: {requests: {storage: 1Gi}}}"
	sharedNoCls  = "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: files, namespace: shop}\nspec: {accessModes: [ReadWriteMany], resources: {requests: {storage: 1Gi}}}"
)

// check that a claim naming a class the export doesnt hold stops with leave-out, and leave-out takes the claim out
func TestMissingClassDecided(t *testing.T) {
	r := translateObjs(t, platform.Kind, platform.EKS, nil, Source{}, missingClaim)
	d := decisionFor(r, "claim-class/fast-local")
	if d == nil || !slices.Equal(d.Options, []string{KeepSource, LeaveOut}) || d.Default != "" || !strings.Contains(d.What, "map.storageClasses") {
		t.Fatalf("%+v", r.Decisions)
	}
	// checking --unmatched keep-source answers it
	if got := d.Unmatched(KeepSource); got != KeepSource {
		t.Errorf("Unmatched(keep-source) = %q", got)
	}
	d.Choose = LeaveOut
	r = translateObjs(t, platform.Kind, platform.EKS, []Decision{*d}, Source{}, missingClaim)
	if p := patchFor(r, "PersistentVolumeClaim", "data"); p == nil || !p.Delete {
		t.Errorf("%+v", p)
	}
	// checking keep-source leaves the claim as it is and says to create the class
	d.Choose = KeepSource
	r = translateObjs(t, platform.Kind, platform.EKS, []Decision{*d}, Source{}, missingClaim)
	if p := patchFor(r, "PersistentVolumeClaim", "data"); p != nil {
		t.Errorf("%+v", p)
	}
	if !slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, "Create a class by that name on EKS") }) {
		t.Errorf("%q", r.Notes)
	}
}

// claimOf is a claim in namespace shop naming the given class and size
func claimOf(cls, size string) string {
	return fmt.Sprintf("apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: {storageClassName: %s, accessModes: [ReadWriteOnce], resources: {requests: {storage: %s}}}", cls, size)
}

// addedClass gives back the StorageClass of that name the translation adds, nil when it adds none
func addedClass(r *Result, name string) *unstructured.Unstructured {
	for _, o := range r.Added {
		if o.GetKind() == "StorageClass" && o.GetName() == name {
			return o
		}
	}
	return nil
}

// check that the corpus set shop-aws-small, whose claim names gp3 without shipping it, translates to every cloud with no decision, the class written as the target's general-purpose disk
func TestMissingBuiltinClassCorpus(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "test", "corpus", "testdata", "sample", "sets", "shop-aws-small", "manifests.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	docs := strings.Split(string(b), "\n---\n")
	want := map[platform.Distribution]string{platform.AKS: "disk.csi.azure.com", platform.GKE: "pd.csi.storage.gke.io", platform.EKS: "ebs.csi.eks.amazonaws.com"}
	for to, prov := range want {
		r := translateObjs(t, platform.Unknown, to, nil, Source{}, docs...)
		if d := decisionFor(r, "claim-class/gp3"); d != nil {
			t.Errorf("%s: %+v", to, d)
		}
		sc := addedClass(r, "gp3")
		if sc == nil {
			t.Errorf("%s: no gp3 class added, %+v", to, r.Added)
			continue
		}
		if got, _, _ := unstructured.NestedString(sc.Object, "provisioner"); got != prov {
			t.Errorf("%s: provisioner %s, want %s", to, got, prov)
		}
		if !slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, "gp3 is EKS's general-ssd class") }) {
			t.Errorf("%s: %q", to, r.Notes)
		}
	}
}

// check that a class the target's clusters come with needs nothing, another platform's built-in class is written as the target's, and one whose driver and parameters aren't documented is asked about
func TestMissingBuiltinClass(t *testing.T) {
	// managed-csi on AKS is there already
	r := translateObjs(t, platform.Unknown, platform.AKS, nil, Source{}, claimOf("managed-csi", "1Gi"))
	if len(r.Decisions) != 0 || addedClass(r, "managed-csi") != nil {
		t.Errorf("%+v %+v", r.Decisions, r.Added)
	}
	// premium-rwo is GKE's pd-ssd, premium-ssd on EKS is io2
	r = translateObjs(t, platform.GKE, platform.EKS, nil, Source{}, claimOf("premium-rwo", "10Gi"))
	if sc := addedClass(r, "premium-rwo"); sc == nil || sc.Object["parameters"].(map[string]any)["type"] != "io2" {
		t.Errorf("%+v %+v", r.Decisions, r.Added)
	}
	// io2 starts at 4 GiB, so a 1 GiB claim's class is gp3, https://docs.aws.amazon.com/ebs/latest/userguide/ebs-volume-types.html read 2026-12-29
	r = translateObjs(t, platform.GKE, platform.EKS, nil, Source{}, claimOf("premium-rwo", "1Gi"))
	if sc := addedClass(r, "premium-rwo"); sc == nil || sc.Object["parameters"].(map[string]any)["type"] != "gp3" {
		t.Errorf("1Gi %+v %+v", r.Decisions, r.Added)
	}
	// azurefile-csi's parameters aren't documented, so its claims are asked about, nothing is guessed
	r = translateObjs(t, platform.AKS, platform.EKS, nil, Source{}, claimOf("azurefile-csi", "1Gi"))
	if decisionFor(r, "claim-class/azurefile-csi") == nil || addedClass(r, "azurefile-csi") != nil {
		t.Errorf("%+v %+v", r.Decisions, r.Added)
	}
	// standard from a source that isnt GKE could be kind's, so its decided
	r = translateObjs(t, platform.Unknown, platform.EKS, nil, Source{}, claimOf("standard", "1Gi"))
	if decisionFor(r, "claim-class/standard") == nil {
		t.Errorf("%+v", r.Decisions)
	}
	// from GKE too, its driver and type aren't documented
	r = translateObjs(t, platform.GKE, platform.EKS, nil, Source{}, claimOf("standard", "10Gi"))
	if decisionFor(r, "claim-class/standard") == nil || addedClass(r, "standard") != nil {
		t.Errorf("%+v %+v", r.Decisions, r.Added)
	}
	// GKE's standard-rwo is documented, so its claims get the target's class with no decision
	r = translateObjs(t, platform.GKE, platform.EKS, nil, Source{}, claimOf("standard-rwo", "10Gi"))
	if sc := addedClass(r, "standard-rwo"); sc == nil || len(r.Decisions) != 0 {
		t.Errorf("%+v %+v", r.Decisions, r.Added)
	}
	// a profile naming the tier's class takes the claims, nothing is added
	prof := &targetprofile.Profile{Target: targetprofile.Target{Platform: "aks", Storage: map[string]targetprofile.StorageTier{"general-ssd": {Class: "fast"}}}}
	r = translateObjs(t, platform.EKS, platform.AKS, nil, Source{Profile: prof}, claimOf("gp3", "1Gi"))
	if addedClass(r, "gp3") != nil {
		t.Errorf("%+v", r.Added)
	}
	if op := opAt(patchFor(r, "PersistentVolumeClaim", "data"), "/spec/storageClassName"); op == nil || op.Value != "fast" {
		t.Errorf("%+v", op)
	}
}

// check that the profile's map answers for a class the export doesnt hold, moving its claims, and keep leaves them as they are, with no decision
func TestMissingClassMapped(t *testing.T) {
	prof := &targetprofile.Profile{Target: targetprofile.Target{Platform: "eks"}, Map: targetprofile.Map{StorageClasses: map[string]string{"fast-local": "gp3"}}}
	r := translateObjs(t, platform.Kind, platform.EKS, nil, Source{Profile: prof}, missingClaim)
	if decisionFor(r, "claim-class/fast-local") != nil {
		t.Fatalf("%+v", r.Decisions)
	}
	if op := opAt(patchFor(r, "PersistentVolumeClaim", "data"), "/spec/storageClassName"); op == nil || op.Value != "gp3" {
		t.Errorf("%+v", op)
	}
	prof.Map.StorageClasses["fast-local"] = targetprofile.Keep
	r = translateObjs(t, platform.Kind, platform.EKS, nil, Source{Profile: prof}, missingClaim)
	if decisionFor(r, "claim-class/fast-local") != nil || patchFor(r, "PersistentVolumeClaim", "data") != nil {
		t.Errorf("%+v %+v", r.Decisions, r.Patches)
	}
}

// check that a shared claim on a disk class stops with no default, and shared-file moves it to the profile's shared-file class
func TestSharedClaimOnDisk(t *testing.T) {
	r := translateObjs(t, platform.AKS, platform.EKS, nil, Source{}, diskClass, sharedOnDisk)
	d := decisionFor(r, "shared-claim/shop/files")
	if d == nil || !slices.Equal(d.Options, []string{AsIs, LeaveOut}) || d.Default != "" {
		t.Fatalf("%+v", r.Decisions)
	}
	// checking if a profile naming a shared-file class offers it
	r = translateObjs(t, platform.AKS, platform.EKS, nil, Source{Profile: sharedProfile(false)}, diskClass, sharedOnDisk)
	d = decisionFor(r, "shared-claim/shop/files")
	if d == nil || !slices.Equal(d.Options, []string{SharedFile, AsIs, LeaveOut}) || d.Default != "" {
		t.Fatalf("%+v", r.Decisions)
	}
	d.Choose = SharedFile
	r = translateObjs(t, platform.AKS, platform.EKS, []Decision{*d}, Source{Profile: sharedProfile(false)}, diskClass, sharedOnDisk)
	if op := opAt(patchFor(r, "PersistentVolumeClaim", "files"), "/spec/storageClassName"); op == nil || op.Value != "efs-sc" {
		t.Errorf("%+v", patchFor(r, "PersistentVolumeClaim", "files"))
	}
}

// check that a shared claim with no class defaults to the profile's shared-file class, and needs no decision when that class is the default
func TestSharedClaimNoClass(t *testing.T) {
	r := translateObjs(t, platform.GKE, platform.EKS, nil, Source{}, sharedNoCls)
	if d := decisionFor(r, "shared-claim/shop/files"); d == nil || !slices.Equal(d.Options, []string{LeaveOut}) || d.Default != "" {
		t.Fatalf("%+v", r.Decisions)
	}
	r = translateObjs(t, platform.GKE, platform.EKS, nil, Source{Profile: sharedProfile(false)}, sharedNoCls)
	if d := decisionFor(r, "shared-claim/shop/files"); d == nil || d.Default != SharedFile || len(r.Undecided()) != 0 {
		t.Fatalf("%+v", r.Decisions)
	}
	if op := opAt(patchFor(r, "PersistentVolumeClaim", "files"), "/spec/storageClassName"); op == nil || op.Value != "efs-sc" {
		t.Errorf("%+v", patchFor(r, "PersistentVolumeClaim", "files"))
	}
	r = translateObjs(t, platform.GKE, platform.EKS, nil, Source{Profile: sharedProfile(true)}, sharedNoCls)
	if decisionFor(r, "shared-claim/shop/files") != nil {
		t.Errorf("%+v", r.Decisions)
	}
}

// check that a GKE ServiceAccount a workload runs as, with no annotation and no --cloud, stops with none, and --cloud or the profile's map answers instead
func TestUntracedIdentity(t *testing.T) {
	sa := "apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: orders, namespace: shop}"
	dep := "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: orders, namespace: shop}\nspec: {template: {spec: {serviceAccountName: orders, containers: [{name: app, image: nginx}]}}}"
	r := translateObjs(t, platform.GKE, platform.EKS, nil, Source{}, sa, dep)
	d := decisionFor(r, "identity-trace/shop/orders")
	if d == nil || !slices.Equal(d.Options, []string{NoIdentity}) || !strings.Contains(d.What, "--cloud") || !strings.Contains(d.What, "Deployment shop/orders") {
		t.Fatalf("%+v", r.Decisions)
	}
	if r := translateObjs(t, platform.GKE, platform.EKS, nil, Source{CloudRead: true}, sa, dep); decisionFor(r, "identity-trace/shop/orders") != nil {
		t.Errorf("--cloud: %+v", r.Decisions)
	}
	prof := &targetprofile.Profile{Target: targetprofile.Target{Platform: "eks", Account: "123456789012"}, Map: targetprofile.Map{Identities: map[string]string{"shop/orders": "arn:aws:iam::123456789012:role/orders"}}}
	if r := translateObjs(t, platform.GKE, platform.EKS, nil, Source{Profile: prof}, sa, dep); decisionFor(r, "identity-trace/shop/orders") != nil {
		t.Errorf("map: %+v", r.Decisions)
	}
	prof.Map.Identities["shop/orders"] = targetprofile.None
	if r := translateObjs(t, platform.GKE, platform.EKS, nil, Source{Profile: prof}, sa, dep); decisionFor(r, "identity-trace/shop/orders") != nil {
		t.Errorf("map none: %+v", r.Decisions)
	}
	// checking if an annotated one, or one from another cloud, needs no decision
	ann := "apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: orders, namespace: shop, annotations: {iam.gke.io/gcp-service-account: orders@example-project.iam.gserviceaccount.com}}"
	if r := translateObjs(t, platform.GKE, platform.EKS, nil, Source{}, ann, dep); decisionFor(r, "identity-trace/shop/orders") != nil {
		t.Errorf("annotated: %+v", r.Decisions)
	}
	if r := translateObjs(t, platform.AKS, platform.EKS, nil, Source{}, sa, dep); decisionFor(r, "identity-trace/shop/orders") != nil {
		t.Errorf("from AKS: %+v", r.Decisions)
	}
}

// check that the overlay's header names the source when the export didnt record its platform, instead of leaving a gap
func TestUnknownSourceHeader(t *testing.T) {
	r := translateObjs(t, platform.Unknown, platform.EKS, nil, Source{}, "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: settings, namespace: shop}")
	root := t.TempDir()
	if err := Write(root, r, nil, "test", RestoreInfo{}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(r.Dir), "kustomization.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "translated from a cluster on no known cloud for EKS") {
		t.Errorf("%s", b)
	}
}

// check that claims naming no class get a default class on EKS, whose clusters come with none, only when the target profile says the cluster has none or its decided,
// that a class the source marked default stays it, that a profile's default class serves them, and that AKS gets neither
func TestDefaultClass(t *testing.T) {
	const noClass = "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}}"
	// the source ran outside availability zones, so its default class kept its disks in one zone, defaultzones_test.go checks the zoned ones
	flat := Source{ZonesRead: true}
	noDefault := Source{ZonesRead: true, Profile: &targetprofile.Profile{Target: targetprofile.Target{Platform: "eks", NoDefaultClass: true}}}
	// checking if without a profile its decided, with no default, and nothing is added until it is
	r := translateObjs(t, platform.AKS, platform.EKS, nil, flat, noClass)
	d := decisionFor(r, DefaultClassFeature)
	if d == nil || !slices.Equal(d.Options, []string{AddDefault, AsIs}) || d.Default != "" || len(r.Undecided()) != 1 || len(r.Added) != 0 ||
		!strings.Contains(d.What, "other teams'") || !strings.Contains(d.What, "target.noDefaultClass") {
		t.Fatalf("decisions %+v added %+v", r.Decisions, r.Added)
	}
	// checking if as-is adds nothing and says so
	d.Choose = AsIs
	if r = translateObjs(t, platform.AKS, platform.EKS, []Decision{*d}, flat, noClass); len(r.Added) != 0 || !strings.Contains(notes(r), "left to the cluster's own default class") {
		t.Errorf("as-is: added %+v notes:\n%s", r.Added, notes(r))
	}
	// checking if add-default, or a profile saying the cluster has no default class, adds the general-ssd class marked default, with Auto Mode's driver
	d.Choose = AddDefault
	for name, r := range map[string]*Result{
		"add-default":    translateObjs(t, platform.AKS, platform.EKS, []Decision{*d}, flat, noClass),
		"noDefaultClass": translateObjs(t, platform.AKS, platform.EKS, nil, noDefault, noClass),
	} {
		if len(r.Added) != 1 || r.Added[0].GetName() != "general-ssd" || r.Added[0].GetAnnotations()["storageclass.kubernetes.io/is-default-class"] != "true" || len(r.Undecided()) != 0 {
			t.Fatalf("%s: added %+v decisions %+v", name, r.Added, r.Decisions)
		}
		if prov, _, _ := unstructured.NestedString(r.Added[0].Object, "provisioner"); prov != "ebs.csi.eks.amazonaws.com" {
			t.Errorf("%s: provisioner %q", name, prov)
		}
	}
	if r = translateObjs(t, platform.AKS, platform.EKS, nil, noDefault, noClass); decisionFor(r, DefaultClassFeature) != nil || !strings.Contains(notes(r), "target.noDefaultClass") {
		t.Errorf("noDefaultClass: decisions %+v notes:\n%s", r.Decisions, notes(r))
	}
	// checking if a profile marking a class default answers, with nothing added
	withDefault := Source{ZonesRead: true, Profile: &targetprofile.Profile{Target: targetprofile.Target{Platform: "eks", Storage: map[string]targetprofile.StorageTier{"premium-ssd": {Class: "io2", Default: true}}}}}
	if r = translateObjs(t, platform.AKS, platform.EKS, nil, withDefault, noClass); len(r.Added) != 0 || decisionFor(r, DefaultClassFeature) != nil || !strings.Contains(notes(r), "default class io2 serves them") {
		t.Errorf("profile default: added %+v decisions %+v notes:\n%s", r.Added, r.Decisions, notes(r))
	}
	// checking if a class the source marked default stays the default, and nothing is added or asked
	const defClass = "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast, annotations: {storageclass.kubernetes.io/is-default-class: \"true\"}}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: Premium_LRS}"
	r = translateObjs(t, platform.AKS, platform.EKS, nil, flat, noClass, defClass)
	if len(r.Added) != 0 || decisionFor(r, DefaultClassFeature) != nil || !strings.Contains(fmt.Sprint(r.Patches), "stays the default class") {
		t.Errorf("added %+v patches %+v", r.Added, r.Patches)
	}
	// checking if AKS, whose clusters have a default class, gets nothing added or asked
	if r = translateObjs(t, platform.EKS, platform.AKS, nil, flat, noClass); len(r.Added) != 0 || decisionFor(r, DefaultClassFeature) != nil {
		t.Errorf("aks added %+v", r.Added)
	}
	// checking if a class marked "false" isnt the default, as Kubernetes reads it: EKS gets one general-ssd default, and the class keeps its mark
	const notDefault = "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast, annotations: {storageclass.kubernetes.io/is-default-class: \"false\"}}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: Premium_LRS}"
	r = translateObjs(t, platform.AKS, platform.EKS, nil, noDefault, noClass, notDefault)
	if len(r.Added) != 1 || r.Added[0].GetName() != "general-ssd" || strings.Contains(fmt.Sprint(r.Patches), "stays the default class") {
		t.Errorf("false on eks: added %+v patches %+v", r.Added, r.Patches)
	}
	r = translateObjs(t, platform.AKS, platform.GKE, nil, flat, notDefault)
	if strings.Contains(fmt.Sprint(r.Patches), "no longer marked the default class") || strings.Contains(fmt.Sprint(r.Patches), "is-default-class") {
		t.Errorf("false on gke: patches %+v", r.Patches)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

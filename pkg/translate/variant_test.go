// tests a target profile's variant, region and account in a translation, across clouds and within one, like EKS standard to Auto Mode or a move to another region

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// an EKS standard export, an EBS class of the standard driver, a snapshot class, an internal NLB of the Load Balancer Controller, and a Deployment pulling from ECR in us-east-1
func eksStandard(t *testing.T) []*unstructured.Unstructured {
	return []*unstructured.Unstructured{
		u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: gp3}\nprovisioner: ebs.csi.aws.com\nparameters: {type: gp3, iops: \"6000\"}"),
		u(t, "apiVersion: snapshot.storage.k8s.io/v1\nkind: VolumeSnapshotClass\nmetadata: {name: ebs}\ndriver: ebs.csi.aws.com\ndeletionPolicy: Delete"),
		u(t, "apiVersion: v1\nkind: Service\nmetadata:\n  name: web\n  namespace: shop\n  annotations:\n    service.beta.kubernetes.io/aws-load-balancer-scheme: internal\n    service.beta.kubernetes.io/aws-load-balancer-ssl-cert: arn:aws:acm:us-east-1:111122223333:certificate/abc\nspec: {type: LoadBalancer, loadBalancerClass: service.k8s.aws/nlb, ports: [{port: 443}]}"),
		u(t, "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web, namespace: shop}\nspec: {template: {spec: {containers: [{name: web, image: 111122223333.dkr.ecr.us-east-1.amazonaws.com/shop/web:1.4}]}}}"),
	}
}

// check that a translation within one cloud is refused without a profile, and with an Auto Mode profile moves only the drivers and class, keeping parameters and exposure
func TestVariantEKSStandardToAutoMode(t *testing.T) {
	m := load(t)
	if _, err := Translate(eksStandard(t), platform.EKS, platform.EKS, m, nil, Source{}); err == nil || !strings.Contains(err.Error(), "needs a target profile") {
		t.Fatalf("without a profile: %v", err)
	}
	prof := profile(t, "target:\n  platform: eks\n  variant: auto-mode\n")
	r, err := Translate(eksStandard(t), platform.EKS, platform.EKS, m, nil, Source{Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "StorageClass", "gp3")
	// checking the class moves to Auto Mode's driver and its parameters stay as they are
	if p == nil || opAt(p, "/provisioner") == nil || opAt(p, "/provisioner").Value != "ebs.csi.eks.amazonaws.com" || opAt(p, "/parameters") != nil {
		t.Errorf("StorageClass: %+v", p)
	}
	if p := patchFor(r, "VolumeSnapshotClass", "ebs"); p == nil || opAt(p, "/driver").Value != "ebs.csi.eks.amazonaws.com" {
		t.Errorf("VolumeSnapshotClass: %+v", p)
	}
	p = patchFor(r, "Service", "web")
	// checking the Service moves to Auto Mode's class and keeps its certificate, the same cloud reads it
	if p == nil || opAt(p, "/spec/loadBalancerClass") == nil || opAt(p, "/spec/loadBalancerClass").Value != "eks.amazonaws.com/nlb" || opAt(p, "/metadata/annotations/service.beta.kubernetes.io~1aws-load-balancer-ssl-cert") != nil {
		t.Errorf("Service: %+v", p)
	}
	if r.Dir != "translations/te2e" {
		t.Errorf("dir %s", r.Dir)
	}
	// and back: an Auto Mode class to a standard profile
	back := profile(t, "target:\n  platform: eks\n  variant: standard\n")
	objs := []*unstructured.Unstructured{u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: auto}\nprovisioner: ebs.csi.eks.amazonaws.com\nparameters: {type: gp3}")}
	r, err = Translate(objs, platform.EKS, platform.EKS, m, nil, Source{Profile: back})
	if err != nil {
		t.Fatal(err)
	}
	if p := patchFor(r, "StorageClass", "auto"); p == nil || opAt(p, "/provisioner").Value != "ebs.csi.aws.com" {
		t.Errorf("back to standard: %+v", p)
	}
	// a profile of the same variant changes nothing
	same := profile(t, "target:\n  platform: eks\n  variant: auto-mode\n")
	r, err = Translate(objs, platform.EKS, platform.EKS, m, nil, Source{Profile: same})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Patches) != 0 {
		t.Errorf("same variant changed %+v", r.Patches)
	}
}

// check that across clouds a standard EKS target gets the standard driver and the Load Balancer Controller's class, and no profile keeps Auto Mode's, as v0.4 wrote
func TestVariantAcrossClouds(t *testing.T) {
	objs := []*unstructured.Unstructured{
		u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: managed}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: StandardSSD_LRS}"),
		u(t, "apiVersion: v1\nkind: Service\nmetadata: {name: web, namespace: shop}\nspec: {type: LoadBalancer, ports: [{port: 80}]}"),
	}
	for variant, want := range map[string][2]string{"": {"ebs.csi.eks.amazonaws.com", "eks.amazonaws.com/nlb"}, "standard": {"ebs.csi.aws.com", "service.k8s.aws/nlb"}} {
		src := Source{}
		// checking if the case names a variant, if so a profile names it
		if variant != "" {
			src.Profile = profile(t, "target:\n  platform: eks\n  variant: "+variant+"\n")
		}
		r, err := Translate(objs, platform.AKS, platform.EKS, load(t), nil, src)
		if err != nil {
			t.Fatal(err)
		}
		if p := patchFor(r, "StorageClass", "managed"); p == nil || opAt(p, "/provisioner").Value != want[0] {
			t.Errorf("%q StorageClass: %+v", variant, p)
		}
		if p := patchFor(r, "Service", "web"); p == nil || opAt(p, "/spec/loadBalancerClass") == nil || opAt(p, "/spec/loadBalancerClass").Value != want[1] {
			t.Errorf("%q Service: %+v", variant, p)
		}
	}
}

// check that with no profile naming a variant, a Service given Auto Mode's class gets a note that only Auto Mode serves it, and a profile naming one gets none
// on a standard cluster nothing serves eks.amazonaws.com/nlb, so the Service would stay Pending with no error
func TestVariantClassNote(t *testing.T) {
	objs := []*unstructured.Unstructured{u(t, "apiVersion: v1\nkind: Service\nmetadata: {name: web, namespace: shop}\nspec: {type: LoadBalancer, ports: [{port: 80}]}")}
	r, err := Translate(objs, platform.AKS, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	n := notes(r)
	for _, want := range []string{"Service shop/web: written with load balancer class eks.amazonaws.com/nlb, which only EKS's Auto Mode clusters serve", "stays Pending", "target.variant: standard writes service.k8s.aws/nlb"} {
		if !strings.Contains(n, want) {
			t.Errorf("notes don't say %q:\n%s", want, n)
		}
	}
	for _, v := range []string{"auto-mode", "standard"} {
		r, err := Translate(objs, platform.AKS, platform.EKS, load(t), nil, Source{Profile: profile(t, "target:\n  platform: eks\n  variant: "+v+"\n")})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(notes(r), "stays Pending") {
			t.Errorf("a profile naming %s must get no class note:\n%s", v, notes(r))
		}
	}
}

// check that GKE Autopilot drops a node pool selector with a note, within GKE and from another cloud, and GKE Standard keeps it
func TestVariantAutopilotPools(t *testing.T) {
	dep := func(label string) *unstructured.Unstructured {
		return u(t, "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: batch, namespace: shop}\nspec: {template: {spec: {nodeSelector: {"+label+": batch}, containers: [{name: b, image: busybox}]}}}")
	}
	ap := profile(t, "target:\n  platform: gke\n  variant: autopilot\n")
	for from, label := range map[platform.Distribution]string{platform.GKE: "cloud.google.com/gke-nodepool", platform.EKS: "eks.amazonaws.com/nodegroup"} {
		r, err := Translate([]*unstructured.Unstructured{dep(label)}, from, platform.GKE, load(t), nil, Source{Profile: ap})
		if err != nil {
			t.Fatal(err)
		}
		p := patchFor(r, "Deployment", "batch")
		if p == nil || !strings.Contains(notes(r), "placement relaxed") {
			t.Errorf("from %s: %+v\n%s", from, p, notes(r))
		}
	}
	std := profile(t, "target:\n  platform: gke\n  variant: standard\n  region: us-central1\n")
	r, err := Translate([]*unstructured.Unstructured{dep("cloud.google.com/gke-nodepool")}, platform.GKE, platform.GKE, load(t), nil, Source{Profile: std})
	if err != nil {
		t.Fatal(err)
	}
	if p := patchFor(r, "Deployment", "batch"); p != nil {
		t.Errorf("GKE Standard changed the pool: %+v", p)
	}
}

// check that a move to another region notes the values bound to the source's, and copies its images to the profile's registry
func TestVariantRegionMove(t *testing.T) {
	prof := profile(t, "target:\n  platform: eks\n  variant: standard\n  region: us-west-2\n  account: \"111122223333\"\n  registry: 111122223333.dkr.ecr.us-west-2.amazonaws.com\n")
	r, err := Translate(eksStandard(t), platform.EKS, platform.EKS, load(t), nil, Source{Profile: prof, Region: "us-east-1"})
	if err != nil {
		t.Fatal(err)
	}
	// checking the certificate in us-east-1 is noted, and nothing else of the same variant changed
	if !strings.Contains(notes(r), "Service shop/web holds values bound to the source's region or account, which break in us-west-2, account 111122223333") || !strings.Contains(notes(r), "AWS ARN (acm)") {
		t.Errorf("notes:\n%s", notes(r))
	}
	if p := patchFor(r, "StorageClass", "gp3"); p != nil {
		t.Errorf("the class changed in a region move: %+v", p)
	}
	// checking the image in us-east-1's registry is copied to us-west-2's
	if len(r.Images) != 1 || r.Images[0].Host != "111122223333.dkr.ecr.us-east-1.amazonaws.com" {
		t.Errorf("images %+v", r.Images)
	}
	if es := imageEntries(r.Images, profileRegistry(r)); len(es) != 1 || es[0]["newName"] != "111122223333.dkr.ecr.us-west-2.amazonaws.com/shop/web" {
		t.Errorf("images entries %+v", es)
	}
}

// check that the AKS create command takes the profile's region and network mode, and without a profile writes overlay as before
func TestVariantAKSCreate(t *testing.T) {
	for prof, want := range map[string][2]string{
		"": {"--location '<location>'", "--network-plugin azure --network-plugin-mode overlay"},
		"  variant: kubenet\n  region: westus3\n": {"--location westus3", "--network-plugin kubenet"},
	} {
		src := Source{}
		// checking if the case has a profile
		if prof != "" {
			src.Profile = profile(t, "target:\n  platform: aks\n"+prof)
		}
		r, err := Translate(eksStandard(t)[:1], platform.EKS, platform.AKS, load(t), nil, src)
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		azAKSCreate(&b, r, RestoreInfo{})
		if s := b.String(); !strings.Contains(s, want[0]) || !strings.Contains(s, want[1]) {
			t.Errorf("profile %q:\n%s", prof, s)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

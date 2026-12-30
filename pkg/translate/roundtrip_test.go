// tests that a translation builds with kustomize and that going there and back undoes what it did, and the helpers the round-trip tests share

package translate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/diff"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
	"setdrift.io/setdrift-engine/pkg/verify"
)

// writeSet takes objects and writes them as a one-file export a translation can build on, and gives back its root
func writeSet(t *testing.T, objs []*unstructured.Unstructured) string {
	t.Helper()
	root := t.TempDir()
	var docs []string
	// writing each object as a YAML document
	for _, o := range objs {
		b, err := yaml.Marshal(o.Object)
		if err != nil {
			t.Fatal(err)
		}
		docs = append(docs, string(b))
	}
	// the root kustomization, the set directory's and the one file holding every object
	files := map[string]string{
		"kustomization.yaml":     "resources:\n- set\n",
		"set/kustomization.yaml": "resources:\n- all.yaml\n",
		"set/all.yaml":           strings.Join(docs, "---\n"),
	}
	// writing each file, with its directory
	for f, body := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, f)), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, f), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// translated takes objects and two platforms, translates the objects with every default, writes the overlay and builds it as kustomize applies it
func translated(t *testing.T, objs []*unstructured.Unstructured, from, to platform.Distribution) []*unstructured.Unstructured {
	t.Helper()
	return translatedWith(t, objs, from, to, nil)
}

// homeProfile takes a cluster's objects and its platform, and gives back the target profile setdrift target-profile writes for it, read back through the loader as a file would be
func homeProfile(t *testing.T, objs []*unstructured.Unstructured, d platform.Distribution) *targetprofile.Profile {
	t.Helper()
	// invoking ProfileFor for the profile of the cluster, its defined in generate.go
	p, err := ProfileFor(objs, d, d, "home", "", load(t))
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	// invoking targetprofile.Parse as --target-profile reads it, so what the command writes always loads
	back, err := targetprofile.Parse(b, load(t))
	if err != nil {
		t.Fatalf("the profile of %s doesn't load: %v\n%s", d, err, b)
	}
	return back
}

// translatedWith is translated with a target profile, nil for none
func translatedWith(t *testing.T, objs []*unstructured.Unstructured, from, to platform.Distribution, prof *targetprofile.Profile) []*unstructured.Unstructured {
	t.Helper()
	return translatedChoosing(t, objs, from, to, prof, nil)
}

// translatedChoosing is translatedWith with decisions made, for those with no default
func translatedChoosing(t *testing.T, objs []*unstructured.Unstructured, from, to platform.Distribution, prof *targetprofile.Profile, ds []Decision) []*unstructured.Unstructured {
	t.Helper()
	root := writeSet(t, objs)
	// invoking Translate with the source region, its defined in translate.go
	// with no profile a target whose kinds of cluster serve different load balancer classes, EKS, asks which with no default, so the test answers it as a person with an Auto Mode cluster would
	// other targets don't ask, and an unused answer changes nothing
	earlier := ds
	if prof == nil {
		earlier = append([]Decision{{Feature: LoadBalancerClassFeature, Choose: "auto-mode"}}, ds...)
	}
	// the source was read with --cloud, so GKE's HttpLoadBalancing add-on is known on, as it is by default
	r, err := Translate(objs, from, to, load(t), earlier, Source{Region: "us-east-2", Profile: prof, Addons: []string{"httpLoadBalancing"}, AddonsRead: true})
	if err != nil {
		t.Fatal(err)
	}
	// checking if the translation stopped for decisions, every default should decide it
	if und := r.Undecided(); len(und) > 0 {
		t.Fatalf("%s to %s stopped for decisions: %+v", from, to, und)
	}
	// invoking Write to write the overlay, its defined in write.go
	if err := Write(root, r, []string{"set"}, "test", RestoreInfo{}); err != nil {
		t.Fatal(err)
	}
	// invoking verify.Build to build the overlay as kustomize does, its defined in pkg/verify/dryrun.go
	out, err := verify.Build(root, filepath.Join(root, filepath.FromSlash(r.Dir)))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// volumes takes a workload and gives back its Pod volumes, read without a copy, since kustomize's output holds Go ints that a deep copy panics on
func volumes(o *unstructured.Unstructured) []any {
	v, _, _ := unstructured.NestedFieldNoCopy(o.Object, "spec", "template", "spec", "volumes")
	l, _ := v.([]any)
	return l
}

// same takes two objects and tells if theyre equal as JSON, so number types dont matter, leaving out the translation's mark as diff does
func same(a, b *unstructured.Unstructured) bool {
	// invoking diff.WithoutTranslationMark to leave out the mark, its defined in pkg/diff/diff.go
	ja, _ := json.Marshal(diff.WithoutTranslationMark(a.Object))
	jb, _ := json.Marshal(diff.WithoutTranslationMark(b.Object))
	var x, y any
	_ = json.Unmarshal(ja, &x)
	_ = json.Unmarshal(jb, &y)
	return reflect.DeepEqual(x, y)
}

// find takes objects, a kind and a name and gives back the object of that kind and name, nil when theres none
func find(objs []*unstructured.Unstructured, kind, name string) *unstructured.Unstructured {
	// going through the objects for the one with this kind and name
	for _, o := range objs {
		if o.GetKind() == kind && o.GetName() == name {
			return o
		}
	}
	return nil
}

// check that a workload using an AWS identity, translated to GKE and back, is as it was
// check that the token translate gave it on GKE is taken out again, since EKS's webhook gives it
func TestRoundTripKeptIdentity(t *testing.T) {
	sa := u(t, `
apiVersion: v1
kind: ServiceAccount
metadata: {name: reports, namespace: shop, annotations: {eks.amazonaws.com/role-arn: "arn:aws:iam::111122223333:role/reports"}}`)
	dep := u(t, `
apiVersion: apps/v1
kind: Deployment
metadata: {name: reports, namespace: shop}
spec:
  selector: {matchLabels: {app: reports}}
  template:
    metadata: {labels: {app: reports}}
    spec:
      serviceAccountName: reports
      containers: [{name: reports, image: busybox, ports: [{containerPort: 8080}], env: [{name: MODE, value: prod}]}]`)
	// translating the ServiceAccount and Deployment to GKE
	onGKE := translated(t, []*unstructured.Unstructured{sa, dep}, platform.EKS, platform.GKE)
	g := find(onGKE, "Deployment", "reports")
	// checking if the Deployment got the one token volume on GKE
	if vols := volumes(g); len(vols) != 1 {
		t.Fatalf("on GKE the Pods need the token: %+v", g.Object)
	}
	// checking if it carries the translation's code and an 8 character id
	if got, _, _ := unstructured.NestedString(g.Object, "metadata", "annotations", "setdrift.io/translation"); !strings.HasPrefix(got, "te2g-") || len(got) != len("te2g-")+8 {
		t.Errorf("on GKE the object carries the translation's code: %q", got)
	}
	// translating back to EKS
	back := translated(t, onGKE, platform.GKE, platform.EKS)
	// checking if the Deployment came back as it was
	if got := find(back, "Deployment", "reports"); !same(got, dep) {
		gb, _ := yaml.Marshal(got.Object)
		t.Errorf("back on EKS the Deployment isn't as it was:\n%s", gb)
	}
	// to a third cloud, the token stays and isnt added twice
	onAKS := translated(t, onGKE, platform.GKE, platform.AKS)
	a := find(onAKS, "Deployment", "reports")
	// checking if the Deployment still has one token volume
	if vols := volumes(a); len(vols) != 1 {
		t.Errorf("on AKS, one token volume: %+v", vols)
	}
}

// check that a translation for EKS writes for Auto Mode, its EBS driver, and with auto-mode chosen its load balancer class on a load balancer Service
func TestForEKSAutoMode(t *testing.T) {
	r, err := Translate([]*unstructured.Unstructured{u(t, `
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata: {name: standard-rwo}
provisioner: pd.csi.storage.gke.io
parameters: {type: pd-balanced}`), u(t, `
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop, annotations: {networking.gke.io/load-balancer-type: Internal}}
spec: {type: LoadBalancer, ports: [{port: 80}]}`)}, platform.GKE, platform.EKS, load(t), []Decision{{Feature: LoadBalancerClassFeature, Choose: "auto-mode"}}, Source{})
	if err != nil {
		t.Fatal(err)
	}
	// checking if the class moves to Auto Mode's EBS driver
	if p := patchFor(r, "StorageClass", "standard-rwo"); p == nil || opAt(p, "/provisioner").Value != "ebs.csi.eks.amazonaws.com" {
		t.Errorf("storage class %+v", p)
	}
	p := patchFor(r, "Service", "web")
	// checking if the Service gets Auto Mode's class and stays internal
	if p == nil || opAt(p, "/spec/loadBalancerClass") == nil || opAt(p, "/spec/loadBalancerClass").Value != "eks.amazonaws.com/nlb" ||
		opAt(p, "/metadata/annotations/service.beta.kubernetes.io~1aws-load-balancer-scheme").Value != "internal" {
		t.Errorf("service %+v", p)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

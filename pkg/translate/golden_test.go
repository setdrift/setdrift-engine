// tests the golden case: acme/shop from AKS and from GKE into the same EKS target, the same target part with a different map per source,
// so the two translations land on the same EKS values from different cases, and each overlay is compared with its expected files

package translate

import (
	"bytes"
	"flag"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
	"setdrift.io/setdrift-engine/pkg/verify"
)

var update = flag.Bool("update", false, "rewrite the golden case's expected files in testdata/golden/*/expected")

// goldenDir is where the golden case's fixtures are
const goldenDir = "testdata/golden"

// goldenFiles are the overlay's files the golden case compares
var goldenFiles = []string{"kustomization.yaml", "translate-decisions.yaml", "README.md"}

// goldenProfile takes a source's directory and gives back its EKS profile, the shared target part with the source's map, read as --target-profile reads a file
func goldenProfile(t *testing.T, src string) *targetprofile.Profile {
	t.Helper()
	tgt, err := os.ReadFile(filepath.Join(goldenDir, "target.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	mp, err := os.ReadFile(filepath.Join(goldenDir, src, "map.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	b := append([]byte("apiVersion: setdrift.io/v1alpha1\nkind: TargetProfile\n"), mp...)
	b = append(b, tgt...)
	p, err := targetprofile.Parse(b, load(t))
	if err != nil {
		t.Fatalf("%s's profile doesn't load: %v", src, err)
	}
	return p
}

// goldenObjects takes a source's directory and gives back its export's objects
func goldenObjects(t *testing.T, src string) []*unstructured.Unstructured {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(goldenDir, src, "export.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var objs []*unstructured.Unstructured
	for _, doc := range bytes.Split(b, []byte("\n---\n")) {
		objs = append(objs, u(t, string(doc)))
	}
	return objs
}

// goldenDecisions takes a source's directory and gives back the choices made for it, none when it has no decisions file
func goldenDecisions(t *testing.T, src string) []Decision {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(goldenDir, src, "decisions.yaml"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var ds []Decision
	if err := yaml.UnmarshalStrict(b, &ds); err != nil {
		t.Fatal(err)
	}
	return ds
}

// goldenTranslate takes a source's directory and its platform, translates its export into EKS with its profile and choices, and gives back the export's root and the overlay's directory
func goldenTranslate(t *testing.T, src string, from platform.Distribution) (string, string) {
	t.Helper()
	objs := goldenObjects(t, src)
	root := writeSet(t, objs)
	r, err := Translate(objs, from, platform.EKS, load(t), goldenDecisions(t, src), Source{Region: "eastus2", Profile: goldenProfile(t, src)})
	if err != nil {
		t.Fatal(err)
	}
	// checking if the translation stopped for decisions, the golden case's choices should answer every one
	if und := r.Undecided(); len(und) > 0 {
		t.Fatalf("%s stopped for decisions: %+v", src, und)
	}
	if err := Write(root, r, []string{"set"}, "test", RestoreInfo{Cluster: "acme"}); err != nil {
		t.Fatal(err)
	}
	return root, filepath.Join(root, filepath.FromSlash(r.Dir))
}

// check that each source's overlay is what its expected files say, rewritten with -update
func TestGoldenCase(t *testing.T) {
	for src, from := range map[string]platform.Distribution{"aks": platform.AKS, "gke": platform.GKE} {
		t.Run(src, func(t *testing.T) {
			_, dir := goldenTranslate(t, src, from)
			for _, f := range goldenFiles {
				got, err := os.ReadFile(filepath.Join(dir, f))
				if err != nil {
					t.Fatal(err)
				}
				want := filepath.Join(goldenDir, src, "expected", f)
				if *update {
					if err := os.MkdirAll(filepath.Dir(want), 0o750); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(want, got, 0o600); err != nil {
						t.Fatal(err)
					}
					continue
				}
				exp, err := os.ReadFile(want) //#nosec G304 -- a fixture path built from constants
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, exp) {
					t.Errorf("%s differs from %s, run go test ./pkg/translate -run TestGoldenCase -update if the change is intended:\n%s", f, want, got)
				}
			}
		})
	}
}

// eksValues takes a built translation and gives back what EKS reads from it, by object: each claim's class, each workload's images,
// each ServiceAccount's role, each Service's load balancer, and each StorageClass left
func eksValues(objs []*unstructured.Unstructured) map[string]string {
	out := map[string]string{}
	for _, o := range objs {
		key := o.GetKind() + " " + qualified(o)
		switch o.GetKind() {
		case "PersistentVolumeClaim":
			out[key], _, _ = unstructured.NestedString(o.Object, "spec", "storageClassName")
		case "Deployment":
			cs, _, _ := unstructured.NestedSlice(o.Object, "spec", "template", "spec", "containers")
			for _, c := range cs {
				img, _ := c.(map[string]any)["image"].(string)
				out[key] += img + " "
			}
		case "ServiceAccount":
			out[key] = o.GetAnnotations()["eks.amazonaws.com/role-arn"]
		case "Service":
			cls, _, _ := unstructured.NestedString(o.Object, "spec", "loadBalancerClass")
			out[key] = cls + " " + o.GetAnnotations()["service.beta.kubernetes.io/aws-load-balancer-scheme"]
		case "StorageClass":
			out[key] = "left in"
		}
	}
	return out
}

// check the theory: acme/shop from AKS and from GKE, translated with the same target part and its own map, lands on the same EKS values
func TestGoldenSameTarget(t *testing.T) {
	got := map[string]map[string]string{}
	for src, from := range map[string]platform.Distribution{"aks": platform.AKS, "gke": platform.GKE} {
		root, dir := goldenTranslate(t, src, from)
		// invoking verify.Build to build the overlay as kustomize applies it, its defined in pkg/verify/dryrun.go
		objs, err := verify.Build(root, dir)
		if err != nil {
			t.Fatal(err)
		}
		got[src] = eksValues(objs)
	}
	want := map[string]string{
		"PersistentVolumeClaim shop/data":    "gp3",
		"PersistentVolumeClaim shop/uploads": "efs-sc",
		"Deployment shop/orders":             "123456789012.dkr.ecr.us-east-1.amazonaws.com/shop/orders:1.4.2 ",
		"Deployment shop/web":                "123456789012.dkr.ecr.us-east-1.amazonaws.com/shop/web:1.4.2 ",
		"ServiceAccount shop/orders":         "arn:aws:iam::123456789012:role/shop-orders",
		"Service shop/web":                   "service.k8s.aws/nlb internal",
	}
	for src, vals := range got {
		if !maps.Equal(vals, want) {
			t.Errorf("%s lands on\n%v\nwant\n%v", src, vals, want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests that a class translate keeps by name is never called the old platform's, and that users' own names stay theirs

package translate

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/verify"
)

// classAndClaim gives back a StorageClass of a name and provisioner, and a claim for it in shop
func classAndClaim(t *testing.T, name, provisioner string) []*unstructured.Unstructured {
	t.Helper()
	return []*unstructured.Unstructured{
		u(t, fmt.Sprintf(`
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: %s
provisioner: %s
`, name, provisioner)),
		u(t, fmt.Sprintf(`
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: orders-data
  namespace: shop
spec:
  accessModes: [ReadWriteOnce]
  storageClassName: %s
  resources:
    requests:
      storage: 10Gi
`, name)),
	}
}

// misfitsOf checks built objects against the capability map for a target as verify's dry run does, and gives back every reason
func misfitsOf(m *capability.Map, objs []*unstructured.Unstructured, to platform.Distribution) []string {
	in := make([]capability.Object, len(objs))
	for i, o := range objs {
		gvk := o.GroupVersionKind()
		in[i] = capability.Object{Ref: verify.Ref(o), Group: gvk.Group, Kind: gvk.Kind, Content: o.Object}
	}
	var out []string
	for _, mf := range m.Misfits(in, to) {
		for _, r := range mf.Reasons {
			out = append(out, mf.Ref+": "+r)
		}
	}
	return out
}

// TestKeptClassNameNotForeign checks AKS's managed-csi and GKE's standard-rwo, translated to every other platform, keep their names with no note or misfit calling them the old platform's
func TestKeptClassNameNotForeign(t *testing.T) {
	m := load(t)
	for _, c := range []struct {
		name, provisioner string
		from              platform.Distribution
	}{
		{"managed-csi", "disk.csi.azure.com", platform.AKS},
		{"standard-rwo", "pd.csi.storage.gke.io", platform.GKE},
	} {
		for _, to := range []platform.Distribution{platform.EKS, platform.AKS, platform.GKE} {
			if to == c.from {
				continue
			}
			t.Run(fmt.Sprintf("%s %s to %s", c.from, c.name, to), func(t *testing.T) {
				// invoking checkKeptClass for the notes, reasons and verify's misfits, its defined below
				checkKeptClass(t, m, c.name, c.provisioner, c.from, to)
			})
		}
	}
}

// checkKeptClass translates a class and a claim for it, and checks no note, reason or misfit calls the kept name the old platform's
func checkKeptClass(t *testing.T, m *capability.Map, name, provisioner string, from, to platform.Distribution) {
	t.Helper()
	objs := classAndClaim(t, name, provisioner)
	// the class here names no type, so it's the driver's default, pd-standard, not the real standard-rwo's pd-balanced, and pd-standard is Standard HDD on AKS,
	// whose "up to" figures SetDrift can't say hold it, so it's decided below-source, TestSizeFloorProbes asks it
	floor := []Decision{{Feature: "storage-floor/" + name, Choose: BelowSource}}
	r, err := Translate(objs, from, to, m, floor, Source{Region: "us-east-2"})
	if err != nil {
		t.Fatal(err)
	}
	said := slices.Clone(r.Notes)
	for _, p := range r.Patches {
		said = append(said, p.Why...)
	}
	// checking if any note or reason calls the kept name another platform's
	for _, s := range said {
		if strings.Contains(s, "storage class "+name) {
			t.Errorf("calls the kept class name another platform's: %s", s)
		}
	}
	// invoking translated to build the overlay as kustomize applies it, and checking it as verify's dry run does
	for _, mf := range misfitsOf(m, translatedChoosing(t, objs, from, to, nil, floor), to) {
		if strings.Contains(mf, name) {
			t.Errorf("verify would call the translation wont-work: %s", mf)
		}
	}
}

// TestClassStillForeign checks a class still on another platform's provisioner, and a claim for a built-in class the export doesnt hold, are still another platform's
func TestClassStillForeign(t *testing.T) {
	m := load(t)
	objs := classAndClaim(t, "managed-csi", "disk.csi.azure.com")
	got := strings.Join(misfitsOf(m, objs, platform.EKS), "\n")
	if !strings.Contains(got, "StorageClass managed-csi: storage class managed-csi") {
		t.Errorf("an AKS class still on AKS's provisioner must be a misfit on EKS:\n%s", got)
	}
	got = strings.Join(misfitsOf(m, objs[1:], platform.EKS), "\n")
	if !strings.Contains(got, "storage class managed-csi") {
		t.Errorf("a claim for AKS's built-in class, with no class in the export, must be a misfit on EKS:\n%s", got)
	}
}

// TestUsersOwnNamesNotForeign checks a class named like a cloud's, gce-fast, and an agentpool label on a Deployment are the user's own, while agentpool in a nodeSelector is still AKS's
func TestUsersOwnNamesNotForeign(t *testing.T) {
	m := load(t)
	claim := classAndClaim(t, "gce-fast", "ebs.csi.aws.com")[1:]
	if got := misfitsOf(m, claim, platform.EKS); len(got) > 0 {
		t.Errorf("gce-fast is the user's own class name, not GKE's: %v", got)
	}
	dep := u(t, `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: shop
  labels: {agentpool: blue}
spec:
  selector:
    matchLabels: {app: web}
  template:
    metadata:
      labels: {app: web, agentpool: blue}
    spec:
      containers: [{name: web, image: nginx}]
`)
	r, err := Translate([]*unstructured.Unstructured{dep}, platform.AKS, platform.EKS, m, nil, Source{Region: "us-east-2"})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range r.Patches {
		for _, op := range p.Ops {
			if strings.Contains(op.Path, "agentpool") {
				t.Errorf("the user's agentpool label was removed: %+v", op)
			}
		}
	}
	placed := u(t, `
apiVersion: v1
kind: Pod
metadata:
  name: web
  namespace: shop
spec:
  nodeSelector: {agentpool: blue}
  containers: [{name: web, image: nginx}]
`)
	if got := strings.Join(misfitsOf(m, []*unstructured.Unstructured{placed}, platform.EKS), "\n"); !strings.Contains(got, "agentpool") {
		t.Errorf("agentpool in a nodeSelector is AKS's and must be a misfit on EKS:\n%s", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

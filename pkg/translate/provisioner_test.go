// tests the node-provisioner decision, Karpenter's AWS install left out on AKS and GKE, with the target's node auto-provisioning said, and EKS untouched

package translate

import (
	"bytes"
	"os"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// karpenterObjects reads the fixture, Karpenter's AWS install from the test corpus's karpenter chart, a NodePool, its EC2NodeClass and the shop's Deployment
func karpenterObjects(t *testing.T) []*unstructured.Unstructured {
	t.Helper()
	b, err := os.ReadFile("testdata/karpenter/export.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var objs []*unstructured.Unstructured
	for _, doc := range bytes.Split(b, []byte("\n---\n")) {
		objs = append(objs, u(t, string(doc)))
	}
	return objs
}

// leftOut gives back the objects a result deletes, as kind/name
func leftOut(r *Result) []string {
	var out []string
	for _, p := range r.Patches {
		// checking if the patch takes the object out
		if p.Delete {
			out = append(out, p.Kind+"/"+p.Name)
		}
	}
	slices.Sort(out)
	return out
}

// check that for AKS and GKE the whole install is one decision, equivalent by default, every part of it left out and the shop's Deployment kept, with how to turn on the target's own provisioning
func TestNodeProvisionerDecision(t *testing.T) {
	want := []string{"ClusterRole/karpenter", "CustomResourceDefinition/ec2nodeclasses.karpenter.k8s.aws", "CustomResourceDefinition/nodepools.karpenter.sh",
		"Deployment/karpenter", "EC2NodeClass/default", "NodePool/general", "ServiceAccount/karpenter"}
	for to, says := range map[platform.Distribution]string{platform.AKS: "--node-provisioning-mode Auto", platform.GKE: "--enable-autoprovisioning"} {
		r, err := Translate(karpenterObjects(t), platform.EKS, to, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		// checking theres one decision, node-provisioner, taking its default
		if len(r.Decisions) != 1 || r.Decisions[0].Feature != NodeProvisionerFeature || r.Decisions[0].Default != Equivalent || len(r.Undecided()) != 0 {
			t.Fatalf("%s: decisions %+v", to, r.Decisions)
		}
		if got := leftOut(r); !slices.Equal(got, want) {
			t.Errorf("%s: left out %v, want %v", to, got, want)
		}
		notes := strings.Join(r.Notes, "\n")
		// checking the note says how to turn on the target's own, and names the NodePool to write again
		if !strings.Contains(notes, says) || !strings.Contains(notes, "NodePool was general") {
			t.Errorf("%s: notes %s", to, notes)
		}
		// invoking translated to build the overlay as kustomize applies it, its defined in roundtrip_test.go, only the shop's Deployment is left
		if built := translated(t, karpenterObjects(t), platform.EKS, to); len(built) != 1 || built[0].GetName() != "web" {
			t.Errorf("%s: the overlay builds %d objects", to, len(built))
		}
		// checking the ServiceAccount left out keeps no AWS identity, theres nothing left to federate
		if len(r.Identities) != 0 {
			t.Errorf("%s: identities kept %+v", to, r.Identities)
		}
	}
}

// check that leave-out takes the install out without the equivalent's advice or the create command's flag
func TestNodeProvisionerLeaveOut(t *testing.T) {
	r, err := Translate(karpenterObjects(t), platform.EKS, platform.AKS, load(t), []Decision{{Feature: NodeProvisionerFeature, Choose: LeaveOut}}, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if len(leftOut(r)) != 7 || r.NodeProvisioner != LeaveOut {
		t.Fatalf("left out %v, choice %q", leftOut(r), r.NodeProvisioner)
	}
	if notes := strings.Join(r.Notes, "\n"); strings.Contains(notes, "node-provisioning-mode") {
		t.Errorf("leave-out must not say how to turn on node auto-provisioning: %s", notes)
	}
	var b strings.Builder
	// invoking azAKSCreate, its defined in infra.go
	azAKSCreate(&b, r, RestoreInfo{})
	if strings.Contains(b.String(), "--node-provisioning-mode") {
		t.Errorf("leave-out must not turn it on in the create command:\n%s", b.String())
	}
	// checking the equivalent does turn it on there
	r, _ = Translate(karpenterObjects(t), platform.EKS, platform.AKS, load(t), nil, Source{})
	b.Reset()
	azAKSCreate(&b, r, RestoreInfo{})
	if !strings.Contains(b.String(), "--node-provisioning-mode Auto") {
		t.Errorf("equivalent must turn it on in the create command:\n%s", b.String())
	}
}

// check that a NodePool with no sign of Karpenter's AWS provider gets no node-provisioner decision, it could be for AKS's own Karpenter
func TestNodeProvisionerNeedsAWS(t *testing.T) {
	pool := u(t, "apiVersion: karpenter.sh/v1\nkind: NodePool\nmetadata: {name: general}\nspec:\n  template:\n    spec:\n      nodeClassRef: {group: karpenter.azure.com, kind: AKSNodeClass, name: default}\n")
	r, err := Translate([]*unstructured.Unstructured{pool}, platform.AKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range r.Decisions {
		// checking its not a node-provisioner decision
		if d.Feature == NodeProvisionerFeature {
			t.Errorf("unexpected %s decision", d.Feature)
		}
	}
}

// check that the install translated between EKS clusters, with a profile, stays as it is
func TestNodeProvisionerEKSUnchanged(t *testing.T) {
	objs := karpenterObjects(t)
	r, err := Translate(objs, platform.EKS, platform.EKS, load(t), nil, Source{Profile: homeProfile(t, objs, platform.EKS)})
	if err != nil {
		t.Fatal(err)
	}
	if got := leftOut(r); len(got) != 0 || r.NodeProvisioner != "" {
		t.Errorf("EKS to EKS left out %v", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

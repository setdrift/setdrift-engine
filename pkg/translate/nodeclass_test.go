// tests that a NodePool naming another cloud's node class names the target's, its default class where the target makes one, with a README note on what to create or check

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// nodeClassRefOf takes built objects and a NodePool's name and gives back its nodeClassRef as group/kind/name
func nodeClassRefOf(t *testing.T, objs []*unstructured.Unstructured, name string) string {
	t.Helper()
	for _, o := range objs {
		if o.GetKind() != "NodePool" || o.GetName() != name {
			continue
		}
		ref, _, _ := unstructured.NestedStringMap(o.Object, nodeClassRefPath...)
		return ref["group"] + "/" + ref["kind"] + "/" + ref["name"]
	}
	t.Fatalf("no NodePool %s built", name)
	return ""
}

// ec2Pool is a NodePool of EKS standard's Karpenter, exported without the rest of its install
const ec2Pool = `apiVersion: karpenter.sh/v1
kind: NodePool
metadata:
  name: shop
spec:
  template:
    spec:
      nodeClassRef: {group: karpenter.k8s.aws, kind: EC2NodeClass, name: shop-nodes}
      requirements:
      - {key: karpenter.sh/capacity-type, operator: In, values: [on-demand]}`

// check that each cross-cloud NodePool names the target's node class, the default where the target makes one, and the README says what to create or check
func TestNodeClassRef(t *testing.T) {
	standard := &targetprofile.Profile{Target: targetprofile.Target{Platform: "eks", Variant: "standard"}}
	autoPool := strings.NewReplacer("karpenter.k8s.aws", "eks.amazonaws.com", "EC2NodeClass", "NodeClass").Replace(ec2Pool)
	for name, c := range map[string]struct {
		pool     string
		from, to platform.Distribution
		prof     *targetprofile.Profile
		want     string
		note     string
	}{
		"AKS to Auto Mode":     {aksPool, platform.AKS, platform.EKS, nil, "eks.amazonaws.com/NodeClass/default", "NodePool shop now names NodeClass default (eks.amazonaws.com) for its nodes. Auto Mode makes it when a built-in NodePool"},
		"AKS to EKS standard":  {aksPool, platform.AKS, platform.EKS, standard, "karpenter.k8s.aws/EC2NodeClass/default", "NodePool shop now names EC2NodeClass default (karpenter.k8s.aws) for its nodes. Create it before the NodePool, with the node role"},
		"Auto Mode to AKS":     {autoPool, platform.EKS, platform.AKS, nil, "karpenter.azure.com/AKSNodeClass/default", "NodePool shop now names AKSNodeClass default (karpenter.azure.com) for its nodes. Node auto-provisioning makes it with its default NodePools"},
		"EKS standard to AKS":  {ec2Pool, platform.EKS, platform.AKS, nil, "karpenter.azure.com/AKSNodeClass/default", "NodePool shop now names AKSNodeClass default"},
		"AKS within AKS stays": {aksPool, platform.AKS, platform.AKS, &targetprofile.Profile{Target: targetprofile.Target{Platform: "aks", Variant: "kubenet"}}, "karpenter.azure.com/AKSNodeClass/default", ""},
		// within EKS the class stays, Auto Mode and standard's labels arent rewritten for each other
		"EKS standard to Auto Mode stays": {ec2Pool, platform.EKS, platform.EKS, &targetprofile.Profile{Target: targetprofile.Target{Platform: "eks", Variant: "auto-mode"}}, "karpenter.k8s.aws/EC2NodeClass/shop-nodes", ""},
	} {
		objs := []*unstructured.Unstructured{u(t, c.pool)}
		if got := nodeClassRefOf(t, translatedWith(t, objs, c.from, c.to, c.prof), "shop"); got != c.want {
			t.Errorf("%s: nodeClassRef %s, want %s", name, got, c.want)
		}
		r, err := Translate(objs, c.from, c.to, load(t), nil, Source{Profile: c.prof})
		if err != nil {
			t.Fatal(err)
		}
		if c.note == "" {
			if strings.Contains(notes(r), "for its nodes") {
				t.Errorf("%s: notes %s", name, notes(r))
			}
			continue
		}
		if !strings.Contains(notes(r), c.note) {
			t.Errorf("%s: notes %s", name, notes(r))
		}
		if p := patchFor(r, "NodePool", "shop"); p == nil || !strings.Contains(strings.Join(p.Why, "\n"), "nodeClassRef ") {
			t.Errorf("%s: reasons %+v", name, p)
		}
	}
}

// check that a NodePool for GKE, which runs no Karpenter, gets no node class
func TestNodeClassRefGKE(t *testing.T) {
	r, err := Translate([]*unstructured.Unstructured{u(t, aksPool)}, platform.AKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if p := patchFor(r, "NodePool", "shop"); p != nil && strings.Contains(strings.Join(p.Why, "\n"), "nodeClassRef") {
		t.Errorf("reasons %+v", p)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

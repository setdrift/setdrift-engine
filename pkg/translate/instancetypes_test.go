// tests that an instance type node label becomes the target's nearest types by vCPUs, memory and architecture, and goes with a note where none is close

package translate

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that a nodeSelector's EKS type becomes GKE's of the same shape, x86 and arm64, with no relaxed placement noted
func TestInstanceTypeSelectorToGKE(t *testing.T) {
	web := deployment(t, "web", `
      nodeSelector:
        node.kubernetes.io/instance-type: m5.large`)
	api := deployment(t, "api", `
      nodeSelector:
        beta.kubernetes.io/instance-type: c7g.xlarge`)
	objs := []*unstructured.Unstructured{web, api}
	r, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	got := translated(t, objs, platform.EKS, platform.GKE)
	// checking if m5.large became n2-standard-2, 2 vCPUs and 8 GiB on x86
	if sel := podSpecOf(t, got, "web")["nodeSelector"].(map[string]any); len(sel) != 1 || sel[instanceTypeLabel] != "n2-standard-2" {
		t.Errorf("web nodeSelector %v, want n2-standard-2", sel)
	}
	// checking if the beta label became the well-known one, and c7g.xlarge, 4 vCPUs and 8 GiB on arm64, became c4a-highcpu-4
	if sel := podSpecOf(t, got, "api")["nodeSelector"].(map[string]any); len(sel) != 1 || sel[instanceTypeLabel] != "c4a-highcpu-4" {
		t.Errorf("api nodeSelector %v, want c4a-highcpu-4", sel)
	}
	// checking if the reason names the shapes
	if p := patchFor(r, "Deployment", "web"); p == nil || !strings.Contains(strings.Join(p.Why, "\n"), "m5.large (2 vCPUs, 8 GiB, amd64) becomes n2-standard-2") {
		t.Errorf("web's reasons don't say the shape: %+v", p)
	}
	// checking if no note says the placement was relaxed, a mapped type isnt
	if strings.Contains(notes(r), "instance-type") {
		t.Errorf("a mapped instance type is no relaxed placement: %s", notes(r))
	}
}

// check that a node affinity's types become AKS's, two of one shape giving one type, and a NotIn keeping its operator
func TestInstanceTypeAffinityToAKS(t *testing.T) {
	d := deployment(t, "orders", `
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
            - matchExpressions:
              - {key: node.kubernetes.io/instance-type, operator: In, values: [m7i.large, m6i.large, r7g.2xlarge]}
              - {key: node.kubernetes.io/instance-type, operator: NotIn, values: [t3.medium]}`)
	spec := podSpecOf(t, translated(t, []*unstructured.Unstructured{d}, platform.EKS, platform.AKS), "orders")
	exprs := spec["affinity"].(map[string]any)["nodeAffinity"].(map[string]any)["requiredDuringSchedulingIgnoredDuringExecution"].(map[string]any)["nodeSelectorTerms"].([]any)[0].(map[string]any)["matchExpressions"].([]any)
	in, notIn := exprs[0].(map[string]any), exprs[1].(map[string]any)
	// checking if the two general-purpose types became one, and the memory type its arm64 match
	if v := in["values"].([]any); in["operator"] != "In" || len(v) != 2 || v[0] != "Standard_D2s_v5" || v[1] != "Standard_E8ps_v5" {
		t.Errorf("In %v, want Standard_D2s_v5 and Standard_E8ps_v5", in)
	}
	// checking if the burstable type became AKS's burstable of the same shape
	if v := notIn["values"].([]any); notIn["operator"] != "NotIn" || len(v) != 1 || v[0] != "Standard_B2s" {
		t.Errorf("NotIn %v, want Standard_B2s", notIn)
	}
}

// check that AKS node autoprovisioning's own type label becomes the well-known one on EKS
func TestInstanceTypeSKULabelToEKS(t *testing.T) {
	d := deployment(t, "orders", `
      nodeSelector:
        karpenter.azure.com/sku-name: Standard_D4s_v5`)
	sel := podSpecOf(t, translated(t, []*unstructured.Unstructured{d}, platform.AKS, platform.EKS), "orders")["nodeSelector"].(map[string]any)
	// checking if the label became node.kubernetes.io/instance-type=m7i.xlarge and nothing else
	if len(sel) != 1 || sel[instanceTypeLabel] != "m7i.xlarge" {
		t.Errorf("nodeSelector %v, want %s=m7i.xlarge", sel, instanceTypeLabel)
	}
}

// check that a type with no close match on the target goes with a note naming its shape, here a GKE without arm64 types
func TestInstanceTypeNoCloseMatch(t *testing.T) {
	m := load(t)
	// keeping only GKE's x86 types, so an arm64 type has no match
	for i := range m.Platforms {
		if n := &m.Platforms[i].Translate.Nodes; m.Platforms[i].Distribution == platform.GKE {
			var x86 []capability.InstanceShape
			for _, s := range n.InstanceTypes {
				if s.Arch == "amd64" {
					x86 = append(x86, s)
				}
			}
			n.InstanceTypes = x86
		}
	}
	d := deployment(t, "orders", `
      nodeSelector:
        node.kubernetes.io/instance-type: m7g.large`)
	r, err := Translate([]*unstructured.Unstructured{d}, platform.EKS, platform.GKE, m, nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	// checking if the note says the placement was relaxed and why
	if n := notes(r); !strings.Contains(n, "placement relaxed, node.kubernetes.io/instance-type=m7g.large") || !strings.Contains(n, "2 vCPUs, 8 GiB, arm64") {
		t.Errorf("notes %s", n)
	}
}

// check that GKE Autopilot, which picks its own machines, drops the type with the usual note, and that a type of the target's own stays
func TestInstanceTypeAutopilotAndOwn(t *testing.T) {
	d := deployment(t, "orders", `
      nodeSelector:
        node.kubernetes.io/instance-type: m5.large`)
	ap := profile(t, "target:\n  platform: gke\n  variant: autopilot\n")
	r, err := Translate([]*unstructured.Unstructured{d}, platform.EKS, platform.GKE, load(t), nil, Source{Profile: ap})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(notes(r), "placement relaxed, node.kubernetes.io/instance-type=m5.large is the source's own") {
		t.Errorf("Autopilot notes %s", notes(r))
	}
	own := deployment(t, "orders", `
      nodeSelector:
        node.kubernetes.io/instance-type: m7i.large`)
	std := profile(t, "target:\n  platform: eks\n  variant: standard\n  region: us-west-2\n")
	r, err = Translate([]*unstructured.Unstructured{own}, platform.EKS, platform.EKS, load(t), nil, Source{Profile: std})
	if err != nil {
		t.Fatal(err)
	}
	// checking if EKS to EKS leaves its own type alone
	if p := patchFor(r, "Deployment", "orders"); p != nil {
		t.Errorf("EKS changed its own type: %+v", p)
	}
}

// check that the nearest shape needs the same architecture and vCPUs and memory within a quarter, the nearest memory winning, then the family
func TestNearestShape(t *testing.T) {
	shapes := []capability.InstanceShape{
		{Family: "general", Arch: "amd64", VCPU: 2, MemoryGi: 7, Names: []string{"a"}},
		{Family: "general", Arch: "amd64", VCPU: 2, MemoryGi: 8, Names: []string{"b"}},
		{Family: "burstable", Arch: "amd64", VCPU: 2, MemoryGi: 4, Names: []string{"c"}},
		{Family: "compute", Arch: "amd64", VCPU: 2, MemoryGi: 4, Names: []string{"d"}},
	}
	for _, c := range []struct {
		src  capability.InstanceShape
		want string
	}{
		{capability.InstanceShape{Family: "general", Arch: "amd64", VCPU: 2, MemoryGi: 7.5}, "b"},
		{capability.InstanceShape{Family: "compute", Arch: "amd64", VCPU: 2, MemoryGi: 4}, "d"},
		{capability.InstanceShape{Family: "memory", Arch: "amd64", VCPU: 2, MemoryGi: 4}, "c"},
		{capability.InstanceShape{Family: "memory", Arch: "amd64", VCPU: 2, MemoryGi: 16}, ""},
		{capability.InstanceShape{Family: "general", Arch: "arm64", VCPU: 2, MemoryGi: 8}, ""},
		{capability.InstanceShape{Family: "general", Arch: "amd64", VCPU: 4, MemoryGi: 16}, ""},
	} {
		got := ""
		if s := nearestShape(c.src, shapes); s != nil {
			got = s.Names[0]
		}
		if got != c.want {
			t.Errorf("%+v: got %q, want %q", c.src, got, c.want)
		}
	}
}

// check that no two platforms list the same type name, and every shape is well formed, so a name finds one shape
func TestInstanceTypeTables(t *testing.T) {
	seen := map[string]platform.Distribution{}
	for _, p := range load(t).Platforms {
		for _, s := range p.Translate.Nodes.InstanceTypes {
			if s.VCPU <= 0 || s.MemoryGi <= 0 || len(s.Names) == 0 || (s.Arch != "amd64" && s.Arch != "arm64") || !slices.Contains([]string{"general", "compute", "memory", "burstable"}, s.Family) {
				t.Errorf("%s: malformed shape %+v", p.Distribution, s)
			}
			for _, n := range s.Names {
				if d, ok := seen[strings.ToLower(n)]; ok {
					t.Errorf("%s is listed by %s and %s", n, d, p.Distribution)
				}
				seen[strings.ToLower(n)] = p.Distribution
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

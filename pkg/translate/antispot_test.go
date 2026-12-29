// tests that a rule keeping Pods off spot stays one on the target, as required node affinity on the target's spot labels

package translate

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// offSpotWant is each target's spot labels as key NotIn value, the expressions an anti-spot rule becomes
var offSpotWant = map[platform.Distribution][]string{
	platform.EKS: {"eks.amazonaws.com/capacityType NotIn SPOT", "karpenter.sh/capacity-type NotIn spot"},
	platform.AKS: {"kubernetes.azure.com/priority NotIn spot", "kubernetes.azure.com/scalesetpriority NotIn spot", "karpenter.sh/capacity-type NotIn spot"},
	platform.GKE: {"cloud.google.com/gke-spot NotIn true", "cloud.google.com/gke-preemptible NotIn true"},
}

// requiredTerms takes a Pod spec and gives back each required node affinity term's expressions as key operator values
func requiredTerms(spec map[string]any) [][]string {
	terms, _, _ := unstructured.NestedSlice(spec, "affinity", "nodeAffinity", "requiredDuringSchedulingIgnoredDuringExecution", "nodeSelectorTerms")
	var out [][]string
	for _, term := range terms {
		var exprs []string
		tm, _ := term.(map[string]any)
		es, _ := tm["matchExpressions"].([]any)
		for _, e := range es {
			em := e.(map[string]any)
			s := fmt.Sprintf("%v %v", em["key"], em["operator"])
			if vs, ok := em["values"].([]any); ok {
				s += " " + strings.Trim(fmt.Sprint(vs), "[]")
			}
			exprs = append(exprs, s)
		}
		out = append(out, exprs)
	}
	return out
}

// check that a spot selector or affinity asking against spot becomes required affinity keeping the Pods off the target's spot nodes, with no spot toleration and no relaxed note
func TestAntiSpotPlacement(t *testing.T) {
	affinity := func(expr string) string {
		return `
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
            - matchExpressions:
              - ` + expr
	}
	cases := []struct {
		name      string
		from      platform.Distribution
		placement string
	}{
		{"gke-spot selector false", platform.GKE, `
      nodeSelector:
        cloud.google.com/gke-spot: "false"`},
		{"gke-preemptible selector false", platform.GKE, `
      nodeSelector:
        cloud.google.com/gke-preemptible: "false"`},
		{"affinity DoesNotExist", platform.GKE, affinity(`{key: cloud.google.com/gke-spot, operator: DoesNotExist}`)},
		{"affinity NotIn", platform.GKE, affinity(`{key: cloud.google.com/gke-spot, operator: NotIn, values: ["true"]}`)},
		{"affinity NotIn true and false", platform.GKE, affinity(`{key: cloud.google.com/gke-spot, operator: NotIn, values: ["true", "false"]}`)},
		{"affinity In false", platform.GKE, affinity(`{key: cloud.google.com/gke-preemptible, operator: In, values: ["false"]}`)},
		{"eks on-demand selector", platform.EKS, `
      nodeSelector:
        eks.amazonaws.com/capacityType: ON_DEMAND`},
		{"karpenter on-demand affinity", platform.EKS, affinity(`{key: karpenter.sh/capacity-type, operator: In, values: [on-demand]}`)},
		{"aks regular selector", platform.AKS, `
      nodeSelector:
        kubernetes.azure.com/priority: regular`},
		{"aks scalesetpriority DoesNotExist", platform.AKS, affinity(`{key: kubernetes.azure.com/scalesetpriority, operator: DoesNotExist}`)},
	}
	for _, c := range cases {
		for _, to := range []platform.Distribution{platform.EKS, platform.AKS, platform.GKE} {
			// a platform to itself isnt a translation, and karpenter's label is aks's too
			if c.from == to || c.name == "karpenter on-demand affinity" && to == platform.AKS {
				continue
			}
			objs := []*unstructured.Unstructured{deployment(t, "orders", c.placement)}
			spec := podSpecOf(t, translated(t, objs, c.from, to), "orders")
			// checking if the selector went
			if sel, _ := spec["nodeSelector"].(map[string]any); len(sel) != 0 {
				t.Errorf("%s to %s: selector %v, want none", c.name, to, sel)
			}
			// checking if one required term keeps the Pods off spot
			if got := requiredTerms(spec); len(got) != 1 || !slices.Equal(got[0], offSpotWant[to]) {
				t.Errorf("%s to %s: required terms %v, want [%v]", c.name, to, got, offSpotWant[to])
			}
			// checking if no spot toleration was added
			if tols, _ := spec["tolerations"].([]any); len(tols) != 0 {
				t.Errorf("%s to %s: tolerations %v, want none", c.name, to, tols)
			}
			r, err := Translate(objs, c.from, to, load(t), nil, Source{})
			if err != nil {
				t.Fatal(err)
			}
			p := patchFor(r, "Deployment", "orders")
			why := strings.Join(p.Why, "\n")
			// checking if the reason says it stays off spot, and nothing says the placement was relaxed
			if !strings.Contains(why, "stays off spot") || strings.Contains(why, "becomes") {
				t.Errorf("%s to %s: why %q, want stays off spot", c.name, to, why)
			}
			if notes := strings.Join(r.Notes, "\n"); strings.Contains(notes, "relaxed") {
				t.Errorf("%s to %s: notes %q, want no relaxed placement", c.name, to, notes)
			}
		}
	}
}

// check that a pin narrower than on-demand, like a capacity block, reserved capacity or a value of the wrong case, isnt read as off spot and is relaxed with a note
func TestNarrowCapacityPinsRelaxed(t *testing.T) {
	cases := map[string]string{
		"capacity block": `
      nodeSelector:
        eks.amazonaws.com/capacityType: CAPACITY_BLOCK`,
		"reserved": `
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
            - matchExpressions:
              - {key: karpenter.sh/capacity-type, operator: In, values: [reserved]}`,
		"lowercase spot": `
      nodeSelector:
        eks.amazonaws.com/capacityType: spot`,
	}
	for name, placement := range cases {
		objs := []*unstructured.Unstructured{deployment(t, "orders", placement)}
		spec := podSpecOf(t, translated(t, objs, platform.EKS, platform.GKE), "orders")
		// checking if nothing keeps the Pods off spot in its place
		if got := requiredTerms(spec); len(got) != 0 {
			t.Errorf("%s: required terms %v, want none", name, got)
		}
		r, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		// checking if the README says the placement was relaxed
		if notes := strings.Join(r.Notes, "\n"); !strings.Contains(notes, "placement relaxed") {
			t.Errorf("%s: notes %q, want placement relaxed", name, notes)
		}
		if why := strings.Join(patchFor(r, "Deployment", "orders").Why, "\n"); strings.Contains(why, "stays off spot") {
			t.Errorf("%s: why %q, want no off spot", name, why)
		}
	}
}

// check that an anti-spot selector beside other labels and a required affinity is ANDed into each of its terms, the other labels staying in the selector
func TestAntiSpotWithOtherSelectors(t *testing.T) {
	placement := `
      nodeSelector:
        cloud.google.com/gke-spot: "false"
        cloud.google.com/gke-nodepool: shop
        kubernetes.io/arch: arm64
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
            - matchExpressions:
              - {key: kubernetes.io/os, operator: In, values: [linux]}
            - matchExpressions:
              - {key: cloud.google.com/gke-spot, operator: DoesNotExist}
              - {key: kubernetes.io/os, operator: In, values: [linux]}`
	pools := map[platform.Distribution]string{platform.EKS: "eks.amazonaws.com/nodegroup", platform.AKS: "kubernetes.azure.com/agentpool"}
	for _, to := range []platform.Distribution{platform.EKS, platform.AKS} {
		spec := podSpecOf(t, translated(t, []*unstructured.Unstructured{deployment(t, "orders", placement)}, platform.GKE, to), "orders")
		sel, _ := spec["nodeSelector"].(map[string]any)
		// checking if the pool and arch labels stay in the selector and the spot label went
		if len(sel) != 2 || sel[pools[to]] != "shop" || sel["kubernetes.io/arch"] != "arm64" {
			t.Errorf("%s: selector %v, want %s=shop and kubernetes.io/arch=arm64", to, sel, pools[to])
		}
		off := offSpotWant[to]
		want := [][]string{
			append([]string{"kubernetes.io/os In linux"}, off...),
			append(slices.Clone(off), "kubernetes.io/os In linux"),
		}
		// checking if each term keeps what it asked for and keeps the Pods off spot, once
		if got := requiredTerms(spec); !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("%s: required terms %v, want %v", to, got, want)
		}
		if tols, _ := spec["tolerations"].([]any); len(tols) != 0 {
			t.Errorf("%s: tolerations %v, want none", to, tols)
		}
	}
}

// check that a null or empty required term, which matches no node, is kept as it is beside an on-demand selector, never panics, and isnt widened to off-spot nodes
func TestAntiSpotEmptyTerms(t *testing.T) {
	for _, empty := range []string{"null", "{}"} {
		objs := []*unstructured.Unstructured{deployment(t, "orders", `
      nodeSelector:
        eks.amazonaws.com/capacityType: ON_DEMAND
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
            - `+empty+`
            - matchExpressions:
              - {key: disktype, operator: In, values: [ssd]}`)}
		spec := podSpecOf(t, translated(t, objs, platform.EKS, platform.GKE), "orders")
		terms, _, _ := unstructured.NestedSlice(spec, "affinity", "nodeAffinity", "requiredDuringSchedulingIgnoredDuringExecution", "nodeSelectorTerms")
		// checking if the empty term is kept and the other gets the off-spot expressions
		if len(terms) != 2 {
			t.Fatalf("%s: terms %v, want 2", empty, terms)
		}
		if tm, _ := terms[0].(map[string]any); len(tm) != 0 {
			t.Errorf("%s: first term %v, want it kept empty", empty, terms[0])
		}
		if got := requiredTerms(map[string]any{"affinity": spec["affinity"]})[1]; !slices.Equal(got, append([]string{"disktype In ssd"}, offSpotWant[platform.GKE]...)) {
			t.Errorf("%s: second term %v, want disktype and off spot", empty, got)
		}
	}
	// checking if a required affinity of only a null term doesnt panic and stays one that matches no node
	objs := []*unstructured.Unstructured{deployment(t, "orders", `
      nodeSelector:
        eks.amazonaws.com/capacityType: ON_DEMAND
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms: [null]`)}
	spec := podSpecOf(t, translated(t, objs, platform.EKS, platform.GKE), "orders")
	terms, _, _ := unstructured.NestedSlice(spec, "affinity", "nodeAffinity", "requiredDuringSchedulingIgnoredDuringExecution", "nodeSelectorTerms")
	if len(terms) != 1 || terms[0] != nil {
		t.Errorf("[null]: terms %v, want [null]", terms)
	}
}

// check that AKS's scalesetpriority DoesNotExist, or NotIn regular, says it also kept the Pods off node auto-provisioning's on-demand nodes, which carry scalesetpriority=regular
// and that the priority label, on every node, says nothing of the kind
func TestAntiSpotNAPScaleSetPriority(t *testing.T) {
	affinity := func(expr string) string {
		return `
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
            - matchExpressions:
              - ` + expr
	}
	for expr, want := range map[string]bool{
		`{key: kubernetes.azure.com/scalesetpriority, operator: DoesNotExist}`:                   true,
		`{key: kubernetes.azure.com/scalesetpriority, operator: NotIn, values: [spot, regular]}`: true,
		`{key: kubernetes.azure.com/scalesetpriority, operator: NotIn, values: [spot]}`:          false,
		`{key: kubernetes.azure.com/priority, operator: NotIn, values: [spot]}`:                  false,
	} {
		r, err := Translate([]*unstructured.Unstructured{deployment(t, "orders", affinity(expr))}, platform.AKS, platform.EKS, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		why := strings.Join(patchFor(r, "Deployment", "orders").Why, "\n")
		said := strings.Contains(why, "also kept them off the on-demand nodes AKS node auto-provisioning makes, which carry kubernetes.azure.com/scalesetpriority=regular")
		if said != want || !strings.Contains(why, "stays off spot") {
			t.Errorf("%s: why %q, want the node auto-provisioning line %v", expr, why, want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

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
}

// requiredTerms takes a Pod spec and gives back each required node affinity term's expressions as key operator values
func requiredTerms(spec map[string]any) [][]string {
	terms, _, _ := unstructured.NestedSlice(spec, "affinity", "nodeAffinity", "requiredDuringSchedulingIgnoredDuringExecution", "nodeSelectorTerms")
	var out [][]string
	for _, term := range terms {
		var exprs []string
		es, _ := term.(map[string]any)["matchExpressions"].([]any)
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
		{"affinity In false", platform.GKE, affinity(`{key: cloud.google.com/gke-preemptible, operator: In, values: ["false"]}`)},
		{"eks on-demand selector", platform.EKS, `
      nodeSelector:
        eks.amazonaws.com/capacityType: ON_DEMAND`},
	}
	for _, c := range cases {
		for _, to := range []platform.Distribution{platform.EKS, platform.AKS} {
			// eks to eks isnt a translation
			if c.from == to {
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests the target profile's map.nodePools, which renames the node pools Pod templates pin to the target's own pools

package translate

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// poolPinned is acme/shop's web Deployment pinned to AKS's userpool by its nodeSelector, and preferring the batch or spare pools by node affinity
const poolPinned = `apiVersion: apps/v1
kind: Deployment
metadata: {name: web, namespace: shop}
spec:
  template:
    spec:
      nodeSelector: {kubernetes.azure.com/agentpool: userpool}
      affinity:
        nodeAffinity:
          preferredDuringSchedulingIgnoredDuringExecution:
          - weight: 1
            preference:
              matchExpressions:
              - {key: kubernetes.azure.com/agentpool, operator: In, values: [batch, spare]}
      containers: [{name: web, image: nginx:1.27}]`

// check that an AKS pool pin on GKE names the pools map.nodePools gives, two source pools mapped to one become one value, and an entry matching nothing gets a note
func TestProfileNodePools(t *testing.T) {
	prof := profile(t, "target: {platform: gke}\nmap:\n  nodePools: {userpool: shop-pool, batch: batch-pool, spare: batch-pool, gone: x}\n")
	r, err := Translate([]*unstructured.Unstructured{u(t, poolPinned)}, platform.AKS, platform.GKE, load(t), nil, Source{Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "Deployment", "web")
	if p == nil {
		t.Fatal("no patch")
	}
	// checking the nodeSelector names the profile's pool under GKE's key
	sel := opAt(p, "/spec/template/spec/nodeSelector")
	if sel == nil || sel.Value.(map[string]any)["cloud.google.com/gke-nodepool"] != "shop-pool" {
		t.Errorf("nodeSelector op %+v", sel)
	}
	// checking the preference asks for batch-pool once
	aff := opAt(p, "/spec/template/spec/affinity/nodeAffinity")
	if aff == nil {
		t.Fatalf("no affinity op: %+v", p.Ops)
	}
	pref := aff.Value.(map[string]any)["preferredDuringSchedulingIgnoredDuringExecution"].([]any)
	expr := pref[0].(map[string]any)["preference"].(map[string]any)["matchExpressions"].([]any)[0].(map[string]any)
	if expr["key"] != "cloud.google.com/gke-nodepool" || !slices.Equal(asStrings(expr["values"]), []string{"batch-pool"}) {
		t.Errorf("preference %v", expr)
	}
	// checking the reason names the profile and not a pool to create
	if why := strings.Join(p.Why, " "); !strings.Contains(why, "map.nodePools") || strings.Contains(why, "create a GKE pool named userpool") {
		t.Errorf("why %q", why)
	}
	// checking the entry for a pool nothing pins is noted
	if !slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, "map.nodePools.gone matches no node pool") }) {
		t.Errorf("notes %v", r.Notes)
	}
}

// check that within one cloud the profile renames the target's own pool label's pools, and without a map entry a pin stays as it is
func TestProfileNodePoolsSameCloud(t *testing.T) {
	dep := strings.ReplaceAll(poolPinned, "kubernetes.azure.com/agentpool", "cloud.google.com/gke-nodepool")
	prof := profile(t, "target: {platform: gke}\nmap:\n  nodePools: {userpool: shop-pool}\n")
	r, err := Translate([]*unstructured.Unstructured{u(t, dep)}, platform.GKE, platform.GKE, load(t), nil, Source{Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "Deployment", "web")
	if p == nil {
		t.Fatal("no patch")
	}
	if sel := opAt(p, "/spec/template/spec/nodeSelector"); sel == nil || sel.Value.(map[string]any)["cloud.google.com/gke-nodepool"] != "shop-pool" {
		t.Errorf("nodeSelector op %+v", sel)
	}
	// checking the preference, whose pools the profile doesnt map, is left alone
	if opAt(p, "/spec/template/spec/affinity/nodeAffinity") != nil {
		t.Errorf("affinity changed: %+v", p.Ops)
	}
}

// asStrings takes a list of values from an object and gives back its strings
func asStrings(v any) []string {
	var out []string
	for _, s := range asSlice(v) {
		out = append(out, s.(string))
	}
	return out
}

// poolDeployment is acme/shop's web Deployment with the given Pod spec fields
func poolDeployment(spec string) string {
	return "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web, namespace: shop}\nspec:\n  template:\n    spec:\n      " + spec + "\n      containers: [{name: web, image: nginx:1.27}]"
}

// check that a Karpenter NodePool pin keeps its pool from AKS to EKS, since the NodePool keeps its name, with a note for the entry it would have used
func TestProfileNodePoolsKarpenter(t *testing.T) {
	pool := `apiVersion: karpenter.sh/v1
kind: NodePool
metadata: {name: default}
spec:
  template:
    spec:
      nodeClassRef: {group: karpenter.azure.com, kind: AKSNodeClass, name: default}
      requirements: [{key: kubernetes.io/arch, operator: In, values: [amd64]}]`
	prof := profile(t, "target: {platform: eks}\nmap:\n  nodePools: {default: shop-ng}\n")
	objs := []*unstructured.Unstructured{u(t, pool), u(t, poolDeployment("nodeSelector: {karpenter.sh/nodepool: default}"))}
	r, err := Translate(objs, platform.AKS, platform.EKS, load(t), nil, Source{Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	// checking the pin is as it was, so the Deployment gets no placement op
	if p := patchFor(r, "Deployment", "web"); p != nil && opAt(p, "/spec/template/spec/nodeSelector") != nil {
		t.Errorf("nodeSelector changed: %+v", p.Ops)
	}
	// checking the note says the entry isnt applied, and not that it matched nothing
	if !slices.ContainsFunc(r.Notes, func(n string) bool {
		return strings.Contains(n, "karpenter.sh/nodepool=default kept") && strings.Contains(n, "map.nodePools.default isn't applied")
	}) || slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, "matches no node pool") }) {
		t.Errorf("notes %v", r.Notes)
	}
}

// check the whole reason for an AKS pool pin on GKE, a pool to create only for In values the profile doesnt map, each once, and the operator shown when it isnt In
func TestProfileNodePoolsReasons(t *testing.T) {
	const mapped, unmapped = "  nodePools: {userpool: shop-pool}\n", ""
	from, to := "kubernetes.azure.com/agentpool", "cloud.google.com/gke-nodepool"
	cases := []struct{ name, nodePools, op, values, want string }{
		{"partly mapped", mapped, "In", "userpool, other", from + "=userpool,other becomes " + to + "=shop-pool,other, the target profile's map.nodePools: create a GKE pool named other"},
		{"partly mapped not in", mapped, "NotIn", "userpool, other", from + " NotIn userpool,other becomes " + to + " NotIn shop-pool,other, the target profile's map.nodePools"},
		{"map target listed", mapped, "In", "userpool, shop-pool, x", from + "=userpool,shop-pool,x becomes " + to + "=shop-pool,x, the target profile's map.nodePools: create a GKE pool named x"},
		{"repeated value", mapped, "In", "userpool, other, other", from + "=userpool,other,other becomes " + to + "=shop-pool,other, the target profile's map.nodePools: create a GKE pool named other"},
		{"unmapped one", unmapped, "In", "other", from + "=other becomes " + to + "=other: create a GKE pool named other"},
		{"unmapped two", unmapped, "In", "other, spare", from + "=other,spare becomes " + to + "=other,spare: create GKE pools named other,spare"},
		{"unmapped not in", unmapped, "NotIn", "other, spare", from + " NotIn other,spare becomes " + to + " NotIn other,spare"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			spec := "affinity: {nodeAffinity: {requiredDuringSchedulingIgnoredDuringExecution: {nodeSelectorTerms: [{matchExpressions: [{key: " + from + ", operator: " + c.op + ", values: [" + c.values + "]}]}]}}}"
			prof := profile(t, "target: {platform: gke}\n"+map[bool]string{true: "map:\n" + c.nodePools, false: ""}[c.nodePools != ""])
			r, err := Translate([]*unstructured.Unstructured{u(t, poolDeployment(spec))}, platform.AKS, platform.GKE, load(t), nil, Source{Profile: prof})
			if err != nil {
				t.Fatal(err)
			}
			p := patchFor(r, "Deployment", "web")
			if p == nil {
				t.Fatal("no patch")
			}
			// checking the pool label's reason is the whole of what's wanted
			want := "node pool label " + c.want
			if !slices.Contains(p.Why, want) {
				t.Errorf("why %q\nwant %q", p.Why, want)
			}
		})
	}
}

// check that within one cloud a toleration keyed by the pool label tolerates the renamed pool
func TestProfileNodePoolsToleration(t *testing.T) {
	spec := "nodeSelector: {cloud.google.com/gke-nodepool: userpool}\n      tolerations: [{key: cloud.google.com/gke-nodepool, operator: Equal, value: userpool, effect: NoSchedule}]"
	prof := profile(t, "target: {platform: gke}\nmap:\n  nodePools: {userpool: shop-pool}\n")
	r, err := Translate([]*unstructured.Unstructured{u(t, poolDeployment(spec))}, platform.GKE, platform.GKE, load(t), nil, Source{Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "Deployment", "web")
	if p == nil {
		t.Fatal("no patch")
	}
	tols := opAt(p, "/spec/template/spec/tolerations")
	if tols == nil || tols.Value.([]any)[0].(map[string]any)["value"] != "shop-pool" {
		t.Errorf("tolerations op %+v", tols)
	}
}

// check that a pin the target removes still uses its entry, so the note on entries that matched nothing doesnt fire
func TestProfileNodePoolsRemovedPin(t *testing.T) {
	cases := []struct {
		name string
		from platform.Distribution
		key  string
	}{
		{"autopilot own label", platform.GKE, "cloud.google.com/gke-nodepool"},
		{"another platform's label", platform.AKS, "kubernetes.azure.com/agentpool"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			prof := profile(t, "target: {platform: gke, variant: autopilot}\nmap:\n  nodePools: {userpool: shop-pool}\n")
			r, err := Translate([]*unstructured.Unstructured{u(t, poolDeployment("nodeSelector: {"+c.key+": userpool}"))}, c.from, platform.GKE, load(t), nil, Source{Profile: prof})
			if err != nil {
				t.Fatal(err)
			}
			if slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, "matches no node pool") }) {
				t.Errorf("notes %v", r.Notes)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

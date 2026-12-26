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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that Cilium policies with FQDN or L7 rules get a note on a translation to AKS, one each, and none elsewhere or once left out
func TestACNSRules(t *testing.T) {
	fqdn := u(t, `
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata: {name: allow-payments, namespace: shop}
spec:
  endpointSelector: {}
  egress:
  - toFQDNs: [{matchName: api.acme.example}]`)
	l7 := u(t, `
apiVersion: cilium.io/v2
kind: CiliumClusterwideNetworkPolicy
metadata: {name: api-get-only}
specs:
- endpointSelector: {}
  ingress:
  - toPorts:
    - ports: [{port: "80"}]
      rules: {http: [{method: GET}]}`)
	dns := u(t, `
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata: {name: dns-only, namespace: shop}
spec:
  endpointSelector: {}
  egress:
  - toPorts:
    - ports: [{port: "53", protocol: UDP}]
      rules: {dns: [{matchPattern: "*"}]}`)
	plain := u(t, `
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata: {name: allow-web, namespace: shop}
spec: {endpointSelector: {}, ingress: [{fromEndpoints: [{}]}]}`)
	objs := []*unstructured.Unstructured{fqdn, l7, dns, plain}
	acns := func(notes []string) []string {
		var out []string
		for _, n := range notes {
			if strings.Contains(n, "Advanced Container Networking Services") {
				out = append(out, n)
			}
		}
		return out
	}
	// translating from EKS with Cilium to AKS
	r, err := Translate(objs, platform.EKS, platform.AKS, load(t), nil, Source{NetworkPolicy: "Cilium"})
	if err != nil {
		t.Fatal(err)
	}
	got := acns(r.Notes)
	// checking if theres a note for the FQDN and DNS rules and one for the L7 rules, and the plain policy is in neither
	if len(got) != 2 || !strings.HasPrefix(got[0], "2 Cilium policies have FQDN or DNS rules (CiliumNetworkPolicy shop/allow-payments, CiliumNetworkPolicy shop/dns-only)") ||
		!strings.HasPrefix(got[1], "1 Cilium policy has L7 rules (CiliumClusterwideNetworkPolicy api-get-only)") || !strings.Contains(got[1], "--acns-advanced-networkpolicies L7") ||
		strings.Contains(strings.Join(got, " "), "allow-web") {
		t.Errorf("notes: %v", got)
	}
	// translating to GKE, where ACNS isnt a thing
	r, _ = Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{NetworkPolicy: "Cilium"})
	// checking if theres no ACNS note
	if got := acns(r.Notes); len(got) != 0 {
		t.Errorf("GKE: %v", got)
	}
	// translating to AKS with CiliumNetworkPolicy left out
	r, _ = Translate(objs, platform.EKS, platform.AKS, load(t), []Decision{{Feature: NetworkPolicyFeature + "/CiliumNetworkPolicy.cilium.io", Choose: LeaveOut}}, Source{NetworkPolicy: "Cilium"})
	// checking if only the cluster-wide policy, still kept, is noted
	if got := acns(r.Notes); len(got) != 1 || !strings.Contains(got[0], "api-get-only") {
		t.Errorf("left out: %v", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

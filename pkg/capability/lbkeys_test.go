// checks that every key a platform's load balancer registry names is in that platform's namespace alone, so the key tables decide who reads a key and a translation drops every other cloud's

package capability

import (
	"slices"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that each registry key, a prefix made a key, is owned by its platform and no other, and that no cloud owns Kubernetes' own source ranges
func TestRegistryKeysOwned(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, pl := range m.Platforms {
		for _, r := range pl.Translate.LoadBalancer.RegistryKeys() {
			k := r.Key
			if r.Prefix {
				k += "tcp-80"
			}
			n++
			if got := m.LoadBalancerKeyOwners(k); !slices.Equal(got, []platform.Distribution{pl.Distribution}) {
				t.Errorf("%s's registry names %s, which the key tables give to %v", pl.Distribution, k, got)
			}
		}
	}
	if n < 50 {
		t.Errorf("only %d registry keys", n)
	}
	if got := m.LoadBalancerKeyOwners("service.beta.kubernetes.io/load-balancer-source-ranges"); len(got) > 0 {
		t.Errorf("Kubernetes' own source ranges are owned by %v", got)
	}
}

// check that the keys a source ignored are another cloud's, the target's included, none on a source not known, and the source's own and shared ones are kept
func TestSourceIgnoredKeys(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	ann := map[string]string{
		"service.beta.kubernetes.io/aws-load-balancer-security-groups": "sg-open",
		"service.beta.kubernetes.io/azure-load-balancer-internal":      "true",
		"networking.gke.io/load-balancer-type":                         "Internal",
		"service.beta.kubernetes.io/load-balancer-source-ranges":       "10.0.0.0/8",
		"example.com/team": "shop",
	}
	want := map[platform.Distribution][]string{
		platform.AKS:     {"networking.gke.io/load-balancer-type", "service.beta.kubernetes.io/aws-load-balancer-security-groups"},
		platform.EKS:     {"networking.gke.io/load-balancer-type", "service.beta.kubernetes.io/azure-load-balancer-internal"},
		platform.GKE:     {"service.beta.kubernetes.io/aws-load-balancer-security-groups", "service.beta.kubernetes.io/azure-load-balancer-internal"},
		platform.Unknown: nil,
	}
	for from, w := range want {
		if got := m.SourceIgnoredKeys(ann, from); !slices.Equal(got, w) {
			t.Errorf("from %s: %v, want %v", from, got, w)
		}
	}
	// the exposure keys among them, the cloud whose class the Service names keeping its own
	if got := m.ForeignExposureKeys("networking.gke.io/l4-regional-internal", ann, platform.AKS); len(got) != 0 {
		t.Errorf("a GKE class keeps GKE's exposure key: %v", got)
	}
	if got := m.ForeignExposureKeys("", ann, platform.AKS); !slices.Equal(got, []string{"networking.gke.io/load-balancer-type"}) {
		t.Errorf("foreign exposure keys from AKS: %v", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

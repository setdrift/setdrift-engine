// checks that every load balancer and Ingress key in the catalog has an access effect, and that one without fails closed

package capability

import (
	"slices"
	"strings"
	"testing"
)

// check that each catalog key of every platform has exactly one effect listed, that a key with none reads as widening and that a map missing one fails to load
func TestEveryCatalogKeyHasAnEffect(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for i := range m.Platforms {
		pl := &m.Platforms[i]
		for _, k := range pl.CatalogKeys() {
			n++
			if _, ok := pl.Translate.AccessEffects.of(k); !ok {
				t.Errorf("%s: %s has no access effect", pl.Distribution, k)
			}
			for _, a := range append(slices.Clone(pl.Translate.LoadBalancer.Access), accessOf(pl)...) {
				if a.Key == k && pl.AccessEffect(k) == Neutral {
					t.Errorf("%s: access key %s is neutral", pl.Distribution, k)
				}
			}
		}
		if got := pl.AccessEffect("example.com/unknown"); got != Widens {
			t.Errorf("%s: an unlisted key reads %s, want widens", pl.Distribution, got)
		}
		// dropping one key's effect must fail the check
		e := pl.Translate.AccessEffects
		pl.Translate.AccessEffects.Neutral = slices.DeleteFunc(slices.Clone(e.Neutral), func(k string) bool { return k == e.Neutral[0] })
		if err := m.checkEffects(); err == nil || !strings.Contains(err.Error(), "has no access effect") {
			t.Errorf("%s: dropping %s's effect gave %v, want a missing effect", pl.Distribution, e.Neutral[0], err)
		}
		pl.Translate.AccessEffects = e
	}
	if n < 120 {
		t.Errorf("walked %d catalog keys, want every one of the three platforms'", n)
	}
	t.Logf("walked %d catalog keys", n)
	// the two keys the r5 review found carried with no decision widen
	for d, k := range map[string]string{"gke": "networking.gke.io/internal-load-balancer-allow-global-access", "eks": "service.beta.kubernetes.io/aws-load-balancer-inbound-sg-rules-on-private-link-traffic"} {
		for _, pl := range m.Platforms {
			if string(pl.Distribution) == d && pl.AccessEffect(k) != Widens {
				t.Errorf("%s: %s reads %s, want widens", d, k, pl.AccessEffect(k))
			}
		}
	}
}

// accessOf gives back every Ingress controller's access keys of a platform
func accessOf(pl *Platform) []AccessKey {
	var out []AccessKey
	for _, r := range pl.Translate.Ingress.Controllers {
		out = append(out, r.Access...)
	}
	return out
}

// check that every Ingress controller of every platform has a family, so an annotation of it SetDrift doesn't list is asked about, never carried
func TestEveryIngressControllerHasAFamily(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, pl := range m.Platforms {
		for _, r := range pl.Translate.Ingress.Controllers {
			n++
			if len(r.Family) == 0 {
				t.Errorf("%s: Ingress controller %q (%s) has no family", pl.Distribution, r.Controller, r.Reads)
			}
		}
	}
	if n < 6 {
		t.Errorf("only %d controllers", n)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests the kube-system ConfigMaps each platform keeps, which an export's ConfigMap of the same name would replace

package capability

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that coredns is EKS standard's and AKS's, neither Auto Mode's nor GKE's
// coredns-custom and kube-dns are yours, AKS reads coredns-custom, GKE Standard reads kube-dns and Autopilot ignores it
func TestConfigMapOwners(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	owners := func(name string) map[string]bool {
		got := map[string]bool{}
		for _, o := range m.ConfigMapOwners(name) {
			got[string(o.Platform.Distribution)+"/"+o.ConfigMap.Variant] = true
		}
		return got
	}
	if got := owners("coredns"); len(got) != 2 || !got["eks/standard"] || !got["aks/"] {
		t.Errorf("coredns: %v", got)
	}
	// checking coredns-custom is yours, one AKS only reads
	if got := owners("coredns-custom"); len(got) != 0 {
		t.Errorf("coredns-custom: %v", got)
	}
	if r := m.For(platform.AKS).ReadConfigMap("", "coredns-custom"); r == nil || !strings.Contains(r.Then, "rollout restart deployment coredns") {
		t.Errorf("AKS reads coredns-custom: %+v", r)
	}
	if m.For(platform.EKS).ReadConfigMap("standard", "coredns-custom") != nil {
		t.Error("EKS reads no coredns-custom")
	}
	// checking no platform keeps kube-dns, GKE Standard reads it and Autopilot ignores it
	if got := owners("kube-dns"); len(got) != 0 {
		t.Errorf("kube-dns: %v", got)
	}
	gke := m.For(platform.GKE)
	if r := gke.ReadConfigMap("standard", "kube-dns"); r == nil || r.Ignored || !strings.Contains(r.Why, "`stubDomains` and `upstreamNameservers`") ||
		!strings.HasPrefix(r.Then, "With kube-dns or Cloud DNS in cluster scope, check them") || !strings.Contains(r.Then, "forwarding zone") || !strings.Contains(r.Then, "one for each domain you relied on the upstream name servers for") || !strings.Contains(r.Then, "Don't use an outbound server policy") {
		t.Errorf("GKE Standard reads kube-dns: %+v", r)
	}
	if r := gke.ReadConfigMap("autopilot", "kube-dns"); r == nil || !r.Ignored || !strings.Contains(r.Then, "forwarding zone") || !strings.Contains(r.Then, "one for each domain you relied on the upstream name servers for") || !strings.Contains(r.Then, "Don't use an outbound server policy") || strings.Contains(r.Then, "merge") {
		t.Errorf("GKE Autopilot ignores kube-dns: %+v", r)
	}
	if m.For(platform.AKS).ReadConfigMap("", "kube-dns") != nil {
		t.Error("AKS reads no kube-dns")
	}
	// checking an empty kube-dns, as GKE makes it, gets no note, and one with a stub domain does
	r := gke.ReadConfigMap("standard", "kube-dns")
	if r.Applies(nil) || r.Applies(map[string]string{"stubDomains": " {} ", "upstreamNameservers": "[]"}) || r.Applies(map[string]string{"stubDomains": "null", "upstreamNameservers": "''"}) || !r.Applies(map[string]string{"stubDomains": `{"acme.example": ["10.0.0.2"]}`}) {
		t.Error("kube-dns keys")
	}
	// checking Autopilot is named as Google writes it, and Standard by its variant name
	if got := gke.ReadConfigMap("autopilot", "kube-dns").Owner(gke); got != "GKE Autopilot" {
		t.Errorf("Autopilot's owner: %s", got)
	}
	if got := r.Owner(gke); got != "GKE standard" {
		t.Errorf("Standard's owner: %s", got)
	}
	if !m.For(platform.AKS).ReadConfigMap("", "coredns-custom").Applies(nil) {
		t.Error("coredns-custom has no keys to check")
	}
	if got := owners("shop-config"); len(got) != 0 {
		t.Errorf("shop-config: %v", got)
	}
	// checking each variant keeps only its own
	eks := m.For(platform.EKS)
	if eks.OwnConfigMap("standard", "coredns") == nil || eks.OwnConfigMap("auto-mode", "coredns") != nil {
		t.Error("EKS variants")
	}
	if m.For(platform.GKE).OwnConfigMap("", "coredns") != nil {
		t.Error("GKE keeps no coredns")
	}
	// checking the platform's own label tells its ConfigMap from one someone wrote
	own := eks.OwnConfigMap("standard", "coredns")
	if !own.Marks(map[string]string{"eks.amazonaws.com/component": "coredns"}) || own.Marks(nil) {
		t.Error("EKS's label")
	}
	aks := m.For(platform.AKS).OwnConfigMap("", "coredns")
	if !aks.Marks(nil) || !strings.Contains(aks.Why, "puts its own back") {
		t.Errorf("AKS's coredns: %+v", aks)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

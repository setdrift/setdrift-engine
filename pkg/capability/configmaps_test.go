// tests the kube-system ConfigMaps each platform keeps, which an export's ConfigMap of the same name would replace

package capability

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that coredns is EKS standard's and AKS's, neither Auto Mode's nor GKE's, coredns-custom only one AKS reads, and kube-dns only one GKE reads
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
	if r := m.For(platform.AKS).ReadConfigMap("coredns-custom"); r == nil || !strings.Contains(r.Then, "rollout restart deployment coredns") {
		t.Errorf("AKS reads coredns-custom: %+v", r)
	}
	if m.For(platform.EKS).ReadConfigMap("coredns-custom") != nil {
		t.Error("EKS reads no coredns-custom")
	}
	// checking kube-dns is yours too, one GKE only reads
	if got := owners("kube-dns"); len(got) != 0 {
		t.Errorf("kube-dns: %v", got)
	}
	if r := m.For(platform.GKE).ReadConfigMap("kube-dns"); r == nil || !strings.Contains(r.Why, "`stubDomains` and `upstreamNameservers`") || !strings.Contains(r.Then, "VPC scope ignore") {
		t.Errorf("GKE reads kube-dns: %+v", r)
	}
	if m.For(platform.AKS).ReadConfigMap("kube-dns") != nil {
		t.Error("AKS reads no kube-dns")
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

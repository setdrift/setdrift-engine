// tests the kube-system ConfigMaps each platform keeps, which an export's ConfigMap of the same name would replace

package capability

import (
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that coredns is EKS standard's and AKS's, coredns-custom only AKS's, and neither Auto Mode's nor GKE's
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
	if got := owners("coredns-custom"); len(got) != 1 || !got["aks/"] {
		t.Errorf("coredns-custom: %v", got)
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
	if !m.For(platform.AKS).OwnConfigMap("", "coredns-custom").Marks(nil) {
		t.Error("an entry without a label marks any")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests the warning for a kube-system ConfigMap with the name of one the target platform keeps, like coredns

package translate

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
)

const (
	// userCoreDNS is a coredns ConfigMap someone wrote, like the one an EKS Auto Mode NodeClass's configMapRef names
	userCoreDNS = "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: coredns, namespace: kube-system}\ndata: {Corefile: \".:53 {\\n  forward . 10.0.0.2\\n}\\n\"}"
	// eksCoreDNS is EKS's own coredns ConfigMap, edited and so exported
	eksCoreDNS = "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: coredns, namespace: kube-system, labels: {eks.amazonaws.com/component: coredns}}\ndata: {Corefile: \".:53 {\\n  forward . /etc/resolv.conf\\n}\\n\"}"
	// userCoreDNSCustom is a coredns-custom ConfigMap someone wrote on another platform
	userCoreDNSCustom = "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: coredns-custom, namespace: kube-system}\ndata: {acme.server: \"acme.example:53 {\\n  forward . 10.0.0.2\\n}\\n\"}"
	// shopCoreDNS is a ConfigMap named coredns outside kube-system, which no platform keeps
	shopCoreDNS = "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: coredns, namespace: shop}\ndata: {Corefile: \".:53 {}\"}"
)

// lostFor gives back the RESTORE.md row about an object, nil when theres none
func lostFor(r *Result, what string) *Lost {
	for i := range r.Lost {
		if r.Lost[i].What == what {
			return &r.Lost[i]
		}
	}
	return nil
}

// check that an Auto Mode export's own coredns is flagged on EKS standard, in README.md's notes and RESTORE.md's table, and still comes over
func TestCoreDNSAutoModeToStandard(t *testing.T) {
	prof := profile(t, "target:\n  platform: eks\n  variant: standard\n")
	r := translateObjs(t, platform.EKS, platform.EKS, nil, Source{Profile: prof}, userCoreDNS, shopCoreDNS)
	l := lostFor(r, "ConfigMap kube-system/coredns")
	if l == nil || !strings.Contains(l.Why, "can break cluster DNS") || !strings.Contains(l.ToDo, "`corefile` configuration value") {
		t.Fatalf("RESTORE.md row: %+v", r.Lost)
	}
	if !strings.Contains(notes(r), "ConfigMap kube-system/coredns comes over as it is and has the name of a ConfigMap EKS standard keeps") {
		t.Errorf("README note:\n%s", notes(r))
	}
	if doc := restore(r, RestoreInfo{}); !strings.Contains(doc, "| **ConfigMap kube-system/coredns** |") {
		t.Errorf("RESTORE.md:\n%s", doc)
	}
	// checking its not left out, the warning is all
	if p := patchFor(r, "ConfigMap", "coredns"); p != nil && p.Delete {
		t.Error("coredns left out")
	}
	if len(r.Lost) != 1 {
		t.Errorf("shop/coredns flagged: %+v", r.Lost)
	}
}

// check that EKS's own coredns, carried to another EKS standard cluster, isn't flagged, and Auto Mode keeps no coredns to replace
func TestCoreDNSSameOwner(t *testing.T) {
	prof := profile(t, "target:\n  platform: eks\n  variant: standard\n")
	if r := translateObjs(t, platform.EKS, platform.EKS, nil, Source{Profile: prof}, eksCoreDNS); len(r.Lost) != 0 {
		t.Errorf("EKS's own: %+v", r.Lost)
	}
	auto := profile(t, "target:\n  platform: eks\n  variant: auto-mode\n")
	if r := translateObjs(t, platform.EKS, platform.EKS, nil, Source{Profile: auto}, userCoreDNS); len(r.Lost) != 0 {
		t.Errorf("Auto Mode: %+v", r.Lost)
	}
	// checking GKE keeps no coredns, and EKS no coredns-custom
	if r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{}, eksCoreDNS); len(r.Lost) != 0 {
		t.Errorf("GKE: %+v", r.Lost)
	}
	if r := translateObjs(t, platform.AKS, platform.EKS, nil, Source{}, userCoreDNSCustom); len(r.Lost) != 0 {
		t.Errorf("coredns-custom on EKS: %+v", r.Lost)
	}
}

// check that EKS's coredns and a coredns-custom someone wrote are both flagged on AKS, which keeps both
func TestCoreDNSToAKS(t *testing.T) {
	r := translateObjs(t, platform.EKS, platform.AKS, nil, Source{}, eksCoreDNS, userCoreDNSCustom)
	if l := lostFor(r, "ConfigMap kube-system/coredns"); l == nil || !strings.Contains(l.ToDo, "`coredns-custom`") {
		t.Errorf("coredns: %+v", r.Lost)
	}
	if l := lostFor(r, "ConfigMap kube-system/coredns-custom"); l == nil || !strings.Contains(l.Why, "can break cluster DNS") {
		t.Errorf("coredns-custom: %+v", r.Lost)
	}
	// checking AKS's own coredns-custom, carried to another AKS cluster, isn't flagged
	prof := profile(t, "target:\n  platform: aks\n  region: westus3\n")
	if r := translateObjs(t, platform.AKS, platform.AKS, nil, Source{Profile: prof}, userCoreDNSCustom); len(r.Lost) != 0 {
		t.Errorf("AKS's own: %+v", r.Lost)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

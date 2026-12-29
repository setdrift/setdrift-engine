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
	// userKubeDNS is a kube-dns ConfigMap someone wrote on another platform, with a stub domain for acme.example
	userKubeDNS = "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: kube-dns, namespace: kube-system}\ndata: {stubDomains: '{\"acme.example\": [\"10.0.0.2\"]}'}"
	// emptyKubeDNS is a kube-dns ConfigMap with nothing set, like the empty one GKE makes
	emptyKubeDNS = "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: kube-dns, namespace: kube-system}\ndata: {}"
	// shopCoreDNS is a ConfigMap named coredns outside kube-system, which no platform keeps
	shopCoreDNS = "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: coredns, namespace: shop}\ndata: {Corefile: \".:53 {}\"}"
)

// warningFor gives back the RESTORE.md warning about an object, nil when theres none
func warningFor(r *Result, what string) *Lost {
	for i := range r.Warnings {
		if r.Warnings[i].What == what {
			return &r.Warnings[i]
		}
	}
	return nil
}

// check that an Auto Mode export's own coredns is flagged on EKS standard, in README.md's notes and RESTORE.md's table, and still comes over
func TestCoreDNSAutoModeToStandard(t *testing.T) {
	prof := profile(t, "target:\n  platform: eks\n  variant: standard\n")
	r := translateObjs(t, platform.EKS, platform.EKS, nil, Source{Profile: prof}, userCoreDNS, shopCoreDNS)
	l := warningFor(r, "ConfigMap kube-system/coredns")
	if l == nil || !strings.Contains(l.Why, "can break cluster DNS") || !strings.Contains(l.ToDo, "`corefile` configuration value") ||
		!strings.Contains(l.ToDo, "Take `configmap/coredns.yaml` out of `namespaces/kube-system/kustomization.yaml`, which this overlay lists as `../../namespaces/kube-system`") {
		t.Fatalf("RESTORE.md row: %+v", r.Warnings)
	}
	// checking it isnt listed as something that doesnt come over
	if len(r.Lost) != 0 {
		t.Errorf("listed as lost: %+v", r.Lost)
	}
	if !strings.Contains(notes(r), "ConfigMap kube-system/coredns comes over as it is, and EKS standard keeps a ConfigMap of this name") {
		t.Errorf("README note:\n%s", notes(r))
	}
	doc := restore(r, RestoreInfo{})
	// checking the row is in its own section, not the table of what doesnt come over
	before, after, _ := strings.Cut(doc, "## Comes over, but change it first")
	if !strings.Contains(after, "| **ConfigMap kube-system/coredns** |") || strings.Contains(before, "kube-system/coredns") {
		t.Errorf("RESTORE.md:\n%s", doc)
	}
	// checking its not left out, the warning is all
	if p := patchFor(r, "ConfigMap", "coredns"); p != nil && p.Delete {
		t.Error("coredns left out")
	}
	if len(r.Warnings) != 1 {
		t.Errorf("shop/coredns flagged: %+v", r.Warnings)
	}
}

// check that EKS's own coredns, carried to another EKS standard cluster, isn't flagged, and Auto Mode keeps no coredns to replace
func TestCoreDNSSameOwner(t *testing.T) {
	prof := profile(t, "target:\n  platform: eks\n  variant: standard\n")
	if r := translateObjs(t, platform.EKS, platform.EKS, nil, Source{Profile: prof}, eksCoreDNS); len(r.Warnings) != 0 {
		t.Errorf("EKS's own: %+v", r.Warnings)
	}
	auto := profile(t, "target:\n  platform: eks\n  variant: auto-mode\n")
	if r := translateObjs(t, platform.EKS, platform.EKS, nil, Source{Profile: auto}, userCoreDNS); len(r.Warnings) != 0 {
		t.Errorf("Auto Mode: %+v", r.Warnings)
	}
	// checking GKE keeps no coredns, and EKS no coredns-custom
	if r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{}, eksCoreDNS); len(r.Warnings) != 0 {
		t.Errorf("GKE: %+v", r.Warnings)
	}
	if r := translateObjs(t, platform.AKS, platform.EKS, nil, Source{}, userCoreDNSCustom); len(r.Warnings) != 0 {
		t.Errorf("coredns-custom on EKS: %+v", r.Warnings)
	}
}

// check that EKS's coredns is flagged on AKS, which puts its own back, and a coredns-custom someone wrote gets a note to merge it, not a warning it breaks
func TestCoreDNSToAKS(t *testing.T) {
	r := translateObjs(t, platform.EKS, platform.AKS, nil, Source{}, eksCoreDNS, userCoreDNSCustom)
	if l := warningFor(r, "ConfigMap kube-system/coredns"); l == nil || !strings.Contains(l.ToDo, "`coredns-custom`") || !strings.Contains(l.Why, "AKS puts its own back") || strings.Contains(l.Why, "replaces") {
		t.Errorf("coredns: %+v", r.Warnings)
	}
	l := warningFor(r, "ConfigMap kube-system/coredns-custom")
	if l == nil || !strings.Contains(l.Why, "AKS's CoreDNS imports its `.server` and `.override` entries") || strings.Contains(l.Why, "take effect") ||
		!strings.Contains(l.ToDo, "kubectl -n kube-system rollout restart deployment coredns") || strings.Contains(l.Why+l.ToDo, "break") || strings.Contains(l.ToDo, "out of") {
		t.Errorf("coredns-custom: %+v", r.Warnings)
	}
	// checking AKS's own coredns-custom, carried to another AKS cluster, isn't flagged
	prof := profile(t, "target:\n  platform: aks\n  region: westus3\n")
	if r := translateObjs(t, platform.AKS, platform.AKS, nil, Source{Profile: prof}, userCoreDNSCustom); len(r.Warnings) != 0 {
		t.Errorf("AKS's own: %+v", r.Warnings)
	}
}

// check that a kube-dns from kind gets a note to merge it on GKE Standard, not a warning it breaks, and one from GKE gets none
func TestKubeDNSToGKE(t *testing.T) {
	r := translateObjs(t, platform.Kind, platform.GKE, nil, Source{}, userKubeDNS)
	l := warningFor(r, "ConfigMap kube-system/kube-dns")
	if l == nil || !strings.Contains(l.Why, "GKE's kube-dns reads its `stubDomains` and `upstreamNameservers`") ||
		!strings.HasPrefix(l.ToDo, "With kube-dns or Cloud DNS in cluster scope, check them and merge them with the new cluster's own") || !strings.Contains(l.ToDo, "forwarding zone") ||
		strings.Contains(l.Why+l.ToDo, "break") || strings.Contains(l.ToDo, "out of") {
		t.Errorf("kube-dns: %+v", r.Warnings)
	}
	if !strings.Contains(notes(r), "ConfigMap kube-system/kube-dns comes over as it is. GKE's kube-dns reads") {
		t.Errorf("README note:\n%s", notes(r))
	}
	// checking GKE's own kube-dns, carried to another GKE Standard cluster, isn't flagged, and AKS reads no kube-dns
	prof := profile(t, "target:\n  platform: gke\n  region: us-central1\n")
	if r := translateObjs(t, platform.GKE, platform.GKE, nil, Source{Profile: prof}, userKubeDNS); len(r.Warnings) != 0 {
		t.Errorf("GKE's own: %+v", r.Warnings)
	}
	if r := translateObjs(t, platform.Kind, platform.AKS, nil, Source{}, userKubeDNS); len(r.Warnings) != 0 {
		t.Errorf("kube-dns on AKS: %+v", r.Warnings)
	}
	// checking a kube-dns with nothing set gets no note
	if r := translateObjs(t, platform.Kind, platform.GKE, nil, Source{}, emptyKubeDNS); len(r.Warnings) != 0 {
		t.Errorf("empty kube-dns: %+v", r.Warnings)
	}
}

// check that a kube-dns going onto GKE Autopilot, from kind or from GKE Standard, says Autopilot ignores it and to add forwarding zones, not to merge it
func TestKubeDNSToAutopilot(t *testing.T) {
	prof := profile(t, "target:\n  platform: gke\n  variant: autopilot\n")
	for _, from := range []platform.Distribution{platform.Kind, platform.GKE} {
		r := translateObjs(t, from, platform.GKE, nil, Source{Profile: prof}, userKubeDNS)
		l := warningFor(r, "ConfigMap kube-system/kube-dns")
		if l == nil || !strings.Contains(l.Why, "Autopilot doesn't use kube-dns") || !strings.Contains(l.ToDo, "Cloud DNS forwarding zone for each stub domain") ||
			strings.Contains(l.ToDo, "merge") {
			t.Errorf("from %s: %+v", from, r.Warnings)
		}
	}
	if r := translateObjs(t, platform.Kind, platform.GKE, nil, Source{Profile: prof}, emptyKubeDNS); len(r.Warnings) != 0 {
		t.Errorf("empty kube-dns: %+v", r.Warnings)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

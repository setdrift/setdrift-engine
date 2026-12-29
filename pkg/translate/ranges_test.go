// tests the target's ranges, keep or assign, checked against the target's limits, and the addresses written out in the source's

package translate

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// gkeRanges are a GKE cluster's: a /14 for pods, a Service range outside the private ranges like GKE's own, and the nodes' subnet
var gkeRanges = Ranges{Pods: []string{"10.8.0.0/14"}, Services: []string{"100.64.0.0/20"}, Nodes: []string{"10.128.0.0/20"}}

// check that match keeps the ranges by default, as a decision, and a range the target can't have is left for it to assign, said in a note
func TestRangesKept(t *testing.T) {
	r := translateObjs(t, platform.GKE, platform.AKS, nil, Source{Ranges: gkeRanges})
	d := decisionFor(r, RangesFeature)
	if d == nil || d.Default != targetprofile.KeepRanges || r.Ranges.Pods != "10.8.0.0/14" || r.Ranges.Services != "100.64.0.0/20" {
		t.Fatalf("%+v %+v", r.Ranges, r.Decisions)
	}
	// checking if EKS, whose pods take VPC addresses and whose Service range must be private, keeps neither, saying why
	r = translateObjs(t, platform.GKE, platform.EKS, nil, Source{Ranges: gkeRanges})
	if r.Ranges.Pods != "" || r.Ranges.Services != "" || !strings.Contains(notes(r), "take addresses from the node network") || !strings.Contains(notes(r), "isn't inside 10.0.0.0/8") {
		t.Errorf("%+v\n%s", r.Ranges, notes(r))
	}
	// checking if an export with no ranges gets no decision
	if r := translateObjs(t, platform.GKE, platform.AKS, nil, Source{}); r.Ranges != nil || decisionFor(r, RangesFeature) != nil {
		t.Errorf("no ranges: %+v", r.Ranges)
	}
}

// autoModeRanges are what a namespace export of an EKS Auto Mode cluster knew before it read ServiceCIDRs: the nodes addresses only
var autoModeRanges = Ranges{Nodes: []string{"10.0.1.10/32", "10.0.2.20/32"}}

// check that ranges the export didnt find are said to be not found, not none, so they dont read as a cluster with no pods or Services
func TestRangesNotFound(t *testing.T) {
	// checking that EKS, whose pods take addresses from the node network, says so, and that its Service range wasnt found
	r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{Ranges: autoModeRanges})
	d := decisionFor(r, RangesFeature)
	if d == nil || !strings.HasPrefix(d.What, "The source's pods take addresses from the node network, and its Service range wasn't found.") || strings.Contains(d.What, "none") {
		t.Fatalf("%+v", d)
	}
	md := readme(r)
	if !strings.Contains(md, "The source's pods take addresses from the node network, and its Service range wasn't found. Its nodes are in 10.0.1.10/32, 10.0.2.20/32. The choice is **keep**.") || strings.Contains(md, "none (from") {
		t.Errorf("README:\n%s", md)
	}
	// checking that a Service range read from the ServiceCIDRs is named
	r = translateObjs(t, platform.EKS, platform.GKE, nil, Source{Ranges: Ranges{Services: []string{"172.20.0.0/16"}, Nodes: autoModeRanges.Nodes}})
	if d := decisionFor(r, RangesFeature); d == nil || !strings.HasPrefix(d.What, "The source's pods take addresses from the node network, and its Service range is 172.20.0.0/16.") {
		t.Errorf("%+v", d)
	}
	// checking that a source whose pods have a range of their own says neither was found
	r = translateObjs(t, platform.GKE, platform.AKS, nil, Source{Ranges: Ranges{Nodes: gkeRanges.Nodes}})
	if d := decisionFor(r, RangesFeature); d == nil || !strings.HasPrefix(d.What, "The source's pod and Service ranges weren't found.") {
		t.Errorf("%+v", d)
	}
}

// check that each combination of known and missing ranges reads as a sentence
func TestDescribeRanges(t *testing.T) {
	for _, c := range []struct {
		src       Ranges
		fromNodes bool
		want      string
	}{
		{gkeRanges, false, "The source's ranges are pods 10.8.0.0/14 and Services 100.64.0.0/20."},
		{Ranges{Pods: gkeRanges.Pods}, false, "The source's pod range is 10.8.0.0/14, and its Service range wasn't found."},
		{Ranges{Services: gkeRanges.Services}, false, "The source's Service range is 100.64.0.0/20, and its pod range wasn't found."},
		{Ranges{Services: gkeRanges.Services}, true, "The source's pods take addresses from the node network, and its Service range is 100.64.0.0/20."},
		{Ranges{}, true, "The source's pods take addresses from the node network, and its Service range wasn't found."},
		{Ranges{}, false, "The source's pod and Service ranges weren't found."},
	} {
		if got := describeRanges(c.src, c.fromNodes); got != c.want {
			t.Errorf("%+v %v:\n got %s\nwant %s", c.src, c.fromNodes, got, c.want)
		}
	}
}

// check that target-defaults assigns by default, and the profile's answer, and a range of its own, come first
func TestRangesChoice(t *testing.T) {
	r := translateObjs(t, platform.GKE, platform.AKS, nil, Source{Ranges: gkeRanges, Mode: ModeTargetDefaults})
	if r.Ranges.Choice != targetprofile.AssignRanges || r.Ranges.Pods != "" {
		t.Errorf("target-defaults %+v", r.Ranges)
	}
	prof := &targetprofile.Profile{Target: targetprofile.Target{Platform: "aks", Network: &targetprofile.Network{Ranges: targetprofile.AssignRanges, Services: "10.50.0.0/16"}}}
	r = translateObjs(t, platform.GKE, platform.AKS, nil, Source{Ranges: gkeRanges, Profile: prof})
	if decisionFor(r, RangesFeature) != nil || r.Ranges.Pods != "" || r.Ranges.Services != "10.50.0.0/16" {
		t.Errorf("profile %+v %+v", r.Ranges, r.Decisions)
	}
}

// check that the addresses an export names inside the source's ranges are found, in NetworkPolicies, Services and ConfigMaps, and others aren't
func TestWrittenAddresses(t *testing.T) {
	pol := "apiVersion: networking.k8s.io/v1\nkind: NetworkPolicy\nmetadata: {name: db, namespace: shop}\nspec: {podSelector: {}, ingress: [{from: [{ipBlock: {cidr: 10.8.0.0/14, except: [192.168.1.0/24]}}]}]}"
	svc := "apiVersion: v1\nkind: Service\nmetadata: {name: web, namespace: shop}\nspec: {type: LoadBalancer, loadBalancerSourceRanges: [10.128.0.0/24]}"
	cm := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop}\ndata: {db: \"host=100.64.3.7 port=5432\", other: \"192.168.9.9\"}"
	r := translateObjs(t, platform.GKE, platform.AKS, nil, Source{Ranges: gkeRanges, Profile: &targetprofile.Profile{Target: targetprofile.Target{Platform: "aks", Network: &targetprofile.Network{Ranges: targetprofile.AssignRanges}}}}, pol, svc, cm)
	got := map[string]string{}
	for _, w := range r.Ranges.Written {
		got[w.Object+" "+w.Field] = w.Address + " " + w.Range
	}
	want := map[string]string{
		"NetworkPolicy shop/db spec.ingress[0].from[0].ipBlock.cidr": "10.8.0.0/14 pod",
		"Service shop/web spec.loadBalancerSourceRanges[0]":          "10.128.0.0/24 node",
		"ConfigMap shop/app data.db":                                 "100.64.3.7 Service",
	}
	if len(got) != len(want) {
		t.Errorf("got %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %q, want %q", k, got[k], v)
		}
	}
	if !strings.Contains(notes(r), "will differ") {
		t.Errorf("no note:\n%s", notes(r))
	}
}

// check that the AKS create command writes the plan's ranges, and none where the target assigns them
func TestCreateStepRanges(t *testing.T) {
	ri := RestoreInfo{Shape: Shape{Nodes: 2, PodCIDRs: []string{"10.8.0.0/14"}, ServiceCIDRs: []string{"10.12.0.0/20"}}}
	var b strings.Builder
	r := &Result{From: platform.GKE, To: platform.AKS, Ranges: &RangePlan{Choice: targetprofile.AssignRanges}}
	createStep(&b, r, ri)
	if strings.Contains(b.String(), "--pod-cidr") || strings.Contains(b.String(), "--service-cidr") {
		t.Errorf("assign wrote ranges:\n%s", b.String())
	}
	b.Reset()
	r.Ranges = &RangePlan{Choice: targetprofile.KeepRanges, Pods: "10.8.0.0/14", Services: "10.12.0.0/20"}
	createStep(&b, r, ri)
	if !strings.Contains(b.String(), "--pod-cidr 10.8.0.0/14") || !strings.Contains(b.String(), "--service-cidr 10.12.0.0/20") {
		t.Errorf("keep:\n%s", b.String())
	}
}

// check that the README's defaults name the target's own: GKE's default class and the ranges it chooses, and Autopilot enforcing NetworkPolicies
func TestDefaultsSection(t *testing.T) {
	r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{})
	var b strings.Builder
	defaultsSection(&b, r)
	for _, want := range []string{"## Defaults you inherit", "| Default StorageClass | `standard-rwo`, general-ssd |", "| NetworkPolicy enforcement | off until you", "| Pod range | a /14 GKE chooses |"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("lacks %q:\n%s", want, b.String())
		}
	}
	// AKS marks the class named default, the same disks as managed-csi, the class a translation writes
	r = translateObjs(t, platform.EKS, platform.AKS, nil, Source{})
	b.Reset()
	defaultsSection(&b, r)
	if !strings.Contains(b.String(), "| Default StorageClass | `default`, general-ssd, the same disks as `managed-csi` |") {
		t.Errorf("aks:\n%s", b.String())
	}
	prof := &targetprofile.Profile{Target: targetprofile.Target{Platform: "gke", Variant: "autopilot"}}
	r = translateObjs(t, platform.EKS, platform.GKE, nil, Source{Profile: prof})
	b.Reset()
	defaultsSection(&b, r)
	if !strings.Contains(b.String(), "| NetworkPolicy enforcement | on |") {
		t.Errorf("autopilot:\n%s", b.String())
	}
}

// check that only an address or range inside the source's ranges is listed, not one broader than them like an allow-all 0.0.0.0/0, and a null rule doesn't panic
func TestWrittenAddressesInsideOnly(t *testing.T) {
	src := Ranges{Pods: []string{"10.244.0.0/16"}}
	for _, c := range []struct {
		name, pol string
		want      []string
	}{
		{"allow-all", "{podSelector: {}, egress: [{to: [{ipBlock: {cidr: 0.0.0.0/0, except: [169.254.169.254/32]}}]}]}", nil},
		{"broader", "{podSelector: {}, egress: [{to: [{ipBlock: {cidr: 10.0.0.0/8}}]}]}", nil},
		{"inside", "{podSelector: {}, egress: [{to: [{ipBlock: {cidr: 10.244.1.0/24, except: [10.244.1.7/32]}}]}]}", []string{"10.244.1.0/24", "10.244.1.7/32"}},
		{"same", "{podSelector: {}, ingress: [{from: [{ipBlock: {cidr: 10.244.0.0/16}}]}]}", []string{"10.244.0.0/16"}},
		{"null rule", "{podSelector: {}, ingress: [null], egress: [null]}", nil},
	} {
		o := &unstructured.Unstructured{}
		if err := yaml.Unmarshal([]byte("apiVersion: networking.k8s.io/v1\nkind: NetworkPolicy\nmetadata: {name: web, namespace: shop}\nspec: "+c.pol), &o.Object); err != nil {
			t.Fatal(err)
		}
		var got []string
		// invoking writtenAddresses, its defined in ranges.go
		for _, w := range writtenAddresses([]*unstructured.Unstructured{o}, src) {
			got = append(got, w.Address)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

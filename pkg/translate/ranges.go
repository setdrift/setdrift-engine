// decides the target's pod and Service ranges, keep the source's or let the target assign its own, checked against the target's limits,
// and finds the addresses written out in the export inside the source's ranges, which change when the ranges do

package translate

import (
	"fmt"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// RangesFeature is the decision on the target's pod and Service ranges
const RangesFeature = "network/ranges"

// Ranges are a cluster's address ranges, its pods', Services' and nodes'
type Ranges struct {
	Pods, Services, Nodes []string
}

// any tells if any range is known
func (r Ranges) any() bool { return len(r.Pods)+len(r.Services)+len(r.Nodes) > 0 }

// RangePlan is what the translation decided for the target's ranges, and the addresses written out in the source's
type RangePlan struct {
	// Choice is keep or assign, Source the source's ranges
	Choice string
	Source Ranges
	// Pods and Services are the ranges the target is created with, empty when the target assigns its own
	Pods, Services string
	// Written are the addresses the export names inside the source's ranges
	Written []Written
}

// Written is an address an object names inside one of the source's ranges
type Written struct {
	// Object is the object, Field where it names the address, Address the address or range, Range which of the source's ranges, pod, Service or node
	Object, Field, Address, Range string
}

// ipv4 finds an IPv4 address, with a prefix length or not, in free text like a ConfigMap's
var ipv4 = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}(?:/\d{1,2})?\b`)

// networkRanges takes the export's objects and the source's ranges, and records the plan for the target's, nil when the export knows none
func (t *translator) networkRanges(objs []*unstructured.Unstructured, src Ranges) {
	if !src.any() {
		return
	}
	plan := &RangePlan{Source: src}
	t.r.Ranges = plan
	var n *targetprofile.Network
	if t.profile != nil {
		n = t.profile.Target.Network
	}
	plan.Choice = t.rangesChoice(n, src)
	lim := t.tgt.Translate.Network
	// checking if the ranges are kept, if so each is checked against the target's limits, one the target can't have is left for it to assign
	if plan.Choice == targetprofile.KeepRanges {
		if p, err := firstPrefix(src.Pods); err == nil {
			switch err := lim.Pods.Check(p); {
			case lim.PodsFromNodes:
				t.r.Notes = append(t.r.Notes, fmt.Sprintf("the source's pod range %s can't be kept: %s pods take addresses from the node network, so pod addresses will change", p, t.tgt.Name))
			case err != nil:
				t.r.Notes = append(t.r.Notes, fmt.Sprintf("the source's pod range can't be kept: %s, on %s. %s assigns its own", redact.Scrub(err), t.tgt.Name, t.tgt.Name))
			default:
				plan.Pods = p
			}
		}
		if s, err := firstPrefix(src.Services); err == nil {
			if err := lim.Services.Check(s); err != nil {
				t.r.Notes = append(t.r.Notes, fmt.Sprintf("the source's Service range can't be kept: %s, on %s. %s assigns its own", redact.Scrub(err), t.tgt.Name, t.tgt.Name))
			} else {
				plan.Services = s
			}
		}
	}
	// a range of the profile's own comes before keep or assign, its checked on load
	if n != nil && n.Pods != "" {
		plan.Pods = n.Pods
	}
	if n != nil && n.Services != "" {
		plan.Services = n.Services
	}
	// invoking writtenAddresses for the addresses the export names inside the source's ranges, its defined below
	plan.Written = writtenAddresses(objs, src)
	if len(plan.Written) > 0 {
		changing := plan.Pods == "" || plan.Services == ""
		what := "the ranges are kept, so check each still means the same thing on the target"
		if changing {
			what = "the target's addresses will differ, so change them once it exists: setdrift verify shows its ranges"
		}
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s the export names inside the source's ranges, listed in the README: %s", text.Plural(len(plan.Written), "address", "addresses"), what))
	}
}

// rangesChoice takes the profile's network part and the source's ranges, and gives back keep or assign, the profile's, else decided
// the decision defaults to keep, what every translation before v0.5.0 did, or assign under target-defaults
func (t *translator) rangesChoice(n *targetprofile.Network, src Ranges) string {
	if n != nil && n.Ranges != "" {
		return n.Ranges
	}
	def := targetprofile.KeepRanges
	if t.mode == ModeTargetDefaults {
		def = targetprofile.AssignRanges
	}
	what := fmt.Sprintf("%s keep creates %s with the same ranges where it can have them, so addresses written out in config stay right; assign lets %s choose its own. Set target.network in the target profile to answer for every translation",
		describeRanges(src, t.sourcePodsFromNodes()), t.tgt.Name, t.tgt.Name)
	if c := t.decide(Decision{Feature: RangesFeature, What: what, Options: []string{targetprofile.KeepRanges, targetprofile.AssignRanges}, Default: def, Basis: Fingerprint([]any{src.Pods, src.Services})}); c != "" {
		return c
	}
	return def
}

// sourcePodsFromNodes tells if the source platform's pods take addresses from the node network, like the AWS VPC CNI, so it has no pod range to find
func (t *translator) sourcePodsFromNodes() bool {
	src := t.m.For(t.from)
	return src != nil && src.Translate.Network.PodsFromNodes
}

// describeRanges takes the source's ranges and whether its pods take addresses from the node network, and says what they are in a sentence
// a range the export didnt find is said to be not found, so it doesnt read as a cluster with no pods or Services
// an export of some namespaces reads neither the cluster-scoped ServiceCIDRs nor kube-system's settings, so it often finds none
func describeRanges(src Ranges, podsFromNodes bool) string {
	pods, svcs := strings.Join(src.Pods, ", "), strings.Join(src.Services, ", ")
	switch {
	case pods != "" && svcs != "":
		return fmt.Sprintf("The source's ranges are pods %s and Services %s.", pods, svcs)
	case pods != "":
		return fmt.Sprintf("The source's pod range is %s, and its Service range wasn't found.", pods)
	case podsFromNodes && svcs != "":
		return fmt.Sprintf("The source's pods take addresses from the node network, and its Service range is %s.", svcs)
	case podsFromNodes:
		return "The source's pods take addresses from the node network, and its Service range wasn't found."
	case svcs != "":
		return fmt.Sprintf("The source's Service range is %s, and its pod range wasn't found.", svcs)
	}
	return "The source's pod and Service ranges weren't found."
}

// writtenAddresses takes the export's objects and the source's ranges, and gives back each address an object names inside one
// it reads NetworkPolicies' ipBlocks, Services' source ranges and external addresses, and ConfigMaps' values
func writtenAddresses(objs []*unstructured.Unstructured, src Ranges) []Written {
	// invoking sourceRanges to parse the source's ranges once, it's defined below
	ranges := sourceRanges(src)
	var out []Written
	for _, o := range objs {
		add := func(field, addr string) {
			// invoking rangeHolding to find which of the source's ranges holds the address, it's defined below
			if r := rangeHolding(ranges, addr); r != "" {
				out = append(out, Written{Object: o.GetKind() + " " + qualified(o), Field: field, Address: addr, Range: r})
			}
		}
		switch {
		case o.GroupVersionKind().Group == "networking.k8s.io" && o.GetKind() == "NetworkPolicy":
			// invoking policyAddresses to read the ipBlocks, it's defined below
			policyAddresses(o, add)
		case o.GetAPIVersion() == "v1" && o.GetKind() == "Service":
			for _, f := range []string{"loadBalancerSourceRanges", "externalIPs"} {
				vs, _, _ := unstructured.NestedStringSlice(o.Object, "spec", f)
				for i, v := range vs {
					add(fmt.Sprintf("spec.%s[%d]", f, i), v)
				}
			}
		case o.GetAPIVersion() == "v1" && o.GetKind() == "ConfigMap":
			data, _, _ := unstructured.NestedStringMap(o.Object, "data")
			for _, k := range slices.Sorted(maps.Keys(data)) {
				for _, m := range ipv4.FindAllString(data[k], -1) {
					add("data."+k, m)
				}
			}
		}
	}
	return out
}

// namedRange is one of the source's ranges, what it holds (pod, Service or node) and its parsed prefixes
type namedRange struct {
	// what is the kind of address the range holds, as the report names it
	what string
	// ps are the range's prefixes, masked
	ps []netip.Prefix
}

// sourceRanges takes the source's ranges and parses each into prefixes, skipping a value that isnt one
func sourceRanges(src Ranges) []namedRange {
	var ranges []namedRange
	for _, r := range []struct {
		what string
		cs   []string
	}{{"pod", src.Pods}, {"Service", src.Services}, {"node", src.Nodes}} {
		n := namedRange{what: r.what}
		for _, c := range r.cs {
			if p, err := netip.ParsePrefix(c); err == nil {
				n.ps = append(n.ps, p.Masked())
			}
		}
		ranges = append(ranges, n)
	}
	return ranges
}

// rangeHolding takes the source's ranges and an address or range, and gives back which of the ranges holds it, empty when none
// a range broader than the source's, like 0.0.0.0/0, holds the source's addresses rather than being one of them, so it isnt listed
func rangeHolding(ranges []namedRange, s string) string {
	p, err := netip.ParsePrefix(s)
	if err != nil {
		a, aerr := netip.ParseAddr(s)
		if aerr != nil {
			return ""
		}
		p = netip.PrefixFrom(a, a.BitLen())
	}
	for _, r := range ranges {
		if slices.ContainsFunc(r.ps, func(rp netip.Prefix) bool { return rp.Bits() <= p.Bits() && rp.Contains(p.Addr()) }) {
			return r.what
		}
	}
	return ""
}

// policyAddresses takes a NetworkPolicy and hands add each ipBlock cidr and except with its field path
func policyAddresses(o *unstructured.Unstructured, add func(field, addr string)) {
	for _, dir := range []struct{ list, peer string }{{"ingress", "from"}, {"egress", "to"}} {
		rules, _, _ := unstructured.NestedSlice(o.Object, "spec", dir.list)
		for i, rule := range rules {
			// checking if the rule is a map, a hand-edited null one has no peers
			rm, _ := rule.(map[string]any)
			peers, _ := rm[dir.peer].([]any)
			for j, peer := range peers {
				pm, _ := peer.(map[string]any)
				if c, _, _ := unstructured.NestedString(pm, "ipBlock", "cidr"); c != "" {
					add(fmt.Sprintf("spec.%s[%d].%s[%d].ipBlock.cidr", dir.list, i, dir.peer, j), c)
				}
				ex, _, _ := unstructured.NestedStringSlice(pm, "ipBlock", "except")
				for k, c := range ex {
					add(fmt.Sprintf("spec.%s[%d].%s[%d].ipBlock.except[%d]", dir.list, i, dir.peer, j, k), c)
				}
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

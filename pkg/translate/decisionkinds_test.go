// tests that every kind of decision translate asks can be answered from translate-decisions.yaml, written and read back from a real file

package translate

import (
	"cmp"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// decisionKinds are every decision translate asks, by its feature, with each set of options it can offer
// a decision added to the code must be added here, TestDecisionKindsListed checks the code for them
var decisionKinds = []struct {
	feature string
	options [][]string
}{
	{"ingress/shop/web", [][]string{{Equivalent, LeaveOut}}},
	{"ingress-exposure/shop/web", [][]string{{Internal, External}}},
	{"ingress-class/webapprouting.kubernetes.azure.com", [][]string{{Internal, External}}},
	{"ingress-group/shop", [][]string{{Internal, External}}},
	{"zone-redundancy/fast", [][]string{{MultiAZ, SingleZone}}},
	{"storage-zones/fast", [][]string{{LeaveOut}}},
	{"claim-class/fast", [][]string{{KeepSource, LeaveOut}, {KeepSource}}},
	{"shared-claim/shop/data", [][]string{{LeaveOut}, {SharedFile, LeaveOut}, {AsIs, LeaveOut}, {SharedFile, AsIs, LeaveOut}, {AsIs}, {SharedFile, AsIs}}},
	{"identity-trace/shop/web", [][]string{{NoIdentity}}},
	{"exposure/shop/web", [][]string{{Internal, External}}},
	{ExposureOverrideFeature + "Service/shop/web", [][]string{{KeepSource, AcceptPublic}}},
	{RangesFeature, [][]string{{targetprofile.KeepRanges, targetprofile.AssignRanges}}},
	{NodeProvisionerFeature, [][]string{{Equivalent, LeaveOut}}},
	{DefaultClassFeature, [][]string{{AddDefault, AsIs}}},
	{LoadBalancerClassFeature, [][]string{lbOptions(platform.EKS)}},
	{"object/Widget/shop/web", [][]string{{KeepSource, LeaveOut}}},
	{"cloud-resource/Bucket/shop/web", [][]string{{KeepSource, LeaveOut}, {KeepSource, Equivalent, LeaveOut}}},
	{NetworkPolicyFeature, [][]string{{Require, AcceptUnenforced}}},
	{PolicyKindFeature("ciliumnetworkpolicy.cilium.io"), [][]string{{Require, AcceptUnenforced, LeaveOut}}},
	{"storage/fast", [][]string{{LeaveOut}}},
	{"storage-encryption/fast", [][]string{{Encrypted, AccountDefault}}},
	{"builtin-class/fast", [][]string{{LeaveOut}}},
	{"storage-floor/fast", [][]string{{BelowSource, LeaveOut}, {BelowSource}}},
	{"storage-per-gib/fast", [][]string{{BelowSource, LeaveOut}}},
	{"storage-min-size/fast", [][]string{{AsIs, LeaveOut}, {AsIs}}},
	{"storage-tier/fast", [][]string{{WithNodes, BelowSource, LeaveOut}, {WithNodes, LeaveOut}}},
	{"storage-built/fast", [][]string{{Equivalent, LeaveOut}}},
	{"identity/shop/web", [][]string{{KeepSource, LeaveOut}}},
	{"identity-store/shop/web", [][]string{{KeepSource, LeaveOut}}},
	{"secret-store/shop/vault", [][]string{{KeepSource, Equivalent}}},
	{"service-access/shop/web", [][]string{{Internal, External, LeaveOut}, {Internal, LeaveOut}}},
	{"ingress-access/shop/web", [][]string{{Internal, External, LeaveOut}, {Internal, LeaveOut}, {LeaveOut, AcceptUnenforced}}},
	{"source-ranges/shop/web", [][]string{{RangesOnly, WithNetwork}}},
	{"target-access/Service/shop/web", [][]string{{Internal, AsWritten, DropKeys}}},
	{"target-access/Ingress/shop/web", [][]string{{Internal, AsWritten, DropKeys}}},
	{"target-ranges/Ingress/shop/web", [][]string{{WriteRanges, LeaveOut}}},
	{"https-only/Service/shop/web", [][]string{{LeaveOut, AllowPlain}}},
	{"https-only/Ingress/shop/web", [][]string{{LeaveOut, AllowPlain}, {Equivalent, AllowPlain}}},
	{"default-deny/Deployment/shop/web", [][]string{{Equivalent, AcceptUnenforced}}},
	{"secret-files/shop/orders", [][]string{{AsIs, LeaveOut}}},
	{"storage-attributes/fast", [][]string{{AsIs, LeaveOut}}},
	{"node-exclusion/Deployment/shop/web", [][]string{{AsIs, LeaveOut}}},
	{"secret-identity/SecretProviderClass/shop/orders", [][]string{{Equivalent, LeaveOut}, {KeepSource, Equivalent, LeaveOut}, {AsIs, LeaveOut}}},
}

// lbOptions takes a platform and gives back the load balancer class decision's options for it, the names of its kinds of cluster that serve a class, read from the capability map, and none
func lbOptions(d platform.Distribution) []string {
	m, err := capability.Load()
	if err != nil {
		panic(err)
	}
	var out []string
	for _, v := range m.For(d).Variants {
		if cmp.Or(v.LoadBalancerClass, m.For(d).Translate.LoadBalancer.Class) != "" {
			out = append(out, v.Name)
		}
	}
	return append(out, NoLoadBalancerClass)
}

// check that a load balancer class choice that isn't one of the entry's kinds of cluster is refused, though other decisions take it
func TestLoadBalancerClassChoiceNotOffered(t *testing.T) {
	dir := t.TempDir()
	if err := WriteDecisions(dir, []Decision{{Feature: LoadBalancerClassFeature, What: "shop/web", Options: lbOptions(platform.EKS), Choose: KeepSource}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadDecisions(dir); err == nil || !strings.Contains(err.Error(), "choose must be auto-mode, standard, none") {
		t.Errorf("got %v, want EKS's kinds of cluster named", err)
	}
}

// check that every option of every decision kind, written to translate-decisions.yaml and chosen there, reads back as chosen, so no decision is one the user can't answer
func TestEveryDecisionAnswerable(t *testing.T) {
	for _, k := range decisionKinds {
		for _, opts := range k.options {
			for _, c := range opts {
				dir := t.TempDir()
				if err := WriteDecisions(dir, []Decision{{Feature: k.feature, What: "shop/web", Options: opts}}, nil); err != nil {
					t.Fatal(err)
				}
				// choosing c in the file as a person would, on the entry's choose line
				p := filepath.Join(dir, DecisionsFile)
				b, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				re := regexp.MustCompile(`(?m)^(\s*)choose:.*$`)
				if !re.Match(b) {
					t.Fatalf("%s: no choose line in %s", k.feature, b)
				}
				if err := os.WriteFile(p, re.ReplaceAll(b, []byte("${1}choose: "+c)), 0o600); err != nil {
					t.Fatal(err)
				}
				ds, err := ReadDecisions(dir)
				if err != nil {
					t.Errorf("%s choosing %s of %v: %v", k.feature, c, opts, err)
					continue
				}
				if len(ds) != 1 || ds[0].Choose != c {
					t.Errorf("%s choosing %s: read back %+v", k.feature, c, ds)
				}
			}
		}
	}
}

// check that a choice the decision doesn't offer is refused, even one another decision offers
func TestDecisionChoiceNotOffered(t *testing.T) {
	dir := t.TempDir()
	if err := WriteDecisions(dir, []Decision{{Feature: "exposure/shop/web", What: "shop/web", Options: []string{Internal, External}, Choose: KeepSource}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadDecisions(dir); err == nil || !strings.Contains(err.Error(), "choose must be internal, external") {
		t.Errorf("got %v, want the exposure options named", err)
	}
}

// check that every decision the code asks, each t.decide call and its feature, is in decisionKinds, so a new kind gets its answerable test
func TestDecisionKindsListed(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	// a feature is a quoted prefix ending in / or a named constant or function, the expression after Feature:
	feat := regexp.MustCompile(`t\.decide\(Decision\{Feature: ("[a-z-]+/"|[A-Za-z]+)`)
	calls := regexp.MustCompile(`t\.decide\(`)
	n, found := 0, 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f) //#nosec G304 -- the package's own source
		if err != nil {
			t.Fatal(err)
		}
		n += len(calls.FindAll(b, -1))
		for _, m := range feat.FindAllSubmatch(b, -1) {
			found++
			name := strings.Trim(string(m[1]), `"`)
			var prefix string
			switch name {
			case "RangesFeature":
				prefix = RangesFeature
			case "ExposureOverrideFeature":
				prefix = ExposureOverrideFeature
			case "NodeProvisionerFeature":
				prefix = NodeProvisionerFeature
			case "DefaultClassFeature":
				prefix = DefaultClassFeature
			case "LoadBalancerClassFeature":
				prefix = LoadBalancerClassFeature
			case "TargetAccessFeature":
				prefix = TargetAccessFeature
			case "TargetRangesFeature":
				prefix = TargetRangesFeature
			case "NetworkPolicyFeature", "PolicyKindFeature":
				prefix = NetworkPolicyFeature
			case "ingressFeature":
				// askExposure's, an IngressGroup's or a class's, both listed
				for _, pre := range []string{capability.IngressGroupFeature, capability.IngressClassFeature} {
					if !slices.ContainsFunc(decisionKinds, func(k struct {
						feature string
						options [][]string
					}) bool {
						return strings.HasPrefix(k.feature, pre)
					}) {
						t.Errorf("%s asks a decision %s that decisionKinds doesn't list", f, pre)
					}
				}
				continue
			case "feature":
				// targetExposure's, its callers name exposure/ and ingress-exposure/, both listed
				continue
			default:
				prefix = name
			}
			if !slices.ContainsFunc(decisionKinds, func(k struct {
				feature string
				options [][]string
			}) bool {
				return strings.HasPrefix(k.feature, prefix)
			}) {
				t.Errorf("%s asks a decision %s that decisionKinds doesn't list", f, name)
			}
		}
	}
	// checking that every call named its feature the way the pattern reads, if not the pattern missed one
	if found != n {
		t.Errorf("%d t.decide calls, %d read for their feature", n, found)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

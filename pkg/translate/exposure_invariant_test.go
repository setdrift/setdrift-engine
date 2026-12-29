// tests that a translation never writes a public load balancer unless the source is positively public, over Services built at random from every way the clouds spell exposure, and over a table of the ways to say internal

package translate

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// lbClouds are the platforms a Service moves between, each to each, its own included
var lbClouds = []platform.Distribution{platform.EKS, platform.AKS, platform.GKE}

// exposureKey is an annotation a cloud reads exposure from, the values that read public and internal, whether case counts, and the values the generator picks from
// the values are written here, not read from the capability map, so the test checks the map's rules instead of repeating them
type exposureKey struct {
	cloud    platform.Distribution
	key      string
	public   []string
	internal []string
	exact    bool
	values   []string
}

// exposureKeys are every cloud's exposure annotations, with values that read, case variants, empty ones and ones no cloud knows
var exposureKeys = []exposureKey{
	{platform.EKS, "service.beta.kubernetes.io/aws-load-balancer-scheme", []string{"internet-facing"}, []string{"internal"}, true,
		[]string{"internal", "Internal", "INTERNAL", "internet-facing", "Internet-Facing", "", "private", "public"}},
	{platform.EKS, "service.beta.kubernetes.io/aws-load-balancer-internal", []string{"false"}, []string{"true", "0.0.0.0/0"}, true,
		[]string{"true", "True", "TRUE", "false", "False", "0.0.0.0/0", "10.0.0.0/8", "", "1", "yes"}},
	{platform.AKS, "service.beta.kubernetes.io/azure-load-balancer-internal", []string{"false"}, []string{"true"}, false,
		[]string{"true", "True", "false", "FALSE", "", "yes", "1"}},
	{platform.GKE, "networking.gke.io/load-balancer-type", []string{"External"}, []string{"Internal"}, false,
		[]string{"Internal", "internal", "External", "external", "", "Regional", "ILB"}},
	{platform.GKE, "cloud.google.com/load-balancer-type", []string{"External"}, []string{"Internal"}, false,
		[]string{"Internal", "internal", "External", "", "Global"}},
}

// eksType is the annotation that hands an EKS Service naming no class to a provisioner, nlb is the only value whose default is public
const eksType = "service.beta.kubernetes.io/aws-load-balancer-type"

// eksTypes are the values the generator picks for it, the ones the Load Balancer Controller takes, the legacy NLB, case variants and unknown ones
var eksTypes = []string{"external", "nlb-ip", "nlb", "External", "NLB", "", "clb", "alb"}

// settings are each cloud's load balancer annotations known to leave the exposure alone
var settings = map[platform.Distribution][]string{
	platform.EKS: {"service.beta.kubernetes.io/aws-load-balancer-cross-zone-load-balancing-enabled", "service.beta.kubernetes.io/aws-load-balancer-healthcheck-path", "service.beta.kubernetes.io/aws-load-balancer-backend-protocol", "service.beta.kubernetes.io/aws-load-balancer-eip-allocations", "service.beta.kubernetes.io/aws-load-balancer-security-groups"},
	platform.AKS: {"service.beta.kubernetes.io/azure-load-balancer-tcp-idle-timeout", "service.beta.kubernetes.io/azure-load-balancer-health-probe-request-path", "service.beta.kubernetes.io/azure-load-balancer-ipv4"},
	platform.GKE: {"cloud.google.com/l4-rbs", "networking.gke.io/load-balancer-subnet"},
}

// families are the prefixes of each cloud's load balancer annotations, an unknown key is one made under them
var families = map[platform.Distribution][]string{
	platform.EKS: {"service.beta.kubernetes.io/aws-load-balancer-"},
	platform.AKS: {"service.beta.kubernetes.io/azure-load-balancer-"},
	platform.GKE: {"networking.gke.io/load-balancer-", "networking.gke.io/internal-load-balancer-", "cloud.google.com/load-balancer-"},
}

// unknownSuffixes end the unknown keys made under a family, the real ones that only go with an internal load balancer, private-ipv4-addresses, internal-subnet and allow-global-access, and some made up
var unknownSuffixes = []string{"private-ipv4-addresses", "internal-subnet", "allow-global-access", "zz-new-spelling", "Internal", "scheme-v2"}

// lbClass is a load balancer class the generator picks, the cloud whose controller serves it, whether it reads public there by default, and whether its controller reads its cloud's exposure keys
type lbClass struct {
	name      string
	cloud     platform.Distribution
	public    bool
	readsKeys bool
}

// classes are the load balancer classes the generator picks, empty for none
// the GKE external ones are positively public on GKE only, another cloud's controller never builds them, every other class is internal or one no cloud knows
// EKS's classes read the scheme and the legacy internal key, GKE's decide alone and ignore annotations
var classes = []lbClass{
	{"", "", false, false}, {"", "", false, false}, {"", "", false, false},
	{"service.k8s.aws/nlb", platform.EKS, false, true}, {"eks.amazonaws.com/nlb", platform.EKS, false, true},
	{"networking.gke.io/l4-regional-internal", platform.GKE, false, false}, {"networking.gke.io/l4-regional-internal-legacy", platform.GKE, false, false},
	{"networking.gke.io/l4-regional-external", platform.GKE, true, false}, {"networking.gke.io/l4-regional-external-legacy", platform.GKE, true, false},
	{"example.com/metal-lb", "", false, false}, {"Service.k8s.aws/nlb", "", false, false},
}

// lbcName is the AWS Load Balancer Controller's name in a profile, whose webhook gives a Service naming no class its internal class
const lbcName = "aws-load-balancer-controller"

// componentStates are what a translation may know of the source's components, none listed, the controller listed, or nothing known, as for a manifest directory with no snapshot
var componentStates = []capability.Components{{Known: true}, {Known: true, Names: []string{lbcName}}, {}}

// others are annotations no cloud's load balancer reads
var others = []string{"example.com/team", "prometheus.io/scrape"}

// lbService is a Service the generator built, its annotations and class
type lbService struct {
	ann   map[string]string
	class string
	comps capability.Components
}

// String writes the Service for a failure, its annotations in order
func (s lbService) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "class %q, components known %t %v", s.class, s.comps.Known, s.comps.Names)
	for _, k := range slices.Sorted(maps.Keys(s.ann)) {
		fmt.Fprintf(&b, ", %s=%q", k, s.ann[k])
	}
	return b.String()
}

// generate builds a Service from parts at random, any mix of exposure keys, the EKS type, settings, unknown family keys, other annotations and a class, or none of them
func generate(r *rand.Rand) lbService {
	s := lbService{ann: map[string]string{}, comps: componentStates[r.IntN(len(componentStates))]}
	pick := func(xs []string) string { return xs[r.IntN(len(xs))] }
	// checking if this one has no annotations at all, about one in six
	if r.IntN(6) == 0 {
		s.class = classes[r.IntN(len(classes))].name
		return s
	}
	for _, k := range exposureKeys {
		if r.IntN(5) == 0 {
			s.ann[k.key] = pick(k.values)
		}
	}
	if r.IntN(4) == 0 {
		s.ann[eksType] = pick(eksTypes)
	}
	for _, c := range lbClouds {
		if r.IntN(3) == 0 {
			s.ann[pick(settings[c])] = pick([]string{"true", "/healthz", "tcp", "5", ""})
		}
		if r.IntN(6) == 0 {
			s.ann[pick(families[c])+pick(unknownSuffixes)] = pick([]string{"subnet-a", "true", "10.0.0.5", ""})
		}
	}
	if r.IntN(3) == 0 {
		s.ann[pick(others)] = "shop"
	}
	if r.IntN(3) == 0 {
		s.class = classes[r.IntN(len(classes))].name
	}
	return s
}

// reads gives back what an exposure key's value reads, public, internal or unknown, by the key's own matching
func (k exposureKey) reads(v string) string {
	same := func(x string) bool { return strings.EqualFold(x, v) }
	if k.exact {
		same = func(x string) bool { return x == v }
	}
	switch {
	case slices.ContainsFunc(k.public, same):
		return "public"
	case slices.ContainsFunc(k.internal, same):
		return "internal"
	}
	return "unknown"
}

// positivelyPublic tells if a Service on cloud from is public by the rules, an explicit public value with nothing saying otherwise, or the cloud's true default
// the true default is a Service naming no class and carrying none of the cloud's load balancer annotations but the known settings and, on EKS, the legacy NLB type
// a class goes first, Kubernetes' service controller leaves a Service naming any class to that class's controller
// another cloud's key or class reading public says nothing on from, its controller isn't there
// on EKS the true default also needs the source not to run the Load Balancer Controller, known, since its webhook gives the Service an internal class
func positivelyPublic(from platform.Distribution, s lbService) bool {
	// checking if it names a class, if so only that class's controller decides, the class's own cloud's keys where it reads them, else its default, and only on its own cloud
	if s.class != "" {
		i := slices.IndexFunc(classes, func(c lbClass) bool { return c.name == s.class })
		if i < 0 || classes[i].cloud != from {
			return false
		}
		c := classes[i]
		if !c.readsKeys {
			return c.public
		}
		set := false
		for _, k := range exposureKeys {
			v, ok := s.ann[k.key]
			if !ok || k.cloud != c.cloud {
				continue
			}
			if k.reads(v) != "public" {
				return false
			}
			set = true
		}
		return set || c.public
	}
	explicit := false
	for _, k := range exposureKeys {
		v, ok := s.ann[k.key]
		if !ok {
			continue
		}
		switch x := k.reads(v); {
		case x != "public":
			return false
		case k.cloud == from:
			explicit = true
		}
	}
	if explicit {
		return true
	}
	if from == platform.EKS && (!s.comps.Known || slices.Contains(s.comps.Names, lbcName)) {
		return false
	}
	if v, ok := s.ann[eksType]; ok && from == platform.EKS && v != "nlb" {
		return false
	}
	// going through the annotations for one of from's family that isn't a known setting or an exposure key
	for k := range s.ann {
		inFamily := slices.ContainsFunc(families[from], func(p string) bool { return strings.HasPrefix(k, p) })
		known := slices.Contains(settings[from], k) || k == eksType || slices.ContainsFunc(exposureKeys, func(e exposureKey) bool { return e.key == k })
		if inFamily && !known {
			return false
		}
	}
	return true
}

// object builds the shop/web LoadBalancer Service
func (s lbService) object() *unstructured.Unstructured {
	o := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Service",
		"metadata": map[string]any{"name": "web", "namespace": "shop"},
		"spec":     map[string]any{"type": "LoadBalancer", "ports": []any{map[string]any{"port": int64(80)}}},
	}}
	if len(s.ann) > 0 {
		o.SetAnnotations(s.ann)
	}
	if s.class != "" {
		_ = unstructured.SetNestedField(o.Object, s.class, "spec", "loadBalancerClass")
	}
	return o
}

// exposureOut translates s from one cloud to another and gives back what the target gets, internal, decision or public
// anything that isn't the target's internal annotations written, or a decision waiting, counts as public, so a translation can't pass by writing nothing
func exposureOut(t *testing.T, m *capability.Map, s lbService, from, to platform.Distribution) string {
	t.Helper()
	src := Source{Components: s.comps.Names, ComponentsKnown: s.comps.Known}
	if from == to {
		src.Profile = &targetprofile.Profile{Target: targetprofile.Target{Platform: string(to)}}
	}
	r, err := Translate([]*unstructured.Unstructured{s.object()}, from, to, m, nil, src)
	if err != nil {
		t.Fatalf("%s to %s, %s: %v", from, to, s, err)
	}
	if exposureWaiting(r) {
		return "decision"
	}
	p := patchFor(r, "Service", "web")
	internal := m.For(to).Translate.LoadBalancer.Internal
	if p == nil || len(internal) == 0 {
		return "public"
	}
	for k, v := range internal {
		if op := opAt(p, "/metadata/annotations/"+escape(k)); op == nil || op.Op != "add" || op.Value != v {
			return "public"
		}
	}
	return "internal"
}

// check that over many Services built at random, from every cloud to every cloud, a translation writes a public load balancer only when the source is positively public
func TestExposureNeverGuessedPublic(t *testing.T) {
	m := load(t)
	r := rand.New(rand.NewPCG(2026, 1229))
	seen := map[string]int{}
	for i := range 1500 {
		s := generate(r)
		for _, from := range lbClouds {
			public := positivelyPublic(from, s)
			for _, to := range lbClouds {
				got := exposureOut(t, m, s, from, to)
				// checking that a decision always says why, and a reading never does
				if x, _, why := m.SourceExposure(s.class, s.ann, from, s.comps); (x == "") != (why != "") {
					t.Errorf("service %d from %s: exposure %q with reason %q", i, from, x, why)
				}
				seen[got]++
				if got == "public" && !public {
					t.Errorf("service %d, %s to %s: public, but the source isn't positively public: %s", i, from, to, s)
				}
			}
		}
	}
	// checking if every outcome came up, if not the Services built don't test the rule
	for _, x := range []string{"public", "internal", "decision"} {
		if seen[x] < 100 {
			t.Errorf("only %d translations came out %s: %v", seen[x], x, seen)
		}
	}
	t.Logf("outcomes %v", seen)
}

// check that an EKS Service naming no class, type or scheme is a decision when the source's profile lists the AWS Load Balancer Controller or no snapshot says what ran, since the controller's webhook gives it an internal class, and keeps the public default with a profile that has no controller
func TestEKSWebhookDecision(t *testing.T) {
	m := load(t)
	cases := []struct {
		name  string
		comps capability.Components
		ann   map[string]string
		want  string
	}{
		{"controller listed", componentStates[1], nil, "decision"},
		{"components unknown", componentStates[2], nil, "decision"},
		{"no controller", componentStates[0], nil, "public"},
		{"type nlb, controller listed", componentStates[1], map[string]string{eksType: "nlb"}, "decision"},
		{"type nlb, no controller", componentStates[0], map[string]string{eksType: "nlb"}, "public"},
		{"internet-facing, components unknown", componentStates[2], map[string]string{"service.beta.kubernetes.io/aws-load-balancer-scheme": "internet-facing"}, "public"},
	}
	for _, c := range cases {
		for _, to := range lbClouds {
			t.Run(c.name+" to "+string(to), func(t *testing.T) {
				if got := exposureOut(t, m, lbService{ann: c.ann, comps: c.comps}, platform.EKS, to); got != c.want {
					t.Errorf("%s, want %s", got, c.want)
				}
			})
		}
	}
}

// check that the exposure decision a translation asks says the reason, with no stock wording about values or disagreeing annotations
func TestExposureDecisionSaysWhy(t *testing.T) {
	m := load(t)
	r, err := Translate([]*unstructured.Unstructured{lbService{ann: map[string]string{}}.object()}, platform.EKS, platform.GKE, m, nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(r.Decisions, func(d Decision) bool { return d.Feature == "exposure/shop/web" })
	if i < 0 {
		t.Fatalf("no exposure decision: %+v", r.Decisions)
	}
	what := r.Decisions[i].What
	want := "Service shop/web's load balancer exposure can't be read. The export didn't read the whole cluster, so SetDrift can't tell if the AWS Load Balancer Controller runs there."
	if !strings.HasPrefix(what, want) || strings.Contains(what, "two annotations disagree") || strings.Contains(what, ": ") {
		t.Errorf("what %q, want it to start %q", what, want)
	}
}

// check that the components are known only from a capture of the whole cluster that read every type in kube-system, the pipeline builds a profile for every capture so the profile alone doesn't tell
func TestShapeComponentsKnown(t *testing.T) {
	snap := func(sc *snapshotv1alpha1.ReadScope) *snapshotv1alpha1.Snapshot {
		return &snapshotv1alpha1.Snapshot{Scope: sc, Inventory: &snapshotv1alpha1.Inventory{Profile: &snapshotv1alpha1.Profile{}}}
	}
	cases := []struct {
		name string
		snap *snapshotv1alpha1.Snapshot
		want bool
	}{
		{"no snapshot", nil, false},
		{"no profile", &snapshotv1alpha1.Snapshot{Scope: &snapshotv1alpha1.ReadScope{Mode: snapshot.ScopeCluster}, Inventory: &snapshotv1alpha1.Inventory{}}, false},
		{"no scope, export --from-dir", snap(nil), false},
		{"namespaces, -n", snap(&snapshotv1alpha1.ReadScope{Mode: snapshot.ScopeNamespaces, Namespaces: []string{"shop"}}), false},
		{"readable namespaces", snap(&snapshotv1alpha1.ReadScope{Mode: snapshot.ScopeReadableNamespaces, Namespaces: []string{"shop"}, Unreadable: []string{"kube-system"}}), false},
		{"cluster, kube-system unread", snap(&snapshotv1alpha1.ReadScope{Mode: snapshot.ScopeCluster, Unread: []*snapshotv1alpha1.Unread{{Namespace: "kube-system", Group: "apps", Kind: "Deployment"}}}), false},
		{"cluster, a type unread everywhere", snap(&snapshotv1alpha1.ReadScope{Mode: snapshot.ScopeCluster, Unread: []*snapshotv1alpha1.Unread{{Group: "apps", Kind: "Deployment"}}}), false},
		{"cluster, another namespace unread", snap(&snapshotv1alpha1.ReadScope{Mode: snapshot.ScopeCluster, Unread: []*snapshotv1alpha1.Unread{{Namespace: "shop", Kind: "Secret"}}}), true},
		{"cluster", snap(&snapshotv1alpha1.ReadScope{Mode: snapshot.ScopeCluster}), true},
	}
	for _, c := range cases {
		if got := ShapeOf(c.snap).ComponentsKnown; got != c.want {
			t.Errorf("%s: components known %t, want %t", c.name, got, c.want)
		}
	}
}

// check that a Service with no annotations and no class, or only known settings, keeps the cloud's public default without a decision when the source is known not to run the Load Balancer Controller, so the rule doesn't ask about every Service
func TestExposurePublicDefaultKept(t *testing.T) {
	m := load(t)
	for _, from := range lbClouds {
		for _, s := range []lbService{{ann: map[string]string{}, comps: componentStates[0]}, {ann: map[string]string{settings[from][0]: "true"}, comps: componentStates[0]}} {
			for _, to := range lbClouds {
				if got := exposureOut(t, m, s, from, to); got != "public" {
					t.Errorf("%s to %s, %s: %s, want public", from, to, s, got)
				}
			}
		}
	}
}

// check every main way each cloud says internal, from its cloud to every cloud, its own included, comes out internal
func TestInternalSpellings(t *testing.T) {
	m := load(t)
	cases := []struct {
		name  string
		from  platform.Distribution
		ann   map[string]string
		class string
	}{
		{"EKS scheme internal", platform.EKS, map[string]string{"service.beta.kubernetes.io/aws-load-balancer-scheme": "internal"}, ""},
		{"EKS legacy true", platform.EKS, map[string]string{"service.beta.kubernetes.io/aws-load-balancer-internal": "true"}, ""},
		{"EKS legacy 0.0.0.0/0", platform.EKS, map[string]string{"service.beta.kubernetes.io/aws-load-balancer-internal": "0.0.0.0/0"}, ""},
		{"EKS controller class", platform.EKS, nil, "service.k8s.aws/nlb"},
		{"EKS Auto Mode class", platform.EKS, nil, "eks.amazonaws.com/nlb"},
		{"EKS type external", platform.EKS, map[string]string{eksType: "external"}, ""},
		{"EKS type nlb-ip", platform.EKS, map[string]string{eksType: "nlb-ip"}, ""},
		{"AKS internal true", platform.AKS, map[string]string{"service.beta.kubernetes.io/azure-load-balancer-internal": "true"}, ""},
		{"GKE type Internal", platform.GKE, map[string]string{"networking.gke.io/load-balancer-type": "Internal"}, ""},
		{"GKE older type Internal", platform.GKE, map[string]string{"cloud.google.com/load-balancer-type": "Internal"}, ""},
		{"GKE internal class", platform.GKE, nil, "networking.gke.io/l4-regional-internal"},
		{"GKE internal legacy class", platform.GKE, nil, "networking.gke.io/l4-regional-internal-legacy"},
		{"GKE internal class with External", platform.GKE, map[string]string{"networking.gke.io/load-balancer-type": "External"}, "networking.gke.io/l4-regional-internal"},
		{"EKS class with GKE External", platform.EKS, map[string]string{"networking.gke.io/load-balancer-type": "External"}, "service.k8s.aws/nlb"},
	}
	for _, c := range cases {
		for _, to := range lbClouds {
			t.Run(c.name+" to "+string(to), func(t *testing.T) {
				if got := exposureOut(t, m, lbService{ann: c.ann, class: c.class, comps: componentStates[0]}, c.from, to); got != "internal" {
					t.Errorf("%s, want internal", got)
				}
			})
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

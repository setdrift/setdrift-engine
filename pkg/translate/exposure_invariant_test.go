// tests that a translation never writes a public load balancer unless the source is positively public, over Services built at random from every way the clouds spell exposure, and over a table of the ways to say internal

package translate

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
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

// exposureKey is an annotation a cloud reads exposure from, with the values the generator picks from, ones that read, case variants, empty ones and ones no cloud knows
type exposureKey struct {
	key    string
	values []string
}

// the exposure annotations, named here for the oracle, which reads them by each controller's own code below
const (
	awsScheme   = "service.beta.kubernetes.io/aws-load-balancer-scheme"
	awsInternal = "service.beta.kubernetes.io/aws-load-balancer-internal"
	azInternal  = "service.beta.kubernetes.io/azure-load-balancer-internal"
	gkeType     = "networking.gke.io/load-balancer-type"
	gkeOldType  = "cloud.google.com/load-balancer-type"
)

// exposureKeys are every cloud's exposure annotations, with the values the generator picks
var exposureKeys = []exposureKey{
	{awsScheme, []string{"internal", "Internal", "INTERNAL", "internet-facing", "Internet-Facing", "", "private", "public"}},
	{awsInternal, []string{"true", "True", "TRUE", "false", "False", "0.0.0.0/0", "10.0.0.0/8", "", "1", "0", "yes"}},
	{azInternal, []string{"true", "True", "false", "FALSE", "", "yes", "1"}},
	{gkeType, []string{"Internal", "internal", "INTERNAL", "External", "external", "", "Regional", "ILB"}},
	{gkeOldType, []string{"Internal", "internal", "External", "", "Global"}},
}

// eksType is the annotation that hands an EKS Service naming no class to a provisioner
const eksType = "service.beta.kubernetes.io/aws-load-balancer-type"

// eksTypes are the values the generator picks for it, the ones the Load Balancer Controller takes, the legacy NLB, case variants and unknown ones
var eksTypes = []string{"external", "nlb-ip", "nlb", "External", "NLB", "", "clb", "alb"}

// settingsOf gives back every setting in the capability map's lists for the cloud, a prefix made a key with a suffix, so the generator picks from the full lists
func settingsOf(m *capability.Map, d platform.Distribution) []string {
	var out []string
	for _, k := range m.For(d).Translate.LoadBalancer.Settings {
		if strings.HasSuffix(k, "-") || strings.HasSuffix(k, ".") {
			k += "tcp-80"
		}
		out = append(out, k)
	}
	return out
}

// families are the prefixes of each cloud's load balancer annotations, an unknown key is one made under them
var families = map[platform.Distribution][]string{
	platform.EKS: {"service.beta.kubernetes.io/aws-load-balancer-"},
	platform.AKS: {"service.beta.kubernetes.io/azure-load-balancer-"},
	platform.GKE: {"networking.gke.io/load-balancer-", "networking.gke.io/internal-load-balancer-", "cloud.google.com/load-balancer-"},
}

// unknownSuffixes end the unknown keys made under a family, the real ones held out of the settings, which pick an internal load balancer's subnet or address, and some made up
var unknownSuffixes = []string{"private-ipv4-addresses", "subnets", "internal-subnet", "allow-global-access", "enable-high-availability-ports", "zz-new-spelling", "Internal", "scheme-v2"}

// classes are the load balancer classes the generator picks, empty for none, each cloud's, a case variant and one no cloud knows
var classes = []string{"", "", "", "service.k8s.aws/nlb", "eks.amazonaws.com/nlb",
	"networking.gke.io/l4-regional-internal", "networking.gke.io/l4-regional-internal-legacy", "networking.gke.io/l4-regional-external", "networking.gke.io/l4-regional-external-legacy",
	"example.com/metal-lb", "Service.k8s.aws/nlb"}

// lbcName and autoModeName are the profile's names for the AWS Load Balancer Controller and EKS Auto Mode's load balancing, each gives a Service naming no class its own class
const (
	lbcName      = "aws-load-balancer-controller"
	autoModeName = "eks-auto-mode-load-balancing"
)

// componentStates are what a translation may know of the source's components, none listed, the controller listed, Auto Mode listed, or nothing known, as for a manifest directory with no snapshot
var componentStates = []capability.Components{{Known: true}, {Known: true, Names: []string{lbcName}}, {Known: true, Names: []string{autoModeName}}, {}}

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
func generate(r *rand.Rand, settings map[platform.Distribution][]string) lbService {
	s := lbService{ann: map[string]string{}, comps: componentStates[r.IntN(len(componentStates))]}
	pick := func(xs []string) string { return xs[r.IntN(len(xs))] }
	// checking if this one has no annotations at all, about one in six
	if r.IntN(6) == 0 {
		s.class = pick(classes)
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
		s.class = pick(classes)
	}
	return s
}

// the oracle below says what each cloud's controller builds for a Service, written from the controllers' own code and docs, apart from the capability map and its reader
// it knows no SetDrift policy, a translation may still ask where a cloud would build public, it must never write public where the cloud doesn't
// it can only be as right as this reading of the upstream code, the ground-truth e2e checks the clouds themselves

// builtPublic, builtInternal and builtNone are what a cloud builds, none for no load balancer, an error, or a choice the oracle can't tell
const (
	builtPublic   = "public"
	builtInternal = "internal"
	builtNone     = "none"
)

// lbcBuilds is what the AWS Load Balancer Controller builds for a Service it serves
// the scheme first, matched as written, any other value an error, then only without it the legacy internal key read by strconv.ParseBool, else internal
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/c87e16e435f3/pkg/service/model_build_load_balancer.go#L256-L285
// its default is the controller's --default-load-balancer-scheme, internal unless changed
func lbcBuilds(ann map[string]string, legacy bool) string {
	if v, ok := ann[awsScheme]; ok {
		switch v {
		case "internet-facing":
			return builtPublic
		case "internal":
			return builtInternal
		}
		return builtNone
	}
	if v, ok := ann[awsInternal]; ok && legacy {
		b, err := strconv.ParseBool(v)
		switch {
		case err != nil:
			return builtNone
		case b:
			return builtInternal
		}
		return builtPublic
	}
	return builtInternal
}

// autoModeBuilds is what EKS Auto Mode builds, it reads the scheme only and not the legacy internal key, and makes a public load balancer only for internet-facing
// https://docs.aws.amazon.com/eks/latest/userguide/auto-configure-nlb.html
func autoModeBuilds(ann map[string]string) string {
	return lbcBuilds(ann, false)
}

// legacyAWSBuilds is what the legacy AWS cloud provider builds for a Service naming no class
// it leaves type external and nlb-ip to the Load Balancer Controller, so those are what the controller builds once its there, a translation installs it on the target
// https://github.com/kubernetes/cloud-provider-aws/blob/24d4e22227af/pkg/providers/v1/aws_loadbalancer.go#L91-L96
// else internal for any value of the legacy internal key but empty or false, and the scheme it doesn't read
// https://github.com/kubernetes/cloud-provider-aws/blob/24d4e22227af/pkg/providers/v1/aws.go#L2473-L2480
func legacyAWSBuilds(ann map[string]string) string {
	if t := ann[eksType]; t == "external" || t == "nlb-ip" {
		return lbcBuilds(ann, true)
	}
	if v := ann[awsInternal]; v != "" && v != "false" {
		return builtInternal
	}
	return builtPublic
}

// eksBuilds is what EKS builds for s, by which controller serves it
// a class goes to that class's controller, Kubernetes' service controller leaves a Service naming any class alone
// a Service naming none gets Auto Mode's class where Auto Mode runs, the controller's class where its webhook runs, on by default and skipping no type
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/7dad58c169e1/webhooks/core/service_mutator.go
// else the controller serves type external and nlb-ip itself and the legacy provider the rest, with the components unknown every one of these may be the one
func eksBuilds(s lbService) string {
	switch s.class {
	case "service.k8s.aws/nlb":
		return lbcBuilds(s.ann, true)
	case "eks.amazonaws.com/nlb":
		return autoModeBuilds(s.ann)
	case "":
	default:
		return builtNone
	}
	lbc, auto := slices.Contains(s.comps.Names, lbcName), slices.Contains(s.comps.Names, autoModeName)
	var could []string
	if auto || !s.comps.Known {
		could = append(could, autoModeBuilds(s.ann))
	}
	if lbc || !s.comps.Known {
		could = append(could, lbcBuilds(s.ann, true))
	}
	// the webhook can be turned off, then the controller serves only its types, and without the controller or Auto Mode the legacy provider serves the rest
	if !auto {
		could = append(could, legacyAWSBuilds(s.ann))
	}
	// checking if every controller that may serve it builds the same, if not the oracle can't tell
	for _, c := range could {
		if c != could[0] {
			return builtNone
		}
	}
	return could[0]
}

// aksBuilds is what AKS builds for s, nothing for a class, which cloud-provider-azure leaves alone, else internal only for azure-load-balancer-internal exactly true
// https://github.com/kubernetes-sigs/cloud-provider-azure/blob/89ca3b94e9b2/pkg/provider/azure_loadbalancer.go#L4330-L4336
func aksBuilds(s lbService) string {
	if s.class != "" {
		return builtNone
	}
	if s.ann[azInternal] == "true" {
		return builtInternal
	}
	return builtPublic
}

// gkeBuilds is what GKE builds for s, by its class where it names one of GKE's, else by the first of its two type keys set, Internal or internal as internal and any other value as external
// https://github.com/kubernetes/ingress-gce/blob/17c783d49d20/pkg/l4/annotations/gce_annotations.go#L102-L126
// the legacy classes are the cloud controller manager's, https://github.com/kubernetes/cloud-provider-gcp/blob/32874fd0d904/providers/gce/gce_annotations.go#L51-L57
func gkeBuilds(s lbService) string {
	switch s.class {
	case "networking.gke.io/l4-regional-internal", "networking.gke.io/l4-regional-internal-legacy":
		return builtInternal
	case "networking.gke.io/l4-regional-external", "networking.gke.io/l4-regional-external-legacy":
		return builtPublic
	case "":
	default:
		return builtNone
	}
	for _, k := range []string{gkeType, gkeOldType} {
		if v, ok := s.ann[k]; ok {
			if v == "Internal" || v == "internal" {
				return builtInternal
			}
			return builtPublic
		}
	}
	return builtPublic
}

// onlyOwnKeys tells if every exposure key s carries is cloud from's
func onlyOwnKeys(from platform.Distribution, s lbService) bool {
	own := map[platform.Distribution][]string{platform.EKS: {awsScheme, awsInternal}, platform.AKS: {azInternal}, platform.GKE: {gkeType, gkeOldType}}
	for _, k := range exposureKeys {
		if _, ok := s.ann[k.key]; ok && !slices.Contains(own[from], k.key) {
			return false
		}
	}
	return true
}

// positivelyPublic tells if cloud from builds s public, by the oracle above, a source whose cloud isn't known never is
func positivelyPublic(from platform.Distribution, s lbService) bool {
	switch from {
	case platform.EKS:
		return eksBuilds(s) == builtPublic
	case platform.AKS:
		return aksBuilds(s) == builtPublic
	case platform.GKE:
		return gkeBuilds(s) == builtPublic
	}
	return false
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

// check that over many Services built at random, from every cloud and from one not known to every cloud, a translation writes a public load balancer only when the source is positively public
func TestExposureNeverGuessedPublic(t *testing.T) {
	m := load(t)
	r := rand.New(rand.NewPCG(2026, 1229))
	settings := map[platform.Distribution][]string{}
	for _, d := range lbClouds {
		settings[d] = settingsOf(m, d)
	}
	seen := map[string]int{}
	// a source whose cloud isn't known is checked too, nothing from it is positively public
	froms := append(slices.Clone(lbClouds), platform.Unknown)
	for i := range 1500 {
		s := generate(r, settings)
		for _, from := range froms {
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
				// checking that a Service the source cloud builds public never comes out internal without asking, a value the cloud reads as public, like True on AKS, must not be taken as internal
				// only on AKS and GKE and with no other cloud's exposure key, another cloud's internal key counts as internal on purpose, the safe side
				// EKS is left out, the legacy provider ignores the scheme the reader takes as said, a gap on the safe side the ground-truth e2e covers
				if got == "internal" && public && (from == platform.AKS || from == platform.GKE) && onlyOwnKeys(from, s) {
					t.Errorf("service %d, %s to %s: internal, but the source cloud builds it public: %s", i, from, to, s)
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
		{"components unknown", componentStates[3], nil, "decision"},
		{"Auto Mode listed", componentStates[2], nil, "decision"},
		{"Auto Mode listed, legacy internal false", componentStates[2], map[string]string{"service.beta.kubernetes.io/aws-load-balancer-internal": "false"}, "decision"},
		{"controller listed, legacy internal false", componentStates[1], map[string]string{"service.beta.kubernetes.io/aws-load-balancer-internal": "false"}, "public"},
		{"no controller", componentStates[0], nil, "public"},
		{"type nlb, controller listed", componentStates[1], map[string]string{eksType: "nlb"}, "decision"},
		{"type nlb, no controller", componentStates[0], map[string]string{eksType: "nlb"}, "public"},
		{"internet-facing, components unknown", componentStates[3], map[string]string{"service.beta.kubernetes.io/aws-load-balancer-scheme": "internet-facing"}, "public"},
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
		for _, s := range []lbService{{ann: map[string]string{}, comps: componentStates[0]}, {ann: map[string]string{settingsOf(m, from)[0]: "true"}, comps: componentStates[0]}} {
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

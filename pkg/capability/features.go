// reads the feature table, features.yaml, which says what each cloud's service mesh, monitoring, ingress, load balancing, GitOps, backup, DNS, registry, storage, policy, security and identity features are on the other platforms and what doesn't carry over, so translate can say it

package capability

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/pkg/platform"
	"sigs.k8s.io/yaml"
)

// AnyPlatform is a feature's platform when it runs the same on every platform, like Istio's own objects
const AnyPlatform = "any"

// featureCategories are the categories a feature can be in
var featureCategories = []string{"service-mesh", "monitoring", "ingress", "load-balancing", "gitops", "backup", "dns", "registry", "storage", "policy", "security", "identity"}

// featurePlatforms are the platforms a feature row speaks for, the three clouds' Kubernetes
var featurePlatforms = []platform.Distribution{platform.EKS, platform.AKS, platform.GKE}

// Feature is one cloud feature and what it is on each other platform, a row of features.yaml
type Feature struct {
	// Name names it, the cluster profile's component name where the profile lists it, like gke-managed-prometheus
	Name string `json:"name"`
	// Category is service-mesh, monitoring, ingress, load-balancing, gitops, backup, dns, registry, storage, policy, security or identity
	Category string `json:"category"`
	// Platform is the distribution whose feature it is, like gke, or any
	Platform string `json:"platform"`
	// Title is how its written for people, inside a sentence
	Title string `json:"title"`
	// Kinds recognize its objects in an export, as kind.group, empty for a feature with none in the cluster
	Kinds []string `json:"kinds,omitempty"`
	// GatewayClasses are the GatewayClass names of its Gateway API implementation, a Gateway of one shows it, and a gap about its Gateways names the kind Gateway.gateway.networking.k8s.io
	GatewayClasses []string `json:"gatewayClasses,omitempty"`
	// IngressClasses and LoadBalancerClasses are the ingress classes, by ingressClassName or the kubernetes.io/ingress.class annotation, and the Service load balancer classes its controller serves, diff pairs two of them when their rows are counterparts
	IngressClasses      []string `json:"ingressClasses,omitempty"`
	LoadBalancerClasses []string `json:"loadBalancerClasses,omitempty"`
	// DefaultIngressClass is the class, one of IngressClasses, its controller takes an Ingress naming none as on a new cluster of its platform, and DefaultLoadBalancer says it serves a LoadBalancer Service naming none there, which on AKS has no class at all
	// diff pairs an Ingress or a Service naming no class with the other side's class when their rows are counterparts, one row of a platform at most for each
	DefaultIngressClass string `json:"defaultIngressClass,omitempty"`
	DefaultLoadBalancer bool   `json:"defaultLoadBalancer,omitempty"`
	// WorkloadIdentity is the cluster profile's workload identity that shows the feature, read from a ServiceAccount's annotation, like IRSA
	WorkloadIdentity string `json:"workloadIdentity,omitempty"`
	// Retired says the feature no longer works anywhere, and since when
	Retired string `json:"retired,omitempty"`
	// AlwaysSeen says a snapshot of a cluster that runs the feature always shows it, from a workload or an object the feature can't run without
	// diff counts a missing counterpart only when every counterpart is always seen, else the snapshot can't tell its not there
	AlwaysSeen bool `json:"alwaysSeen,omitempty"`
	// On is what the feature is on each other platform, by distribution
	On map[platform.Distribution]Equivalent `json:"targets"`
}

// Equivalent is what a feature is on one other platform
type Equivalent struct {
	// Equivalent is the platform's managed feature in its place, empty when it has none
	Equivalent string `json:"equivalent,omitempty"`
	// Instead says what to run where theres no equivalent
	Instead string `json:"instead,omitempty"`
	// Also is another way to have it there
	Also string `json:"also,omitempty"`
	// Gateways is the platform's equivalent for the feature's Gateways, for a feature with gateway classes
	Gateways string `json:"gateways,omitempty"`
	// Features are the rows that stand for it on the platform, which diff pairs it with across clouds, the platform's own or any
	Features []string `json:"features,omitempty"`
	// Lost is what doesn't carry over
	Lost []Gap `json:"lost,omitempty"`
}

// Gap is one thing that doesn't carry over to the equivalent
type Gap struct {
	// Kinds are the kinds its about, the gap is said only when the export has one, empty for one always said
	Kinds []string `json:"kinds,omitempty"`
	// What says it, a sentence or two without a closing period
	What string `json:"what"`
	// SourceBelow and SourceAtLeast say the gap is said only when the source runs the feature's component below, or at or above, a version, like 0.22, the version the cluster profile read from its image
	// a gap with neither is said at any version, and one with either is said too when the source's version is unknown, from an older snapshot or a tag that isnt a version
	SourceBelow   string `json:"sourceBelow,omitempty"`
	SourceAtLeast string `json:"sourceAtLeast,omitempty"`
}

// featureTable is features.yaml as its parsed
type featureTable struct {
	Features []Feature `json:"features"`
}

// GatewayKind is a Gateway's kind.group, the kind a gap about a feature's Gateways names
const GatewayKind = "Gateway.gateway.networking.k8s.io"

// FeaturesOf takes the kinds in an export, as kind.group, and gives back the features they show, in the table's order
func (m *Map) FeaturesOf(kinds map[string]bool) []*Feature {
	var out []*Feature
	for i := range m.Features {
		f := &m.Features[i]
		// checking if the export has one of the feature's kinds
		if slices.ContainsFunc(f.Kinds, func(k string) bool { return kinds[k] }) {
			out = append(out, f)
		}
	}
	return out
}

// For gives back what the feature is on a target, nil when theres nothing to say, the target is the feature's own and its not retired, or the table doesnt speak for the target
func (f *Feature) For(target platform.Distribution) *Equivalent {
	e, ok := f.On[target]
	if !ok {
		return nil
	}
	return &e
}

// GapsFor gives back the gaps to say for an export with these kinds whose source runs the feature's component at this version, those without kinds and those with one of their kinds in it
// version is the component's image tag, like v0.21.0, empty when its unknown, and a gap gated on a version is said for an unknown one
func (e *Equivalent) GapsFor(kinds map[string]bool, version string) []string {
	var out []string
	for _, g := range e.Lost {
		// invoking saidAt to check the gap's version gate, its defined in pkg/capability/version.go
		if !g.saidAt(version) {
			continue
		}
		if len(g.Kinds) == 0 || slices.ContainsFunc(g.Kinds, func(k string) bool { return kinds[k] }) {
			out = append(out, g.What)
		}
	}
	return out
}

// Feature gives back the row with the name, nil when theres none
func (m *Map) Feature(name string) *Feature {
	// going through the rows, looking for the name
	for i := range m.Features {
		// checking if its this row
		if m.Features[i].Name == name {
			return &m.Features[i]
		}
	}
	return nil
}

// IdentityFeature gives back the row the cluster profile's workload identity shows, nil when theres none
func (m *Map) IdentityFeature(mode string) *Feature {
	// going through the rows, looking for the one the workload identity shows
	for i := range m.Features {
		// checking if its this row
		if mode != "" && m.Features[i].WorkloadIdentity == mode {
			return &m.Features[i]
		}
	}
	return nil
}

// ClassFeature takes an ingress class, or a Service's load balancer class when lb is set, and the platform of the cluster naming it, and gives back the row whose controller serves it there, nil when theres none
func (m *Map) ClassFeature(class string, lb bool, d platform.Distribution) *Feature {
	// going through the rows, looking for one of the platform's that lists the class
	for i := range m.Features {
		f := &m.Features[i]
		classes := f.IngressClasses
		if lb {
			classes = f.LoadBalancerClasses
		}
		// checking if the row is the platform's own and still works, and lists the class
		if f.Platform == string(d) && f.Retired == "" && slices.Contains(classes, class) {
			return f
		}
	}
	return nil
}

// NoClassFeature takes a platform and gives back the row whose controller serves an Ingress naming no class on a new cluster of it, with the class it takes the Ingress as, or a LoadBalancer Service naming none when lb is set, nil when none does
func (m *Map) NoClassFeature(lb bool, d platform.Distribution) (*Feature, string) {
	// going through the rows, looking for the platform's own that serves it
	for i := range m.Features {
		f := &m.Features[i]
		if f.Platform != string(d) || f.Retired != "" {
			continue
		}
		// checking if the row serves a Service naming no class, or an Ingress naming none
		if lb && f.DefaultLoadBalancer {
			return f, ""
		}
		if !lb && f.DefaultIngressClass != "" {
			return f, f.DefaultIngressClass
		}
	}
	return nil, ""
}

// Counterparts takes a feature on a cluster of one platform and gives back the rows that stand for it on another, in the table's order
// those are the row itself when it runs on any platform, the rows its entry for the target names, and the target's rows whose entry for the source names it, none of them retired
// its nil when the feature is the target's own or another platform's, since then it isnt what moves between the two
func (m *Map) Counterparts(f *Feature, from, to platform.Distribution) []*Feature {
	// checking if the feature runs on the source, its own platform's or any, if not theres nothing to pair
	if f.Platform != AnyPlatform && f.Platform != string(from) {
		return nil
	}
	named := map[string]bool{}
	// checking if it runs on any platform, if so its its own counterpart
	if f.Platform == AnyPlatform {
		named[f.Name] = true
	}
	// collecting the rows its entry for the target names
	for _, n := range f.On[to].Features {
		named[n] = true
	}
	var out []*Feature
	// going through the rows in the table's order, keeping those named and the target's rows that name it back
	for i := range m.Features {
		g := &m.Features[i]
		// checking if the row runs on the target and still works, a row of another platform or a retired one cant stand for it there
		if (g.Platform != AnyPlatform && g.Platform != string(to)) || g.Retired != "" {
			continue
		}
		// checking if the row is named, or names the feature in its entry for the source
		if named[g.Name] || slices.Contains(g.On[from].Features, f.Name) {
			out = append(out, g)
		}
	}
	return out
}

// readFeatures reads the embedded features.yaml and gives back its rows
func readFeatures() ([]Feature, error) {
	b, err := files.ReadFile("features.yaml")
	if err != nil {
		return nil, err
	}
	var t featureTable
	// parsing strictly so a misspelled key fails instead of being ignored
	if err := yaml.UnmarshalStrict(b, &t); err != nil {
		return nil, fmt.Errorf("features.yaml: %w", err)
	}
	return t.Features, nil
}

// checkFeatures takes the table's rows and gives back their problems
// every row is named once, has a category, a platform and a title, kinds written kind.group in one row only, and an entry for each other platform, its own too when retired
// every entry has an equivalent or says what to run instead, every gap says something about the row's own kinds, and every row it pairs with is the target's or any
//
//revive:disable-next-line:cognitive-complexity one independent rule per field, clearest in one place
func checkFeatures(fs []Feature) []string {
	var errs []string
	names := map[string]bool{}
	kindOf := map[string]string{}
	// each class's row, by ingress or load balancer and the class, a class names one controller
	classOf := map[string]string{}
	// each row's platform by name, for the rows an entry pairs with
	platformOf := map[string]string{}
	// the row serving an Ingress or a Service naming no class, by the platform, one at most
	noClassOf := map[string]string{}
	// each workload identity's row, one at most
	identityOf := map[string]string{}
	for _, f := range fs {
		platformOf[f.Name] = f.Platform
	}
	for _, f := range fs {
		w := "features.yaml: " + f.Name
		bad := func(format string, args ...any) { errs = append(errs, w+": "+fmt.Sprintf(format, args...)) }
		switch {
		case f.Name == "" || f.Title == "":
			bad("needs a name and a title")
		case names[f.Name]:
			bad("listed twice")
		}
		names[f.Name] = true
		if !slices.Contains(featureCategories, f.Category) {
			bad("category is %q, which must be one of %s", f.Category, strings.Join(featureCategories, ", "))
		}
		// the platforms the row needs an entry for, every one for a feature on any, the others for a platform's own, and its own too once its retired
		var want []platform.Distribution
		switch {
		case f.Platform == AnyPlatform:
			want = slices.Clone(featurePlatforms)
		case slices.Contains(featurePlatforms, platform.Distribution(f.Platform)):
			for _, d := range featurePlatforms {
				if string(d) != f.Platform || f.Retired != "" {
					want = append(want, d)
				}
			}
		default:
			bad("platform is %q, which must be %s or %s", f.Platform, AnyPlatform, join(dists(featurePlatforms), "or"))
		}
		if f.Platform == AnyPlatform && f.Retired != "" {
			bad("a feature on %s can't be retired", AnyPlatform)
		}
		slices.Sort(want)
		if got := slices.Sorted(maps.Keys(f.On)); want != nil && !slices.Equal(got, want) {
			bad("targets has %s, it needs %s", join(dists(got), "and"), join(dists(want), "and"))
		}
		for _, k := range f.Kinds {
			kind, group, ok := strings.Cut(k, ".")
			if !ok || kind == "" || group == "" || strings.ToUpper(kind[:1]) != kind[:1] {
				bad("kind %q must be written kind.group, like PodMonitoring.monitoring.googleapis.com", k)
			}
			// checking if another row has the kind, if so an object would show two features
			if other, dup := kindOf[k]; dup {
				bad("kind %s is also %s's", k, other)
			}
			kindOf[k] = f.Name
		}
		// checking each class the row serves, which must be named once, the controller serving it on the row's platform
		for _, c := range append(prefixed("ingress class ", f.IngressClasses), prefixed("load balancer class ", f.LoadBalancerClasses)...) {
			if other, dup := classOf[c]; dup {
				bad("%s is also %s's", c, other)
			}
			classOf[c] = f.Name
		}
		// checking the default class the row serves, one of its own, and that no other row of the platform serves one naming none too
		if f.DefaultIngressClass != "" && !slices.Contains(f.IngressClasses, f.DefaultIngressClass) {
			bad("defaultIngressClass %s isn't one of its ingressClasses", f.DefaultIngressClass)
		}
		// checking the workload identity that shows the row, which must show one row only, an identity row's
		if f.WorkloadIdentity != "" {
			if other, dup := identityOf[f.WorkloadIdentity]; dup {
				bad("workload identity %s is also %s's", f.WorkloadIdentity, other)
			}
			identityOf[f.WorkloadIdentity] = f.Name
			if f.Category != "identity" {
				bad("workloadIdentity needs category identity")
			}
		}
		// a row serving a Service naming no class is load balancing, AKS's has no class of its own
		if f.DefaultLoadBalancer && f.Category != "load-balancing" {
			bad("defaultLoadBalancer needs category load-balancing")
		}
		for _, d := range []struct {
			what string
			on   bool
		}{{"an Ingress", f.DefaultIngressClass != ""}, {"a Service", f.DefaultLoadBalancer}} {
			if !d.on {
				continue
			}
			what, k := d.what, f.Platform+" "+d.what
			if f.Platform == AnyPlatform {
				bad("a feature on %s can't serve %s naming no class, that's a platform's own controller", AnyPlatform, what)
			}
			if other, dup := noClassOf[k]; dup {
				bad("%s naming no class on %s is also served by %s", what, f.Platform, other)
			}
			noClassOf[k] = f.Name
		}
		for _, d := range slices.Sorted(maps.Keys(f.On)) {
			e := f.On[d]
			if e.Equivalent == "" && e.Instead == "" {
				bad("targets %s needs an equivalent or what to run instead", d)
			}
			// checking if the entry's Gateways equivalent and the row's gateway classes go together, one without the other says nothing
			if (e.Gateways == "") != (len(f.GatewayClasses) == 0) {
				bad("targets %s, gateways goes with the row's gatewayClasses, each needs the other", d)
			}
			for _, g := range e.Lost {
				if g.What == "" || strings.HasSuffix(g.What, ".") {
					bad("targets %s, every lost entry needs what, without a closing period", d)
				}
				for _, k := range g.Kinds {
					// checking if its one of the row's kinds, or its Gateways for a row with gateway classes
					if !slices.Contains(f.Kinds, k) && (k != GatewayKind || len(f.GatewayClasses) == 0) {
						bad("targets %s, a lost entry names kind %s, which isn't one of the feature's", d, k)
					}
				}
				// invoking checkGate for the entry's version gate, its defined in pkg/capability/version.go
				if msg := g.checkGate(); msg != "" {
					bad("targets %s, %s", d, msg)
				}
			}
			// checking each row it pairs with, which must be a row of the target or any and not the row itself
			for _, n := range e.Features {
				p, ok := platformOf[n]
				switch {
				case !ok:
					bad("targets %s, features names %s, which isn't a row", d, n)
				case n == f.Name:
					bad("targets %s, features names the row itself", d)
				case p != AnyPlatform && p != string(d):
					bad("targets %s, features names %s, which is %s's", d, n, p)
				}
			}
		}
	}
	return errs
}

// prefixed gives back each value with the prefix before it
func prefixed(prefix string, vs []string) []string {
	out := make([]string, len(vs))
	for i, v := range vs {
		out[i] = prefix + v
	}
	return out
}

// dists gives back distributions as strings
func dists(ds []platform.Distribution) []string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = string(d)
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

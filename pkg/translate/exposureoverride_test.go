// tests that a target profile can't make a Service or Ingress more public than the source without a decision, whether by objects set or by its ingress classes, and that a value the target can't read as an exposure stops the translation

package translate

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// overrideFeature is the decision for the shop/web Service
const overrideFeature = ExposureOverrideFeature + "Service/shop/web"

// webService gives back the shop/web Service of a type, with annotations
func webService(t *testing.T, typ string, ann map[string]string) *unstructured.Unstructured {
	t.Helper()
	o := u(t, "apiVersion: v1\nkind: Service\nmetadata: {name: web, namespace: shop}\nspec: {type: "+typ+", ports: [{port: 80}]}")
	if len(ann) > 0 {
		o.SetAnnotations(ann)
	}
	return o
}

// setProfile gives back a profile for platform to whose objects part sets each path on Service/shop/web
func setProfile(t *testing.T, to platform.Distribution, set map[string]string) *targetprofile.Profile {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "target:\n  platform: %s\n", to)
	if len(set) > 0 {
		b.WriteString("objects:\n  Service/shop/web:\n    set:\n")
	}
	for _, k := range slices.Sorted(maps.Keys(set)) {
		fmt.Fprintf(&b, "      %s: %q\n", k, set[k])
	}
	return profile(t, b.String())
}

// answer translates again with one decision chosen, through translate-decisions.yaml as a person answers it
func answer(t *testing.T, objs []*unstructured.Unstructured, from, to platform.Distribution, src Source, r *Result, feature, choose string) *Result {
	t.Helper()
	ds := slices.Clone(r.Decisions)
	i := slices.IndexFunc(ds, func(d Decision) bool { return d.Feature == feature })
	if i < 0 {
		t.Fatalf("no %s decision: %+v", feature, ds)
	}
	ds[i].Choose = choose
	dir := t.TempDir()
	if err := WriteDecisions(dir, ds); err != nil {
		t.Fatal(err)
	}
	back, err := ReadDecisions(dir)
	if err != nil {
		t.Fatalf("reading %s choosing %s: %v", feature, choose, err)
	}
	out, err := Translate(objs, from, to, load(t), back, src)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// builtService gives back what the target cloud builds for the translated shop/web Service, by the oracle in exposure_invariant_test.go
func builtService(t *testing.T, o *unstructured.Unstructured, r *Result, to platform.Distribution) string {
	t.Helper()
	p := patchFor(r, "Service", "web")
	if p != nil && p.Delete {
		return builtNone
	}
	var ops []Op
	if p != nil {
		ops = p.Ops
	}
	out, err := render(o.Object, ops)
	if err != nil {
		t.Fatal(err)
	}
	ou := &unstructured.Unstructured{Object: out}
	if typ, _, _ := unstructured.NestedString(out, "spec", "type"); typ != "LoadBalancer" {
		return builtNone
	}
	cls, _, _ := unstructured.NestedString(out, "spec", "loadBalancerClass")
	ann := ou.GetAnnotations()
	if ann == nil {
		ann = map[string]string{}
	}
	return builds(to, lbService{ann: ann, class: cls, comps: targetComponents[to]})
}

// check that each way the profile could make the shop/web Service public, an objects set of a public scheme on an internal Service and a set of type LoadBalancer on a ClusterIP one, asks with no default, and that keep-source builds it internal and accept-public public
func TestExposureOverrideService(t *testing.T) {
	cases := []struct {
		name     string
		from, to platform.Distribution
		typ      string
		ann      map[string]string
		set      map[string]string
	}{
		{"objects set internet-facing on an internal Service", platform.AKS, platform.EKS, "LoadBalancer", map[string]string{azInternal: "true"}, map[string]string{"metadata.annotations." + awsScheme: "internet-facing"}},
		{"objects set External on an internal Service", platform.EKS, platform.GKE, "LoadBalancer", map[string]string{awsScheme: "internal"}, map[string]string{"metadata.annotations." + gkeType: "External"}},
		{"objects set type LoadBalancer on a ClusterIP Service", platform.EKS, platform.GKE, "ClusterIP", nil, map[string]string{"spec.type": "LoadBalancer"}},
		{"objects set type LoadBalancer on a ClusterIP Service to AKS", platform.GKE, platform.AKS, "ClusterIP", nil, map[string]string{"spec.type": "LoadBalancer"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			objs := []*unstructured.Unstructured{webService(t, c.typ, c.ann)}
			src := Source{Profile: setProfile(t, c.to, c.set)}
			r, err := Translate(objs, c.from, c.to, load(t), nil, src)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(r.Undecided(), func(d Decision) bool { return d.Feature == overrideFeature })
			if i < 0 {
				t.Fatalf("no %s decision: %+v", overrideFeature, r.Decisions)
			}
			d := r.Undecided()[i]
			if d.Default != "" || !slices.Equal(d.Options, []string{KeepSource, AcceptPublic}) {
				t.Errorf("decision %+v, want keep-source or accept-public with no default", d)
			}
			// --unmatched answers it only with keep-source, never accept-public
			if d.Unmatched(LeaveOut) != "" || d.Unmatched(KeepSource) != KeepSource {
				t.Errorf("--unmatched answers it %q and %q", d.Unmatched(LeaveOut), d.Unmatched(KeepSource))
			}
			if got := builtService(t, objs[0], answer(t, objs, c.from, c.to, src, r, overrideFeature, KeepSource), c.to); got != builtInternal {
				t.Errorf("keep-source: %s builds %s, want internal", c.to, got)
			}
			if got := builtService(t, objs[0], answer(t, objs, c.from, c.to, src, r, overrideFeature, AcceptPublic), c.to); got != builtPublic {
				t.Errorf("accept-public: %s builds %s, want public", c.to, got)
			}
		})
	}
}

// check that a profile ingress class that makes an internal Ingress public asks, gce named as GKE's internal class, and keep-source writes GKE's own internal class
func TestExposureOverrideIngressClass(t *testing.T) {
	ing := u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop, annotations: {alb.ingress.kubernetes.io/scheme: internal}}\nspec: {ingressClassName: alb, rules: [{host: shop.acme.com}]}")
	cls := u(t, `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: alb}, spec: {controller: ingress.k8s.aws/alb}}`)
	objs := []*unstructured.Unstructured{cls, ing}
	src := Source{Profile: profile(t, "target:\n  platform: gke\n  ingress: {internalClass: gce}\n")}
	r, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, src)
	if err != nil {
		t.Fatal(err)
	}
	const feature = ExposureOverrideFeature + "Ingress/shop/shop"
	if !slices.ContainsFunc(r.Undecided(), func(d Decision) bool { return d.Feature == feature }) {
		t.Fatalf("no %s decision: %+v", feature, r.Decisions)
	}
	kept := answer(t, objs, platform.EKS, platform.GKE, src, r, feature, KeepSource)
	out, err := render(ing.Object, patchFor(kept, "Ingress", "shop").Ops)
	if err != nil {
		t.Fatal(err)
	}
	if got := (&unstructured.Unstructured{Object: out}).GetAnnotations()["kubernetes.io/ingress.class"]; got != "gce-internal" {
		t.Errorf("keep-source writes class %q, want gce-internal", got)
	}
	public := answer(t, objs, platform.EKS, platform.GKE, src, r, feature, AcceptPublic)
	out, _ = render(ing.Object, patchFor(public, "Ingress", "shop").Ops)
	if got := (&unstructured.Unstructured{Object: out}).GetAnnotations()["kubernetes.io/ingress.class"]; got != "gce" {
		t.Errorf("accept-public writes class %q, want gce", got)
	}
	// the profile naming GKE's real internal class asks nothing
	r, err = Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{Profile: profile(t, "target:\n  platform: gke\n  ingress: {internalClass: gce-internal}\n")})
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(r.Decisions, func(d Decision) bool { return strings.HasPrefix(d.Feature, ExposureOverrideFeature) }) {
		t.Errorf("gce-internal asked: %+v", r.Decisions)
	}
}

// check that a value the target can't read as an exposure stops the translation, naming the value and the spellings the target reads, whatever the source was
func TestExposureValueUnreadable(t *testing.T) {
	cases := []struct {
		name     string
		from, to platform.Distribution
		ann      map[string]string
		key, v   string
		accepted []string
	}{
		{"AKS yes", platform.EKS, platform.AKS, map[string]string{awsScheme: "internal"}, azInternal, "yes", []string{`"true"`, `"false"`}},
		{"GKE Internel", platform.EKS, platform.GKE, map[string]string{awsScheme: "internal"}, gkeType, "Internel", []string{`"Internal"`, `"External"`}},
		{"EKS banana", platform.AKS, platform.EKS, map[string]string{azInternal: "true"}, awsScheme, "banana", []string{`"internal"`, `"internet-facing"`}},
		{"AKS yes on a public source", platform.EKS, platform.AKS, map[string]string{awsScheme: "internet-facing"}, azInternal, "yes", []string{`"true"`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Translate([]*unstructured.Unstructured{webService(t, "LoadBalancer", c.ann)}, c.from, c.to, load(t), nil, Source{Profile: setProfile(t, c.to, map[string]string{"metadata.annotations." + c.key: c.v})})
			if err == nil {
				t.Fatal("translated, want it stopped")
			}
			for _, want := range append([]string{c.key, `"` + c.v + `"`}, c.accepted...) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q doesn't name %s", err, want)
				}
			}
		})
	}
}

// check that the profile asks nothing when the Service stays as exposed as the source: an internal one kept internal, a public one set public, and a harmless set
func TestExposureOverrideQuiet(t *testing.T) {
	cases := []struct {
		name     string
		from, to platform.Distribution
		typ      string
		ann, set map[string]string
	}{
		{"internal kept internal", platform.AKS, platform.EKS, "LoadBalancer", map[string]string{azInternal: "true"}, map[string]string{"metadata.annotations." + awsScheme: "internal"}},
		{"internal with another annotation", platform.AKS, platform.GKE, "LoadBalancer", map[string]string{azInternal: "true"}, map[string]string{"metadata.annotations.example.com/team": "shop"}},
		{"public source set public", platform.AKS, platform.EKS, "LoadBalancer", map[string]string{azInternal: "false"}, map[string]string{"metadata.annotations." + awsScheme: "internet-facing"}},
		{"ClusterIP set internal LoadBalancer", platform.EKS, platform.GKE, "ClusterIP", nil, map[string]string{"spec.type": "LoadBalancer", "metadata.annotations." + gkeType: "Internal"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := Translate([]*unstructured.Unstructured{webService(t, c.typ, c.ann)}, c.from, c.to, load(t), nil, Source{Profile: setProfile(t, c.to, c.set)})
			if err != nil {
				t.Fatal(err)
			}
			if u := r.Undecided(); len(u) > 0 {
				t.Errorf("asked: %+v", u)
			}
		})
	}
}

// check that among 51 internal Services moving to GKE, the one the profile makes public is the only one asked about
func TestExposureOverrideVolume(t *testing.T) {
	var objs []*unstructured.Unstructured
	for i := range 51 {
		o := webService(t, "LoadBalancer", map[string]string{awsScheme: "internal"})
		o.SetName(fmt.Sprintf("web-%02d", i))
		objs = append(objs, o)
	}
	prof := profile(t, "target:\n  platform: gke\nobjects:\n  Service/shop/web-07:\n    set:\n      metadata.annotations."+gkeType+": External\n")
	r, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	if u := r.Undecided(); len(u) != 1 || u[0].Feature != ExposureOverrideFeature+"Service/shop/web-07" {
		t.Errorf("decisions %+v, want only Service/shop/web-07's", u)
	}
}

// check that an answers file carrying keep-source or accept-public for the override reads back, and a choice it doesn't offer is refused
func TestExposureOverrideAnswers(t *testing.T) {
	for _, c := range []string{KeepSource, AcceptPublic} {
		dir := t.TempDir()
		body := "- feature: " + overrideFeature + "\n  what: shop/web\n  options: [keep-source, accept-public]\n  choose: " + c + "\n"
		if err := os.WriteFile(filepath.Join(dir, DecisionsFile), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		ds, err := ReadDecisions(dir)
		if err != nil || len(ds) != 1 || ds[0].Choose != c {
			t.Errorf("choosing %s: %+v, %v", c, ds, err)
		}
	}
	dir := t.TempDir()
	if err := WriteDecisions(dir, []Decision{{Feature: overrideFeature, What: "shop/web", Options: []string{KeepSource, AcceptPublic}, Choose: External}}); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadDecisions(dir); err == nil {
		t.Error("external read back for the override, want it refused")
	}
}

// check that SetDrift's own output never asks the override, over the golden case and every pair of round-trip clusters, where the source's exposure is kept
func TestExposureOverrideNotOnOwnOutput(t *testing.T) {
	m := load(t)
	asked := func(r *Result) []string {
		var out []string
		for _, d := range r.Decisions {
			if strings.HasPrefix(d.Feature, ExposureOverrideFeature) {
				out = append(out, d.Feature)
			}
		}
		return out
	}
	for src, from := range map[string]platform.Distribution{"aks": platform.AKS, "gke": platform.GKE} {
		r, err := Translate(goldenObjects(t, src), from, platform.EKS, m, goldenDecisions(t, src), Source{Region: "eastus2", Profile: goldenProfile(t, src)})
		if err != nil {
			t.Fatal(err)
		}
		if a := asked(r); len(a) > 0 {
			t.Errorf("golden %s asked %v", src, a)
		}
	}
	for _, home := range lbClouds {
		objs := cluster(t, home)
		for _, away := range lbClouds {
			src := Source{}
			if away == home {
				src.Profile = homeProfile(t, objs, home)
			}
			for _, mode := range []string{"", ModeTargetDefaults} {
				src.Mode = mode
				r, err := Translate(objs, home, away, m, nil, src)
				if err != nil {
					t.Fatalf("%s to %s, mode %q: %v", home, away, mode, err)
				}
				if a := asked(r); len(a) > 0 {
					t.Errorf("%s to %s, mode %q asked %v", home, away, mode, a)
				}
			}
		}
	}
}

// check that over Services built at random, with objects set writing random exposure values and types, a translation builds a public load balancer only when the source is positively public or a person chose public, external or accept-public
func TestExposureNeverPublicFromProfile(t *testing.T) {
	m := load(t)
	r := rand.New(rand.NewPCG(2026, 1230))
	settings := map[platform.Distribution][]string{}
	for _, d := range lbClouds {
		settings[d] = settingsOf(m, d)
	}
	pick := func(xs []string) string { return xs[r.IntN(len(xs))] }
	seen := map[string]int{}
	for i := range 80 {
		s := generate(r, settings)
		typ := "LoadBalancer"
		// a ClusterIP Service with no class, about one in five, which a set of its type may make a load balancer
		if s.class == "" && r.IntN(5) == 0 {
			typ = "ClusterIP"
		}
		set := map[string]string{}
		for _, k := range exposureKeys {
			if r.IntN(4) == 0 {
				set["metadata.annotations."+k.key] = pick(k.values)
			}
		}
		if r.IntN(4) == 0 {
			set["spec.type"] = "LoadBalancer"
		}
		for _, from := range lbClouds {
			for _, to := range lbClouds {
				o := s.object()
				_ = unstructured.SetNestedField(o.Object, typ, "spec", "type")
				public := typ == "LoadBalancer" && positivelyPublic(from, s)
				src := Source{Components: s.comps.Names, ComponentsKnown: s.comps.Known}
				if len(set) > 0 || from == to {
					src.Profile = setProfile(t, to, set)
				}
				got := walkPublic(t, []*unstructured.Unstructured{o}, from, to, src, nil, false)
				seen[got]++
				if got == "public" && !public {
					t.Errorf("service %d, %s to %s, type %s, %s, set %v: public with no one choosing it", i, from, to, typ, s, set)
				}
			}
		}
	}
	for _, x := range []string{"public", "chosen", "safe", "stopped"} {
		if seen[x] < 20 {
			t.Errorf("only %d translations came out %s: %v", seen[x], x, seen)
		}
	}
	t.Logf("outcomes %v", seen)
}

// walkPublic translates and answers every open decision with each of its options, through translate-decisions.yaml, and gives back public when some path builds the Service public with no one choosing it, chosen when only a person's external or accept-public did, stopped when every path stopped, else safe
func walkPublic(t *testing.T, objs []*unstructured.Unstructured, from, to platform.Distribution, src Source, earlier []Decision, chose bool) string {
	t.Helper()
	r, err := Translate(objs, from, to, load(t), earlier, src)
	if err != nil {
		if strings.Contains(err.Error(), "can't be applied as written") {
			return "stopped"
		}
		t.Fatalf("%s to %s: %v", from, to, err)
	}
	if i := slices.IndexFunc(r.Decisions, func(d Decision) bool { return d.Choose == "" && d.Default == "" }); i >= 0 {
		d := r.Decisions[i]
		rank := map[string]int{"stopped": 0, "safe": 1, "chosen": 2, "public": 3}
		out := "stopped"
		dir := t.TempDir()
		for _, opt := range d.Options {
			ds := slices.Clone(r.Decisions)
			ds[i].Choose = opt
			if err := WriteDecisions(dir, ds); err != nil {
				t.Fatal(err)
			}
			back, err := ReadDecisions(dir)
			if err != nil {
				t.Fatal(err)
			}
			got := walkPublic(t, objs, from, to, src, back, chose || opt == External || opt == AcceptPublic || opt == Equivalent)
			if rank[got] > rank[out] {
				out = got
			}
		}
		return out
	}
	if builtService(t, objs[0], r, to) == builtPublic {
		if chose {
			return "chosen"
		}
		return "public"
	}
	return "safe"
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

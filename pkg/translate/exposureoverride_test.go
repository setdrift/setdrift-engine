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

	"setdrift.io/setdrift-engine/pkg/capability"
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
	return objProfile(t, to, "Service/shop/web", set)
}

// objProfile gives back a profile for platform to whose objects part sets each path on the object key names
func objProfile(t *testing.T, to platform.Distribution, key string, set map[string]string) *targetprofile.Profile {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "target:\n  platform: %s\n", to)
	if len(set) > 0 {
		fmt.Fprintf(&b, "objects:\n  %s:\n    set:\n", key)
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
	if err := WriteDecisions(dir, ds, nil); err != nil {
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
	// the target's components are unknown, the profile doesn't say them, so every controller that may serve it must build the same
	s := lbService{ann: ann, class: cls}
	if to == platform.EKS {
		if could := eksCould(s); slices.ContainsFunc(could, func(c string) bool { return c != could[0] }) {
			return builtUnsure
		}
	}
	return builds(to, s)
}

// builtUnsure is what the target builds when the controllers that may serve a Service build it differently, which counts as a failure, never as safe
const builtUnsure = "unsure"

// check that each way the profile could make the shop/web Service public, an objects set of a public scheme on an internal Service and a set of type LoadBalancer on a ClusterIP one, asks nothing and builds it internal, the source proving it internal
func TestExposureOverrideService(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
			objs := []*unstructured.Unstructured{webService(t, c.typ, c.ann)}
			src := Source{Profile: setProfile(t, c.to, c.set)}
			r, err := keptInternal(t, objs, c.from, c.to, src, overrideFeature)
			if err != nil {
				t.Fatal(err)
			}
			if got := builtService(t, objs[0], r, c.to); got != builtInternal {
				t.Errorf("%s builds %s, want internal", c.to, got)
			}
			if p := patchFor(r, "Service", "web"); p == nil || !slices.ContainsFunc(p.Why, func(w string) bool { return strings.Contains(w, "so it's never made public") }) {
				t.Errorf("why %+v", p)
			}
		})
	}
}

// check that a profile ingress class that makes an internal Ingress public, gce named as GKE's internal class, asks nothing and GKE's own internal class is written
func TestExposureOverrideIngressClass(t *testing.T) {
	t.Parallel()
	ing := u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop, annotations: {alb.ingress.kubernetes.io/scheme: internal}}\nspec: {ingressClassName: alb, rules: [{host: shop.acme.com}]}")
	cls := u(t, `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: alb}, spec: {controller: ingress.k8s.aws/alb}}`)
	objs := []*unstructured.Unstructured{cls, ing}
	src := Source{Profile: profile(t, "target:\n  platform: gke\n  ingress: {internalClass: gce}\n")}
	const feature = ExposureOverrideFeature + "Ingress/shop/shop"
	kept, err := keptInternal(t, objs, platform.EKS, platform.GKE, src, feature)
	if err != nil {
		t.Fatal(err)
	}
	if got := rendered(t, ing, kept).GetAnnotations()["kubernetes.io/ingress.class"]; got != "gce-internal" {
		t.Errorf("writes class %q, want gce-internal", got)
	}
	// the profile naming GKE's real internal class asks nothing
	r, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{Profile: profile(t, "target:\n  platform: gke\n  ingress: {internalClass: gce-internal}\n")})
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(r.Decisions, func(d Decision) bool { return strings.HasPrefix(d.Feature, ExposureOverrideFeature) }) {
		t.Errorf("gce-internal asked: %+v", r.Decisions)
	}
}

// check that a value the target can't read as an exposure stops the translation, naming the value and the spellings the target reads, whatever the source was
func TestExposureValueUnreadable(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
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
	t.Parallel()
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
			t.Parallel()
			r, err := Translate([]*unstructured.Unstructured{webService(t, c.typ, c.ann)}, c.from, c.to, load(t), nil, Source{Profile: setProfile(t, c.to, c.set)})
			if err != nil {
				t.Fatal(err)
			}
			// the load balancer class EKS's kinds of cluster differ on is asked apart from the exposure
			if u := slices.DeleteFunc(r.Undecided(), func(d Decision) bool { return d.Feature == LoadBalancerClassFeature }); len(u) > 0 {
				t.Errorf("asked: %+v", u)
			}
		})
	}
}

// check that among 51 internal Services moving to GKE, the one the profile makes public asks nothing and is kept internal, the others untouched
func TestExposureOverrideVolume(t *testing.T) {
	t.Parallel()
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
	if u := r.Undecided(); len(u) != 0 {
		t.Errorf("decisions %+v, want none", u)
	}
	for _, o := range objs {
		if got := rendered(t, o, r).GetAnnotations()[gkeType]; got != "Internal" {
			t.Errorf("%s written %s", o.GetName(), got)
		}
	}
}

// check that an answers file carrying keep-source or accept-public for the override reads back, and a choice it doesn't offer is refused
func TestExposureOverrideAnswers(t *testing.T) {
	t.Parallel()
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
	if err := WriteDecisions(dir, []Decision{{Feature: overrideFeature, What: "shop/web", Options: []string{KeepSource, AcceptPublic}, Choose: External}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadDecisions(dir); err == nil {
		t.Error("external read back for the override, want it refused")
	}
}

// check that SetDrift's own output never asks the override, over the golden case and every pair of round-trip clusters, where the source's exposure is kept
func TestExposureOverrideNotOnOwnOutput(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
				got := walkPublic(t, m, []*unstructured.Unstructured{o}, from, to, src, nil, false)
				seen[got]++
				if got == builtUnsure {
					t.Errorf("service %d, %s to %s, type %s, %s, set %v: the target's controllers may build it differently, with no one choosing it", i, from, to, typ, s, set)
				}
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

// walkPublic translates and answers every open decision with each of its options, through translate-decisions.yaml, and gives back public when some path builds the Service public with no one choosing it, unsure when the target's controllers may build it differently, chosen when only a person's external or accept-public did, stopped when every path stopped, else safe
func walkPublic(t *testing.T, m *capability.Map, objs []*unstructured.Unstructured, from, to platform.Distribution, src Source, earlier []Decision, chose bool) string {
	t.Helper()
	r, err := Translate(objs, from, to, m, earlier, src)
	if err != nil {
		if strings.Contains(err.Error(), "can't be applied as written") {
			return "stopped"
		}
		t.Fatalf("%s to %s: %v", from, to, err)
	}
	if i := slices.IndexFunc(r.Decisions, func(d Decision) bool { return d.Choose == "" && d.Default == "" }); i >= 0 {
		d := r.Decisions[i]
		rank := map[string]int{"stopped": 0, "safe": 1, "chosen": 2, "public": 3, builtUnsure: 4}
		out := "stopped"
		dir := t.TempDir()
		for _, opt := range d.Options {
			ds := slices.Clone(r.Decisions)
			ds[i].Choose = opt
			if err := WriteDecisions(dir, ds, nil); err != nil {
				t.Fatal(err)
			}
			back, err := ReadDecisions(dir)
			if err != nil {
				t.Fatal(err)
			}
			// no load balancer class is a person's choice of a controller that takes the Service by its annotations
			got := walkPublic(t, m, objs, from, to, src, back, chose || opt == External || opt == AcceptPublic || opt == Equivalent || d.Feature == LoadBalancerClassFeature && opt == NoLoadBalancerClass)
			if rank[got] > rank[out] {
				out = got
			}
		}
		return out
	}
	switch got := builtService(t, objs[0], r, to); {
	case chose && (got == builtPublic || got == builtUnsure):
		return "chosen"
	case got == builtPublic, got == builtUnsure:
		return got
	}
	return "safe"
}

// overridden translates and gives back the open exposure-override decision for an object, failing when there's none
func overridden(t *testing.T, objs []*unstructured.Unstructured, from, to platform.Distribution, src Source, feature string) *Result {
	t.Helper()
	r, err := Translate(objs, from, to, load(t), nil, src)
	if err != nil {
		t.Fatal(err)
	}
	// across clouds the decision defaults to keep-source, internal, within one it holds the translation for the answer
	i := slices.IndexFunc(r.Decisions, func(d Decision) bool { return d.Feature == feature })
	if i < 0 {
		t.Fatalf("no %s decision: %+v", feature, r.Decisions)
	}
	if want := map[bool]string{true: "", false: KeepSource}[from == to]; r.Decisions[i].Default != want {
		t.Fatalf("%s defaults to %q, want %q", feature, r.Decisions[i].Default, want)
	}
	return r
}

// keptInternal translates a source proven internal, or no load balancer, that the target profile would make public, and checks its exposure asks nothing, the target's internal setting written in its place
// it gives back the result and the stop, if keepInternal couldn't keep it internal
// refusedOut checks a result left an object the source proves internal out, with no stop, and a note naming the target profile's setting it refused
func refusedOut(t *testing.T, what string, r *Result, err error, kind, setting string) {
	t.Helper()
	if err != nil {
		t.Errorf("%s: %v, want it left out with nothing asked", what, err)
		return
	}
	if p := patchFor(r, kind, "shop"); kind != "" && (p == nil || !p.Delete) {
		t.Errorf("%s: %+v, want it left out", what, p)
	}
	if !slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, setting) && strings.Contains(n, "refused") }) {
		t.Errorf("%s: notes %v, want %s named as refused", what, r.Notes, setting)
	}
}

func keptInternal(t *testing.T, objs []*unstructured.Unstructured, from, to platform.Distribution, src Source, feature string) (*Result, error) {
	t.Helper()
	r, err := Translate(objs, from, to, load(t), nil, src)
	if r != nil && slices.ContainsFunc(r.Decisions, func(d Decision) bool { return d.Feature == feature }) {
		t.Fatalf("%s asked for a source proven internal: %+v", feature, r.Decisions)
	}
	return r, err
}

// rendered gives back an object as a result writes it
func rendered(t *testing.T, o *unstructured.Unstructured, r *Result) *unstructured.Unstructured {
	t.Helper()
	var ops []Op
	if p := patchFor(r, o.GetKind(), o.GetName()); p != nil {
		ops = p.Ops
	}
	out, err := render(o.Object, ops)
	if err != nil {
		t.Fatal(err)
	}
	return &unstructured.Unstructured{Object: out}
}

// check that within EKS an internal Service naming no class comes out internal under every controller that may serve it, the legacy provider included, which reads only aws-load-balancer-internal
// and that the profile making the controllers disagree asks
func TestExposureLegacyProvider(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		ann   map[string]string
		comps []string
	}{
		{"the legacy internal key", map[string]string{awsInternal: "true"}, nil},
		{"the scheme and legacy key under Auto Mode", map[string]string{awsScheme: "internal", awsInternal: "true"}, []string{autoModeName}},
		{"type external under the controller", map[string]string{eksType: "external"}, []string{lbcName}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			objs := []*unstructured.Unstructured{webService(t, "LoadBalancer", c.ann)}
			src := Source{Profile: setProfile(t, platform.EKS, nil), Components: c.comps, ComponentsKnown: true}
			r, err := Translate(objs, platform.EKS, platform.EKS, load(t), nil, src)
			if err != nil {
				t.Fatal(err)
			}
			if u := r.Undecided(); len(u) > 0 {
				t.Errorf("asked: %+v", u)
			}
			if got := builtService(t, objs[0], r, platform.EKS); got != builtInternal {
				t.Errorf("builds %s, want internal under every controller: %v", got, rendered(t, objs[0], r).GetAnnotations())
			}
		})
	}
	// type nlb hands it to the legacy provider, which reads aws-load-balancer-internal false as public, while the controller's webhook reads the scheme as internal
	objs := []*unstructured.Unstructured{webService(t, "LoadBalancer", map[string]string{eksType: "external"})}
	src := Source{Profile: setProfile(t, platform.EKS, map[string]string{"metadata.annotations." + eksType: "nlb", "metadata.annotations." + awsInternal: "false"}), Components: []string{lbcName}, ComponentsKnown: true}
	r, err := keptInternal(t, objs, platform.EKS, platform.EKS, src, overrideFeature)
	if err != nil {
		t.Fatal(err)
	}
	// the legacy provider's key is written with the scheme, so every controller builds it internal
	if got := builtService(t, objs[0], r, platform.EKS); got != builtInternal {
		t.Errorf("builds %s, want internal under every controller", got)
	}
}

// check that a class or Ingress controller the profile writes that isn't the target's own, on a source proven internal, asks nothing and, when the internal setting can't be read as internal, is left out with a note naming the refused setting, unless the source had it
func TestExposureOverrideUnknownController(t *testing.T) {
	t.Parallel()
	svc := []*unstructured.Unstructured{webService(t, "LoadBalancer", map[string]string{azInternal: "true"})}
	r, err := keptInternal(t, svc, platform.AKS, platform.EKS, Source{Profile: setProfile(t, platform.EKS, map[string]string{"spec.loadBalancerClass": "acme.com/public-lb"})}, overrideFeature)
	refusedOut(t, "Service class", r, err, "", "objects.Service/shop/web")
	ing := []*unstructured.Unstructured{u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop, annotations: {kubernetes.io/ingress.class: gce-internal}}\nspec: {rules: [{host: shop.acme.com}]}")}
	r, err = keptInternal(t, ing, platform.GKE, platform.EKS, Source{Profile: objProfile(t, platform.EKS, "Ingress/shop/shop", map[string]string{"spec.ingressClassName": "nginx"})}, ExposureOverrideFeature+"Ingress/shop/shop")
	refusedOut(t, "Ingress class", r, err, "Ingress", "objects.Ingress/shop/shop")
	// a self-managed nginx Ingress comes over as it is, asking nothing
	own := []*unstructured.Unstructured{u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop}\nspec: {ingressClassName: nginx, rules: [{host: shop.acme.com}]}")}
	r, err = Translate(own, platform.GKE, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(r.Decisions, func(d Decision) bool { return strings.HasPrefix(d.Feature, ExposureOverrideFeature) }) {
		t.Errorf("nginx kept asked: %+v", r.Decisions)
	}
}

// check that an internal Gateway the profile moves to a public class, or one SetDrift doesn't know, asks nothing and gets GKE's internal class, and on a target with no internal class is left out
func TestExposureOverrideGateway(t *testing.T) {
	t.Parallel()
	gw := u(t, "apiVersion: gateway.networking.k8s.io/v1\nkind: Gateway\nmetadata: {name: shop, namespace: shop}\nspec: {gatewayClassName: gke-l7-rilb, listeners: [{name: http, port: 80, protocol: HTTP}]}")
	objs := []*unstructured.Unstructured{gw}
	const feature = ExposureOverrideFeature + "Gateway/shop/shop"
	classOf := func(r *Result) string {
		c, _, _ := unstructured.NestedString(rendered(t, gw, r).Object, "spec", "gatewayClassName")
		return c
	}
	for _, cls := range []string{"gke-l7-global-external-managed", "acme-gateway"} {
		src := Source{Profile: objProfile(t, platform.GKE, "Gateway/shop/shop", map[string]string{"spec.gatewayClassName": cls})}
		r, err := keptInternal(t, objs, platform.GKE, platform.GKE, src, feature)
		if err != nil {
			t.Fatal(err)
		}
		if got := classOf(r); got != "gke-l7-rilb" {
			t.Errorf("%s writes %s, want gke-l7-rilb", cls, got)
		}
	}
	src := Source{Profile: objProfile(t, platform.EKS, "Gateway/shop/shop", map[string]string{"spec.gatewayClassName": "acme-gateway"})}
	r, err := keptInternal(t, objs, platform.GKE, platform.EKS, src, feature)
	if err != nil {
		t.Fatal(err)
	}
	if p := patchFor(r, "Gateway", "shop"); p == nil || !p.Delete {
		t.Errorf("on EKS: %+v, want it left out", p)
	}
	// another platform's class built nothing on the source, and its why says so
	src = Source{Profile: objProfile(t, platform.GKE, "Gateway/shop/shop", map[string]string{"spec.gatewayClassName": "gke-l7-global-external-managed"})}
	r, err = keptInternal(t, objs, platform.EKS, platform.GKE, src, feature)
	if err != nil {
		t.Fatal(err)
	}
	if p := patchFor(r, "Gateway", "shop"); p == nil || !slices.ContainsFunc(p.Why, func(w string) bool { return strings.Contains(w, "not a load balancer on the source") }) || classOf(r) != "gke-l7-rilb" {
		t.Errorf("%+v doesn't say it built nothing on the source", p)
	}
	// a Gateway kept on its class, or an internal one moved to another internal class, asks nothing
	for _, src := range []Source{{}, {Profile: objProfile(t, platform.GKE, "Gateway/shop/shop", map[string]string{"spec.gatewayClassName": "gke-l7-rilb-mc"})}} {
		to := platform.GKE
		r, err := Translate(objs, platform.EKS, to, load(t), nil, src)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(r.Decisions, func(d Decision) bool { return strings.HasPrefix(d.Feature, ExposureOverrideFeature) }) {
			t.Errorf("asked: %+v", r.Decisions)
		}
	}
}

// check that a set of a class that may build the other exposure, unreadable or kept, is never taken as safe
func TestExposureOverrideClassSet(t *testing.T) {
	t.Parallel()
	// the Load Balancer Controller's class reads the scheme and the legacy key, which disagree, so it can't be read as internal
	objs := []*unstructured.Unstructured{webService(t, "LoadBalancer", map[string]string{azInternal: "true"})}
	r, err := keptInternal(t, objs, platform.AKS, platform.EKS, Source{Profile: setProfile(t, platform.EKS, map[string]string{"spec.loadBalancerClass": "service.k8s.aws/nlb", "metadata.annotations." + awsInternal: "false"})}, overrideFeature)
	if err != nil {
		t.Fatal(err)
	}
	if got := builtService(t, objs[0], r, platform.EKS); got != builtInternal {
		t.Errorf("nlb builds %s", got)
	}
	// GKE's l4-regional-external decides alone, so it's moved to its counterpart, l4-regional-internal
	objs = []*unstructured.Unstructured{webService(t, "LoadBalancer", map[string]string{awsScheme: "internal"})}
	src := Source{Profile: setProfile(t, platform.GKE, map[string]string{"spec.loadBalancerClass": "networking.gke.io/l4-regional-external"})}
	kept, err := keptInternal(t, objs, platform.EKS, platform.GKE, src, overrideFeature)
	if err != nil {
		t.Fatal(err)
	}
	if c, _, _ := unstructured.NestedString(rendered(t, objs[0], kept).Object, "spec", "loadBalancerClass"); c != "networking.gke.io/l4-regional-internal" {
		t.Errorf("writes class %q, want networking.gke.io/l4-regional-internal", c)
	}
	if got := builtService(t, objs[0], kept, platform.GKE); got != builtInternal {
		t.Errorf("builds %s", got)
	}
}

// check that an internal Ingress the profile makes public through its IngressClassParams is left out, asking nothing, the params' scheme winning over the internal annotation written, with a note naming the refused params
// and that an ALB scheme the controller can't read stops the translation
func TestExposureOverrideIngressParams(t *testing.T) {
	t.Parallel()
	objs := []*unstructured.Unstructured{
		u(t, "apiVersion: networking.k8s.io/v1\nkind: IngressClass\nmetadata: {name: alb}\nspec: {controller: ingress.k8s.aws/alb, parameters: {apiGroup: elbv2.k8s.aws, kind: IngressClassParams, name: shop}}"),
		u(t, "apiVersion: elbv2.k8s.aws/v1beta1\nkind: IngressClassParams\nmetadata: {name: shop}\nspec: {scheme: internal}"),
		u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop, annotations: {alb.ingress.kubernetes.io/scheme: internal}}\nspec: {ingressClassName: alb, rules: [{host: shop.acme.com}]}"),
	}
	const feature = ExposureOverrideFeature + "Ingress/shop/shop"
	src := Source{Profile: objProfile(t, platform.EKS, "IngressClassParams/shop", map[string]string{"spec.scheme": "internet-facing"})}
	r, err := keptInternal(t, objs, platform.EKS, platform.EKS, src, feature)
	refusedOut(t, "params", r, err, "Ingress", "objects.IngressClassParams/shop")
	src = Source{Profile: objProfile(t, platform.EKS, "Ingress/shop/shop", map[string]string{"metadata.annotations.alb.ingress.kubernetes.io/scheme": "Internal"})}
	if _, err := Translate(objs, platform.EKS, platform.EKS, load(t), nil, src); err == nil || !strings.Contains(err.Error(), `"Internal"`) {
		t.Errorf("scheme Internal: %v, want it stopped naming the value", err)
	}
}

// check that on GKE, which reads the class annotation, an Ingress the profile leaves with spec.ingressClassName beside the annotation stops, the API server refuses it
func TestExposureIngressClassConflict(t *testing.T) {
	t.Parallel()
	objs := []*unstructured.Unstructured{
		u(t, "apiVersion: networking.k8s.io/v1\nkind: IngressClass\nmetadata: {name: alb}\nspec: {controller: ingress.k8s.aws/alb}"),
		u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop, annotations: {alb.ingress.kubernetes.io/scheme: internal}}\nspec: {ingressClassName: alb, rules: [{host: shop.acme.com}]}"),
	}
	src := Source{Profile: objProfile(t, platform.GKE, "Ingress/shop/shop", map[string]string{"spec.ingressClassName": "gce"})}
	if _, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, src); err == nil || !strings.Contains(err.Error(), "API server refuses") {
		t.Errorf("%v, want it stopped", err)
	}
}

// check that keep-source on GKE, which reads the class annotation, takes out a spec.ingressClassName the profile wrote, the API server refusing the two together
func TestExposureKeepSourceIngressClassName(t *testing.T) {
	t.Parallel()
	ing := u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop}\nspec: {ingressClassName: nginx, rules: [{host: shop.acme.com}]}")
	objs := []*unstructured.Unstructured{ing}
	const feature = ExposureOverrideFeature + "Ingress/shop/shop"
	src := Source{Profile: objProfile(t, platform.GKE, "Ingress/shop/shop", map[string]string{"spec.ingressClassName": "gce"})}
	r := overridden(t, objs, platform.EKS, platform.GKE, src, feature)
	out := rendered(t, ing, answer(t, objs, platform.EKS, platform.GKE, src, r, feature, KeepSource))
	if n, named, _ := unstructured.NestedString(out.Object, "spec", "ingressClassName"); named {
		t.Errorf("keep-source leaves spec.ingressClassName %q", n)
	}
	if got := out.GetAnnotations()[ingressClassAnnotation]; got != "gce-internal" {
		t.Errorf("keep-source writes class %q, want gce-internal", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

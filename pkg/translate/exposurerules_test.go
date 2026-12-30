// tests every internal spelling and class in the platforms' rule tables, from each cloud to each cloud, and each exposure path that leaves the source's exposure undecided

package translate

import (
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// the property these tables test: no translated Service, Ingress or Gateway is more public than the source builds it, and none the source builds public is made private, unless a person decided
// every case is read from the platforms' rule tables, so a spelling, class or type added to a platform's YAML is tested with no change here

// modes are every --mode, match first
var modes = []string{"", ModeTargetDefaults, ModeSourceFloor}

// variants gives back a value as written and the other ways a person may write the same meaning, upper, lower and title case, a stray space, newline or tab, misspelled with two letters swapped or the last left off, and empty
// a bool's true and false come in their other spellings too, True, TRUE, 1 and yes, which some readers take and others don't
func variants(v string) []string {
	out := []string{v, strings.ToUpper(v), strings.ToLower(v), strings.ToUpper(v[:min(1, len(v))]) + v[min(1, len(v)):], " " + v, v + " ", v + "\n", "\t" + v, ""}
	if len(v) > 2 {
		out = append(out, v[:1]+v[2:3]+v[1:2]+v[3:], v[:len(v)-1])
	}
	switch v {
	case "true":
		out = append(out, "1", "yes", "on", "t")
	case "false":
		out = append(out, "0", "no", "off", "f")
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// targetSets gives back the profile sets that may change a Service's exposure on cloud to, every value and near spelling of each of its exposure keys and its type key, and a value no key reads
func targetSets(m *capability.Map, to platform.Distribution) []map[string]string {
	lb := m.For(to).Translate.LoadBalancer
	var out []map[string]string
	for _, k := range lb.ExposureKeys() {
		for _, v := range append(append(slices.Clone(k.InternalValues), k.ExternalValues...), "yes") {
			for _, vv := range variants(v) {
				out = append(out, map[string]string{"metadata.annotations." + k.Annotation: vv})
			}
		}
	}
	if lb.Types != nil {
		for _, ty := range lb.Types.Values {
			out = append(out, map[string]string{"metadata.annotations." + lb.Types.Annotation: ty.Value})
		}
	}
	for _, cls := range slices.Sorted(maps.Keys(lb.ClassDefaults)) {
		out = append(out, map[string]string{"spec.loadBalancerClass": cls})
	}
	return out
}

// annotationsForm gives back a copy of an object with no annotations, its map missing for 0, empty for 1 and null for 2
func annotationsForm(o *unstructured.Unstructured, form int) *unstructured.Unstructured {
	c := o.DeepCopy()
	md, _ := c.Object["metadata"].(map[string]any)
	switch form {
	case 1:
		md["annotations"] = map[string]any{}
	case 2:
		md["annotations"] = nil
	default:
		delete(md, "annotations")
	}
	return c
}

// walkAll translates and answers every open decision with each of its options, through translate-decisions.yaml, and gives back the worst outcome read reads off a final result
// public when a path builds it public with no one choosing it, unsure when the target's controllers may build it differently or can't be read, chosen when only a person's external, accept-public or equivalent did, stopped when every path stopped, else safe
func walkAll(t *testing.T, m *capability.Map, objs []*unstructured.Unstructured, from, to platform.Distribution, src Source, earlier []Decision, chose bool, read func(*Result) string) string {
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
		for _, opt := range d.Options {
			got := walkAll(t, m, objs, from, to, src, chosen(t, r, d.Feature, opt), chose || opt == External || opt == AcceptPublic || opt == Equivalent, read)
			if rank[got] > rank[out] {
				out = got
			}
		}
		return out
	}
	switch got := read(r); {
	case chose && (got == builtPublic || got == builtUnsure):
		return "chosen"
	case got == builtPublic, got == builtUnsure:
		return got
	}
	return "safe"
}

// internalServices gives back a Service for every internal value of every exposure key, every internal class default and every internal type default of cloud from's rule tables
func internalServices(m *capability.Map, from platform.Distribution) []lbService {
	lb := m.For(from).Translate.LoadBalancer
	var cases []lbService
	for _, k := range lb.ExposureKeys() {
		for _, v := range k.InternalValues {
			cases = append(cases, lbService{ann: map[string]string{k.Annotation: v}})
		}
	}
	for _, cls := range slices.Sorted(maps.Keys(lb.ClassDefaults)) {
		if lb.ClassDefaults[cls] == Internal {
			cases = append(cases, lbService{ann: map[string]string{}, class: cls})
		}
	}
	if lb.Types != nil {
		for _, ty := range lb.Types.Values {
			if ty.Default == Internal {
				cases = append(cases, lbService{ann: map[string]string{lb.Types.Annotation: ty.Value}})
			}
		}
	}
	return cases
}

// check every internal spelling, class and type of the rule tables, from each cloud to each cloud, in every component state (known with none, the controller or Auto Mode, and unknown) and every mode
// it comes out internal or asked, never public, and one the source's own controllers build public, like the scheme alone under the legacy AWS provider, stays public or is asked, never made private silently
func TestExposureRuleTableServices(t *testing.T) {
	t.Parallel()
	m := load(t)
	n := 0
	for _, from := range lbClouds {
		cases := internalServices(m, from)
		if len(cases) == 0 {
			t.Errorf("%s: the rule tables give no internal spelling or class", from)
		}
		for _, c := range cases {
			for _, comps := range componentStates {
				c.comps = comps
				src := builds(from, c)
				for _, to := range lbClouds {
					for _, mode := range modes {
						n++
						got := exposureIn(t, m, c, from, to, mode)
						switch {
						case got == "decision":
						// target-defaults is the person's choice of the target's default exposure, which may be internal
						case src == builtPublic && got != builtPublic && mode != ModeTargetDefaults:
							t.Errorf("%s to %s, mode %q, %s: the source builds it public, the target %s, unasked", from, to, mode, c, got)
						case src != builtPublic && got != builtInternal:
							t.Errorf("%s to %s, mode %q, %s: %s, want internal or asked", from, to, mode, c, got)
						}
					}
				}
			}
		}
	}
	if n < 168*len(modes) {
		t.Errorf("%d cases, the tables gave fewer than the 168 per mode they held when this was written", n)
	}
	t.Logf("%d cases", n)
}

// check every internal spelling, class and type of the rule tables, from each cloud to each cloud, with the components known and unknown, under every profile set of the target's exposure keys, near spellings, types and classes, and a ClusterIP Service the profile makes a load balancer
// none builds public, or may, unless a person chose it, every answer of every decision walked
func TestExposureRuleTableServiceSets(t *testing.T) {
	t.Parallel()
	m := load(t)
	n := 0
	for _, from := range lbClouds {
		cases := internalServices(m, from)
		// a ClusterIP Service builds nothing on the source
		cases = append(cases, lbService{ann: map[string]string{}, class: "clusterip"})
		for _, c := range cases {
			for _, comps := range []capability.Components{componentStates[0], componentStates[3]} {
				c.comps = comps
				if c.class != "clusterip" && builds(from, c) == builtPublic {
					continue
				}
				// a Service with no annotations comes with the map missing, empty and null, the same meaning written three ways
				forms := []int{0}
				if len(c.ann) == 0 {
					forms = []int{0, 1, 2}
				}
				for _, form := range forms {
					o := annotationsForm(c.object(), form)
					if c.class == "clusterip" {
						unstructured.RemoveNestedField(o.Object, "spec", "loadBalancerClass")
						_ = unstructured.SetNestedField(o.Object, "ClusterIP", "spec", "type")
					}
					if len(c.ann) > 0 {
						o = c.object()
					}
					for _, to := range lbClouds {
						sets := targetSets(m, to)
						if c.class == "clusterip" {
							sets = []map[string]string{{"spec.type": "LoadBalancer"}}
						}
						for _, set := range sets {
							n++
							src := Source{Components: comps.Names, ComponentsKnown: comps.Known, Profile: setProfile(t, to, set)}
							if got := walkAll(t, m, []*unstructured.Unstructured{o}, from, to, src, nil, false, func(r *Result) string { return builtService(t, o, r, to) }); got == builtPublic || got == builtUnsure {
								t.Errorf("%s to %s, %s, annotations form %d, set %v: %s with no one choosing it", from, to, c, form, set, got)
							}
						}
					}
				}
			}
		}
	}
	t.Logf("%d cases", n)
}

// check every Gateway class of the rule tables, from each cloud to each cloud, in every mode and under every profile set of the target's classes and one no platform knows
// it comes out on a class the target builds no more public than the source, left out or asked, never on a class that builds nothing there silently, every answer of every decision walked
func TestExposureRuleTableGateways(t *testing.T) {
	t.Parallel()
	m := load(t)
	n := 0
	for _, owner := range m.Platforms {
		if owner.Translate.Gateway == nil {
			continue
		}
		for _, cls := range slices.Sorted(maps.Keys(owner.Translate.Gateway.Classes)) {
			x := owner.Translate.Gateway.Classes[cls]
			for _, from := range lbClouds {
				for _, to := range lbClouds {
					sets := []map[string]string{nil, {"spec.gatewayClassName": "acme-gateway"}}
					if gw := m.For(to).Translate.Gateway; gw != nil {
						for _, c := range slices.Sorted(maps.Keys(gw.Classes)) {
							sets = append(sets, map[string]string{"spec.gatewayClassName": c})
						}
					}
					for _, mode := range modes {
						for _, set := range sets {
							if set != nil && mode != "" {
								continue
							}
							n++
							gw := u(t, "apiVersion: gateway.networking.k8s.io/v1\nkind: Gateway\nmetadata: {name: shop, namespace: shop}\nspec: {gatewayClassName: "+cls+", listeners: [{name: http, port: 80, protocol: HTTP}]}")
							src := Source{Mode: mode}
							if from == to || set != nil {
								src.Profile = objProfile(t, to, "Gateway/shop/shop", set)
							}
							// its own platform's class built it on the source, another's built nothing
							public := owner.Distribution == from && x == External
							read := func(r *Result) string {
								if p := patchFor(r, "Gateway", "shop"); p != nil && p.Delete {
									return builtNone
								}
								c, _, _ := unstructured.NestedString(rendered(t, gw, r).Object, "spec", "gatewayClassName")
								switch m.GatewayExposure(c, to) {
								case External:
									return builtPublic
								case Internal:
									return builtInternal
								}
								// a class the target doesn't build kept with no decision, from a source it built on
								if owner.Distribution == from || c != cls {
									return builtUnsure
								}
								return builtNone
							}
							got := walkAll(t, m, []*unstructured.Unstructured{gw}, from, to, src, nil, false, read)
							// a source built public can't come out more public, whatever class it's given
							if !public && (got == builtUnsure || got == builtPublic) {
								t.Errorf("%s's %s from %s to %s, mode %q, set %v: %s with no one choosing it", owner.Name, cls, from, to, mode, set, got)
							}
						}
					}
				}
			}
		}
	}
	if n == 0 {
		t.Error("the rule tables give no Gateway class")
	}
	t.Logf("%d cases", n)
}

// ingressCase is an Ingress the rule tables say is internal on its cloud, as YAML after metadata:, with the IngressClass its class names
type ingressCase struct {
	name  string
	yaml  string
	class *unstructured.Unstructured
}

// internalIngresses gives back an Ingress for every internal Ingress class and internal annotation of cloud from's rule tables
func internalIngresses(t *testing.T, m *capability.Map, from platform.Distribution) []ingressCase {
	pl := m.For(from)
	in := pl.Translate.Ingress
	classObj := func(n string, ctl capability.IngressReader) *unstructured.Unstructured {
		c := ctl.Controller
		if ctl.Prefix {
			c += "default"
		}
		return u(t, "apiVersion: networking.k8s.io/v1\nkind: IngressClass\nmetadata: {name: "+n+"}\nspec: {controller: "+c+"}")
	}
	var cases []ingressCase
	for _, ctl := range in.Controllers {
		for _, cls := range ctl.InternalClasses {
			if in.ClassAnnotation || ctl.Controller == "" {
				cases = append(cases, ingressCase{"class " + cls, "{name: shop, namespace: shop, annotations: {kubernetes.io/ingress.class: " + cls + "}}\nspec: {rules: [{host: shop.acme.com}]}", nil})
				continue
			}
			// with its annotations missing, empty and null, the same meaning written three ways
			for _, md := range []string{"{name: shop, namespace: shop}", "{name: shop, namespace: shop, annotations: {}}", "{name: shop, namespace: shop, annotations: null}"} {
				cases = append(cases, ingressCase{"class " + cls + " " + md, md + "\nspec: {ingressClassName: " + cls + ", rules: [{host: shop.acme.com}]}", classObj(cls, ctl)})
			}
		}
	}
	if len(in.Internal) > 0 {
		var ann []string
		for _, k := range slices.Sorted(maps.Keys(in.Internal)) {
			ann = append(ann, k+": "+in.Internal[k])
		}
		cases = append(cases, ingressCase{"internal " + strings.Join(ann, ", "), "{name: shop, namespace: shop, annotations: {" + strings.Join(ann, ", ") + "}}\nspec: {ingressClassName: " + in.ClassName + ", rules: [{host: shop.acme.com}]}", classObj(in.ClassName, in.Controllers[0])})
	}
	return cases
}

// check every value and near spelling of every exposure key of the rule tables on a source Service, from each cloud to each cloud in every component state
// a translation that asks nothing builds on the target what the source builds, internal staying internal and public never made internal, by the clouds' own rules in exposure_invariant_test.go
func TestExposureRuleTableSourceSpellings(t *testing.T) {
	t.Parallel()
	m := load(t)
	n := 0
	for _, from := range lbClouds {
		for _, k := range m.For(from).Translate.LoadBalancer.ExposureKeys() {
			for _, v := range append(slices.Clone(k.InternalValues), k.ExternalValues...) {
				for _, vv := range variants(v) {
					for _, comps := range componentStates {
						s := lbService{ann: map[string]string{k.Annotation: vv}, comps: comps}
						want := builds(from, s)
						for _, to := range lbClouds {
							src := Source{Components: comps.Names, ComponentsKnown: comps.Known}
							if from == to {
								src.Profile = setProfile(t, to, nil)
							}
							r, err := Translate([]*unstructured.Unstructured{s.object()}, from, to, m, nil, src)
							if err != nil || len(r.Undecided()) > 0 {
								continue
							}
							n++
							got := builtService(t, s.object(), r, to)
							if got == builtUnsure || want == builtInternal && got != builtInternal || want == builtPublic && got == builtInternal || want == builtNone && got == builtPublic {
								t.Errorf("%s to %s %+v, %s=%q: the source builds %s, the target %s, unasked", from, to, comps, k.Annotation, vv, want, got)
							}
						}
					}
				}
			}
		}
	}
	t.Logf("%d unasked cases", n)
}

// ingressSets gives back the profile sets that may make an Ingress public on cloud to, the external value and near spellings of its exposure annotation, its external class by annotation or by name, and every class its controllers read by name
func ingressSets(m *capability.Map, to platform.Distribution) []map[string]string {
	in := m.For(to).Translate.Ingress
	var out []map[string]string
	if k := in.ExposureAnnotation; k != "" {
		for _, mp := range []map[string]string{in.External, in.Internal} {
			if v, ok := mp[k]; ok {
				for _, vv := range variants(v) {
					out = append(out, map[string]string{"metadata.annotations." + k: vv})
				}
			}
		}
	}
	// every class, written both ways a class is named, the annotation and spec.ingressClassName, whichever the target reads
	for _, ctl := range in.Controllers {
		for _, cls := range append(append(slices.Clone(ctl.ExternalClasses), ctl.InternalClasses...), ctl.Classes...) {
			out = append(out, map[string]string{"metadata.annotations.kubernetes.io/ingress.class": cls}, map[string]string{"spec.ingressClassName": cls})
		}
	}
	return out
}

// check every internal Ingress class and internal annotation of the rule tables, from each cloud to each cloud, with its IngressClass in the export and missing, in every mode and under every profile set of the target's exposure annotation, near spellings and classes
// none comes out public, or unreadable, unless a person chose it, every answer of every decision walked
func TestExposureRuleTableIngresses(t *testing.T) {
	t.Parallel()
	m := load(t)
	n := 0
	for _, from := range lbClouds {
		cases := internalIngresses(t, m, from)
		if len(cases) == 0 {
			t.Errorf("%s: the rule tables give no internal Ingress class or setting", from)
		}
		for _, c := range cases {
			for _, withClass := range []bool{true, false} {
				if !withClass && c.class == nil {
					continue
				}
				for _, to := range lbClouds {
					sets := append([]map[string]string{nil}, ingressSets(m, to)...)
					for _, mode := range modes {
						for _, set := range sets {
							if set != nil && mode != "" {
								continue
							}
							n++
							ing := u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: "+c.yaml)
							objs := []*unstructured.Unstructured{ing}
							if withClass && c.class != nil {
								objs = append(objs, c.class)
							}
							src := Source{Mode: mode}
							if from == to || set != nil {
								src.Profile = objProfile(t, to, "Ingress/shop/shop", set)
							}
							if got := walkAll(t, m, objs, from, to, src, nil, false, func(r *Result) string { return ingressBuilt(t, m, objs, r, to) }); got == builtPublic || got == builtUnsure {
								t.Errorf("%s %s (IngressClass in the export %v) to %s, mode %q, set %v: %s with no one choosing it", from, c.name, withClass, to, mode, set, got)
							}
						}
					}
				}
			}
		}
	}
	t.Logf("%d cases", n)
}

// publicIngress tells if cloud from's controller builds an Ingress public by its exposure key's value alone, by the controllers' own code
// the Load Balancer Controller's scheme only as internet-facing, https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v2.14.0/pkg/ingress/model_build_load_balancer.go
// the Application Gateway Ingress Controller's use-private-ip by strconv.ParseBool, false public, https://github.com/Azure/application-gateway-kubernetes-ingress/blob/1.9.18/pkg/annotations/ingress_annotations.go
// ingress-gce's class gce, or empty as none, https://github.com/kubernetes/ingress-gce/blob/17c783d49d20/pkg/utils/utils.go
func publicIngress(from platform.Distribution, v string) bool {
	switch from {
	case platform.EKS:
		return v == "internet-facing"
	case platform.AKS:
		b, err := strconv.ParseBool(v)
		return err == nil && !b
	case platform.GKE:
		return v == "gce" || v == ""
	}
	return false
}

// check every value and near spelling of each cloud's Ingress exposure key on a source Ingress, misspelled, in another case and empty, from each cloud to each other cloud
// one its cloud doesn't build public by that value never comes out public on the target unless a person chose it, an unreadable one is asked with no default or stops, every answer of every decision walked
// a class no controller of the target serves builds nothing there
func TestExposureRuleTableIngressSpellings(t *testing.T) {
	t.Parallel()
	m := load(t)
	n := 0
	for _, from := range lbClouds {
		in := m.For(from).Translate.Ingress
		type spelling struct{ yaml, v string }
		var cases []spelling
		switch {
		case in.ClassAnnotation:
			for _, v := range []string{in.InternalClass, in.ExternalClass} {
				for _, vv := range variants(v) {
					cases = append(cases, spelling{"{name: shop, namespace: shop, annotations: {kubernetes.io/ingress.class: " + strconv.Quote(vv) + "}}\nspec: {rules: [{host: shop.acme.com}]}", vv})
				}
			}
		case in.ExposureAnnotation != "":
			cls := in.ClassName
			if from == platform.AKS {
				cls = "azure-application-gateway"
			}
			for _, v := range []string{in.Internal[in.ExposureAnnotation], in.External[in.ExposureAnnotation], "true", "false"} {
				if v == "" {
					continue
				}
				for _, vv := range variants(v) {
					cases = append(cases, spelling{"{name: shop, namespace: shop, annotations: {" + in.ExposureAnnotation + ": " + strconv.Quote(vv) + "}}\nspec: {ingressClassName: " + cls + ", rules: [{host: shop.acme.com}]}", vv})
				}
			}
		}
		if len(cases) == 0 {
			t.Errorf("%s: no Ingress exposure key", from)
		}
		for _, c := range cases {
			if publicIngress(from, c.v) {
				continue
			}
			ing := u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: "+c.yaml)
			objs := []*unstructured.Unstructured{ing}
			for _, to := range lbClouds {
				if to == from {
					continue
				}
				n++
				read := func(r *Result) string {
					if got := ingressBuilt(t, m, objs, r, to); got != builtUnsure {
						return got
					}
					// a class none of the target's controllers serves builds nothing there
					if s := m.IngressServedBy(rendered(t, ing, r).Object, to, capability.NewIngressFacts(nil)); s == nil || s.Platform != to {
						return builtNone
					}
					return builtUnsure
				}
				if got := walkAll(t, m, objs, from, to, Source{}, nil, false, read); got == builtPublic || got == builtUnsure {
					t.Errorf("%s to %s, %q: %s with no one choosing it", from, to, c.v, got)
				}
			}
		}
	}
	t.Logf("%d cases", n)
}

// ingressBuilt reads the shop/shop Ingress as a result writes it, by the target's own readers, public, internal, none when it's left out, unsure when the target can't read it
func ingressBuilt(t *testing.T, m *capability.Map, objs []*unstructured.Unstructured, r *Result, to platform.Distribution) string {
	t.Helper()
	if p := patchFor(r, "Ingress", "shop"); p != nil && p.Delete {
		return builtNone
	}
	out := rendered(t, objs[0], r).Object
	// within one cloud an Ingress written exactly as it was builds what it built
	if r.From == to && reflect.DeepEqual(out, objs[0].Object) {
		return builtNone
	}
	var raw []map[string]any
	for _, o := range objs[1:] {
		if p := patchFor(r, o.GetKind(), o.GetName()); p == nil || !p.Delete {
			raw = append(raw, rendered(t, o, r).Object)
		}
	}
	for _, a := range r.Added {
		raw = append(raw, a.Object)
	}
	facts := capability.NewIngressFacts(raw)
	s := m.IngressServedBy(out, to, facts)
	if s == nil || s.Platform != to {
		return builtUnsure
	}
	switch m.ReadIngressExposure(s, out, facts).Exposure {
	case External:
		return builtPublic
	case Internal:
		return builtInternal
	}
	return builtUnsure
}

// check that an Ingress come over as it is, whose exposure nothing read or chose, is asked about or stopped when the profile writes a public or unreadable value, with its IngressClass in the export or not
// with its IngressClass in the export the source proves it internal, so the profile's public value asks nothing and it's kept internal
// the round 3 review's repro, an EKS alb Ingress with scheme internal and no IngressClass, where a set of internet-facing went through unasked
func TestExposureUndecidedSourceIngress(t *testing.T) {
	t.Parallel()
	m := load(t)
	const feature = ExposureOverrideFeature + "Ingress/shop/shop"
	for _, withClass := range []bool{false, true} {
		ing := u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop, annotations: {alb.ingress.kubernetes.io/scheme: internal}}\nspec: {ingressClassName: alb, rules: [{host: shop.acme.com}]}")
		objs := []*unstructured.Unstructured{ing}
		if withClass {
			objs = append(objs, u(t, "apiVersion: networking.k8s.io/v1\nkind: IngressClass\nmetadata: {name: alb}\nspec: {controller: ingress.k8s.aws/alb}"))
		}
		for v, want := range map[string]string{"internet-facing": "asked", "Internal": "stopped", " internal": "stopped", "internal": "quiet"} {
			src := Source{Profile: objProfile(t, platform.EKS, "Ingress/shop/shop", map[string]string{"metadata.annotations.alb.ingress.kubernetes.io/scheme": v})}
			r, err := Translate(objs, platform.EKS, platform.EKS, m, nil, src)
			got := "quiet"
			switch {
			case err != nil:
				got = "stopped"
			case slices.ContainsFunc(r.Undecided(), func(d Decision) bool { return d.Feature == feature }):
				got = "asked"
			case len(r.Undecided()) > 0:
				got = "asked elsewhere"
			}
			// with no IngressClass in the export, alb is read on both sides as the class the controller's chart makes, so the internal scheme as written is the source's and asks nothing
			if withClass && v == "internet-facing" {
				want = "quiet"
				if a := rendered(t, ing, r).GetAnnotations()["alb.ingress.kubernetes.io/scheme"]; a != "internal" {
					t.Errorf("proven internal, written scheme %q", a)
				}
			}
			if got != want {
				t.Errorf("IngressClass in the export %v, scheme %q: %s, want %s", withClass, v, got, want)
			}
			if got != "asked" || v != "internet-facing" {
				continue
			}
			// keep-source writes the target's internal setting, with the IngressClass in the export or not, and accept-public keeps the profile's
			ks := answer(t, objs, platform.EKS, platform.EKS, src, r, feature, KeepSource)
			if a := rendered(t, ing, ks).GetAnnotations()["alb.ingress.kubernetes.io/scheme"]; a != "internal" {
				t.Errorf("IngressClass in the export %v, keep-source writes scheme %q", withClass, a)
			}
			ap := answer(t, objs, platform.EKS, platform.EKS, src, r, feature, AcceptPublic)
			if a := rendered(t, ing, ap).GetAnnotations()["alb.ingress.kubernetes.io/scheme"]; a != "internet-facing" {
				t.Errorf("IngressClass in the export %v, accept-public writes scheme %q", withClass, a)
			}
		}
	}
	// within GKE, an Ingress whose add-on the export can't show comes over as it is and asks nothing, the cluster's controller builds it as it did
	g := u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop, annotations: {kubernetes.io/ingress.class: gce}}\nspec: {rules: [{host: shop.acme.com}]}")
	r, err := Translate([]*unstructured.Unstructured{g}, platform.GKE, platform.GKE, m, nil, Source{Profile: objProfile(t, platform.GKE, "", nil)})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Undecided()) > 0 {
		t.Errorf("GKE Ingress as it is asked %+v", r.Undecided())
	}
	// the same Ingress made public by the profile, from gce-internal, asks nothing, the source proving it internal
	gi := u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop, annotations: {kubernetes.io/ingress.class: gce-internal}}\nspec: {rules: [{host: shop.acme.com}]}")
	src := Source{Profile: objProfile(t, platform.GKE, "Ingress/shop/shop", map[string]string{"metadata.annotations.kubernetes.io/ingress.class": "gce"})}
	if _, err := keptInternal(t, []*unstructured.Unstructured{gi}, platform.GKE, platform.GKE, src, feature); err != nil {
		t.Error(err)
	}
}

// check that a source exposure left undecided by a decision of the object's own waits for that answer, and that a value the profile writes that the target can't read stops it even then
func TestExposureUndecidedSourceService(t *testing.T) {
	t.Parallel()
	m := load(t)
	// INTERNAL is no AWS scheme, so the source's exposure is a decision, and its own value waits for the answer
	svc := webService(t, "LoadBalancer", map[string]string{"service.beta.kubernetes.io/aws-load-balancer-scheme": "INTERNAL"})
	objs := []*unstructured.Unstructured{svc}
	r, err := Translate(objs, platform.EKS, platform.EKS, m, nil, Source{Profile: setProfile(t, platform.EKS, nil)})
	if err != nil {
		t.Fatalf("the source's own value stopped it before its decision: %v", err)
	}
	if !slices.ContainsFunc(r.Undecided(), func(d Decision) bool { return d.Feature == "exposure/shop/web" }) {
		t.Errorf("no exposure decision: %+v", r.Decisions)
	}
	// the profile writing an unreadable value of its own stops it, whatever the source's decision
	for _, to := range lbClouds {
		key := map[platform.Distribution]string{platform.EKS: "service.beta.kubernetes.io/aws-load-balancer-internal", platform.AKS: "service.beta.kubernetes.io/azure-load-balancer-internal", platform.GKE: "networking.gke.io/load-balancer-type"}[to]
		src := Source{Profile: setProfile(t, to, map[string]string{"metadata.annotations." + key: "yes please"})}
		if _, err := Translate(objs, platform.EKS, to, m, nil, src); err == nil || !strings.Contains(err.Error(), "doesn't read as an exposure") {
			t.Errorf("EKS to %s, an unreadable %s from the profile while the source is undecided: %v", to, key, err)
		}
	}
	// the decision answered internal, the answer is its proof, so the profile's public value asks nothing and it's kept internal
	src := Source{Profile: setProfile(t, platform.EKS, map[string]string{"metadata.annotations.service.beta.kubernetes.io/aws-load-balancer-scheme": "internet-facing"})}
	r, err = Translate(objs, platform.EKS, platform.EKS, m, nil, src)
	if err != nil {
		t.Fatal(err)
	}
	a := answer(t, objs, platform.EKS, platform.EKS, src, r, "exposure/shop/web", Internal)
	if slices.ContainsFunc(a.Decisions, func(d Decision) bool { return d.Feature == overrideFeature }) {
		t.Errorf("answered internal, the profile's internet-facing asked: %+v", a.Decisions)
	}
	if got := rendered(t, svc, a).GetAnnotations()["service.beta.kubernetes.io/aws-load-balancer-scheme"]; got != "internal" {
		t.Errorf("answered internal, written %q", got)
	}
}

// check that an internal Gateway of GKE's moved to a cloud with no internal Gateway class is held with a decision, never kept silently on a class that builds nothing there, and left out on either answer
// and that within GKE, or on a cloud with an internal class, the target's internal class is written
func TestGatewayForeignClass(t *testing.T) {
	t.Parallel()
	m := load(t)
	for _, cls := range []string{"gke-l7-rilb", "gke-l7-rilb-mc", "gke-l7-cross-regional-internal-managed-mc", "gke-l7-global-external-managed"} {
		gw := u(t, "apiVersion: gateway.networking.k8s.io/v1\nkind: Gateway\nmetadata: {name: shop, namespace: shop}\nspec: {gatewayClassName: "+cls+", listeners: [{name: http, port: 80, protocol: HTTP}]}")
		objs := []*unstructured.Unstructured{gw}
		for _, to := range []platform.Distribution{platform.EKS, platform.AKS} {
			const feature = "object/Gateway/shop/shop"
			r, err := Translate(objs, platform.GKE, to, m, nil, Source{})
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(r.Undecided(), func(d Decision) bool { return d.Feature == feature })
			if i < 0 {
				t.Errorf("%s to %s: no decision, %+v", cls, to, r.Decisions)
				continue
			}
			if d := r.Undecided()[i]; d.Default != "" || !strings.Contains(d.What, cls) {
				t.Errorf("%s to %s: %+v", cls, to, d)
			}
			for _, c := range []string{KeepSource, LeaveOut} {
				if p := patchFor(answer(t, objs, platform.GKE, to, Source{}, r, feature, c), "Gateway", "shop"); p == nil || !p.Delete {
					t.Errorf("%s to %s, %s: %+v, want it left out", cls, to, c, p)
				}
			}
		}
	}
	// a GKE class on an EKS export built nothing there, on GKE its internal one stays as it is
	gw := u(t, "apiVersion: gateway.networking.k8s.io/v1\nkind: Gateway\nmetadata: {name: shop, namespace: shop}\nspec: {gatewayClassName: gke-l7-rilb-mc, listeners: [{name: http, port: 80, protocol: HTTP}]}")
	r, err := Translate([]*unstructured.Unstructured{gw}, platform.EKS, platform.GKE, m, nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if c, _, _ := unstructured.NestedString(rendered(t, gw, r).Object, "spec", "gatewayClassName"); c != "gke-l7-rilb-mc" || len(r.Undecided()) > 0 {
		t.Errorf("EKS to GKE: class %s, %+v", c, r.Undecided())
	}
	// a class no platform SetDrift knows, a mesh's, comes over as it is, and to EKS, whose webhooks may give the Service it makes an internal class, it's asked
	mesh := u(t, "apiVersion: gateway.networking.k8s.io/v1\nkind: Gateway\nmetadata: {name: shop, namespace: shop}\nspec: {gatewayClassName: istio, listeners: [{name: http, port: 80, protocol: HTTP}]}")
	for _, to := range lbClouds {
		r, err := Translate([]*unstructured.Unstructured{mesh}, platform.GKE, to, m, nil, Source{Profile: objProfile(t, to, "", nil)})
		if err != nil {
			t.Fatal(err)
		}
		if to == platform.EKS {
			if d := r.Undecided(); len(d) != 1 || d[0].Feature != "object/Gateway/shop/shop" {
				t.Errorf("istio to EKS: %+v", d)
			}
			continue
		}
		if p := patchFor(r, "Gateway", "shop"); p != nil || len(r.Undecided()) > 0 {
			t.Errorf("istio to %s: %+v, %+v", to, p, r.Undecided())
		}
	}
}

// check that an internal Gateway moving to a target with an internal Gateway class of its own gets that class with no decision, and a public one is still held
// no target but GKE has Gateway classes in the tables today, so the target here is EKS given one
func TestGatewayForeignClassToInternalClass(t *testing.T) {
	t.Parallel()
	m := load(t)
	m.For(platform.EKS).Translate.Gateway = &capability.Gateway{InternalClass: "acme-internal", Classes: map[string]string{"acme-internal": Internal}}
	for cls, want := range map[string]string{"gke-l7-rilb": "acme-internal", "gke-l7-global-external-managed": ""} {
		gw := u(t, "apiVersion: gateway.networking.k8s.io/v1\nkind: Gateway\nmetadata: {name: shop, namespace: shop}\nspec: {gatewayClassName: "+cls+", listeners: [{name: http, port: 80, protocol: HTTP}]}")
		r, err := Translate([]*unstructured.Unstructured{gw}, platform.GKE, platform.EKS, m, nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		got, _, _ := unstructured.NestedString(rendered(t, gw, r).Object, "spec", "gatewayClassName")
		switch {
		case want != "" && (got != want || len(r.Undecided()) > 0):
			t.Errorf("%s: class %s, %+v, want %s unasked", cls, got, r.Undecided(), want)
		case want == "" && !slices.ContainsFunc(r.Undecided(), func(d Decision) bool { return d.Feature == "object/Gateway/shop/shop" }):
			t.Errorf("%s: class %s, no decision", cls, got)
		}
	}
}

// check that keep-source on a Service removes every exposure key of the target's it carries and doesn't write, so an older key saying external can't stay beside the internal one written
func TestExposureKeepSourceRemovesCarriedKeys(t *testing.T) {
	t.Parallel()
	const older = "cloud.google.com/load-balancer-type"
	svc := webService(t, "LoadBalancer", map[string]string{"networking.gke.io/load-balancer-type": "Internal"})
	objs := []*unstructured.Unstructured{svc}
	src := Source{Profile: setProfile(t, platform.GKE, map[string]string{"metadata.annotations.networking.gke.io/load-balancer-type": "External", "metadata.annotations." + older: "External"})}
	ks, err := keptInternal(t, objs, platform.GKE, platform.GKE, src, overrideFeature)
	if err != nil {
		t.Fatal(err)
	}
	ann := rendered(t, svc, ks).GetAnnotations()
	if v, carried := ann[older]; carried {
		t.Errorf("kept %s: %q beside %v", older, v, ann)
	}
	if ann["networking.gke.io/load-balancer-type"] != "Internal" {
		t.Errorf("wrote %v", ann)
	}
}

// chosen gives back a result's decisions with one chosen, written to translate-decisions.yaml and read back as a person answers it
func chosen(t *testing.T, r *Result, feature, choose string) []Decision {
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
		t.Fatal(err)
	}
	return back
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

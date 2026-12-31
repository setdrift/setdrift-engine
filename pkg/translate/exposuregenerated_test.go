// tests the cloud load balancer keys a controller SetDrift doesn't model may copy onto the Service it makes, on a Gateway, its parameters and any other object

package translate

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// selfManaged are Gateway classes no platform's table has, each a controller that may make its own LoadBalancer Service
var selfManaged = []string{"istio", "envoy-gateway", "kong", "nginx-gateway-fabric", "cilium", "traefik", "approuting-istio"}

// keySites are the places an object may hold the annotations of a Service a controller makes for it, %s the annotations
var keySites = []struct {
	name, kind, yaml string
	// path is where the annotations sit, for reading them back
	path []string
}{
	// Istio copies spec.infrastructure.annotations, and without them the Gateway's own annotations
	// https://github.com/istio/istio/blob/6b1e24220efb/pilot/pkg/config/kube/gatewaycommon/deploymentcontroller.go#L541-L575
	{"infrastructure", "Gateway", "apiVersion: gateway.networking.k8s.io/v1\nkind: Gateway\nmetadata: {name: shop, namespace: shop}\nspec: {gatewayClassName: CLASS, infrastructure: {annotations: {ANN}}, listeners: [{name: http, port: 80, protocol: HTTP}]}", []string{"spec", "infrastructure", "annotations"}},
	{"metadata", "Gateway", "apiVersion: gateway.networking.k8s.io/v1\nkind: Gateway\nmetadata: {name: shop, namespace: shop, annotations: {ANN}}\nspec: {gatewayClassName: CLASS, listeners: [{name: http, port: 80, protocol: HTTP}]}", []string{"metadata", "annotations"}},
	// https://github.com/envoyproxy/gateway/blob/a5ef56d3f2f8/api/v1alpha1/shared_types.go#L327-L333
	{"EnvoyProxy", "EnvoyProxy", "apiVersion: gateway.envoyproxy.io/v1alpha1\nkind: EnvoyProxy\nmetadata: {name: shop, namespace: shop}\nspec: {provider: {type: Kubernetes, kubernetes: {envoyService: {annotations: {ANN}}}}}", []string{"spec", "provider", "kubernetes", "envoyService", "annotations"}},
	{"parameters in a list", "GatewayParameters", "apiVersion: acme.com/v1\nkind: GatewayParameters\nmetadata: {name: shop, namespace: shop}\nspec: {services: [{annotations: {ANN}}]}", []string{"spec", "services", "0", "annotations"}},
}

// annText writes annotations as the inside of a YAML flow map
func annText(ann map[string]string) string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(ann)) {
		out = append(out, k+`: "`+ann[k]+`"`)
	}
	return strings.Join(out, ", ")
}

// generatedBuilds is what cloud d builds for the Service a controller makes with ann, created naming no class, so a mutating webhook gives it its class
func generatedBuilds(d platform.Distribution, ann map[string]string, comps capability.Components) string {
	s := lbService{ann: ann, comps: comps}
	if d == platform.EKS && slices.Contains(comps.Names, lbcName) {
		s.class = "service.k8s.aws/nlb"
	}
	if d == platform.EKS && slices.Contains(comps.Names, autoModeName) {
		s.class = "eks.amazonaws.com/nlb"
	}
	return builds(d, s)
}

// generatedCould is what each controller that may serve the Service a controller makes with ann builds on cloud d, as generatedBuilds, but one for each, none where it builds nothing or errs
func generatedCould(d platform.Distribution, ann map[string]string, comps capability.Components) []string {
	if d != platform.EKS {
		return []string{generatedBuilds(d, ann, comps)}
	}
	s := lbService{ann: ann, comps: comps}
	if slices.Contains(comps.Names, lbcName) {
		s.class = "service.k8s.aws/nlb"
	}
	if slices.Contains(comps.Names, autoModeName) {
		s.class = "eks.amazonaws.com/nlb"
	}
	return eksCould(s)
}

// annotationsAt reads the annotations at a path of a rendered object, a number a list's index
func annotationsAt(obj map[string]any, path []string) map[string]string {
	var cur any = obj
	for _, p := range path {
		switch c := cur.(type) {
		case map[string]any:
			cur = c[p]
		case []any:
			cur = c[0]
		}
	}
	out := map[string]string{}
	m, _ := cur.(map[string]any)
	for k, v := range m {
		out[k], _ = v.(string)
	}
	return out
}

// generatedAnns are the annotations a controller may copy that the generated table walks for cloud from, none at all, only ones no cloud reads, every internal spelling the rule tables give a Service naming no class, and every value of each exposure key with its near spellings, misspelled, in another case and empty
func generatedAnns(m *capability.Map, from platform.Distribution) []map[string]string {
	anns := []map[string]string{{}, {others[0]: "shop"}}
	for _, c := range internalServices(m, from) {
		if c.class == "" {
			anns = append(anns, c.ann)
		}
	}
	for _, k := range m.For(from).Translate.LoadBalancer.ExposureKeys() {
		for _, v := range append(slices.Clone(k.InternalValues), k.ExternalValues...) {
			for _, vv := range variants(v) {
				anns = append(anns, map[string]string{k.Annotation: vv})
			}
		}
	}
	seen := map[string]bool{}
	return slices.DeleteFunc(anns, func(a map[string]string) bool {
		k := annText(a)
		if seen[k] {
			return true
		}
		seen[k] = true
		return false
	})
}

// check every exposure spelling of the rule tables, none and near spellings, in every place a controller may copy it from, on every self-managed class, from each cloud to each cloud and within one cloud to each of its variants, in every component state of the source and of the target
// the Service made on the target is never public where the source's is internal, nor internal where it's public, unless a person chose it, every answer of every decision walked
// the target's components can't be known to a translation, so what it writes must build the same under each, its Load Balancer Controller's webhook, Auto Mode, neither or not known
func TestExposureRuleTableGenerated(t *testing.T) {
	t.Parallel()
	m := load(t)
	n := 0
	for _, from := range lbClouds {
		for i, ann := range generatedAnns(m, from) {
			for _, site := range keySites {
				// an object other than a Gateway with no keys makes no Service, the Gateway naming it does and is asked about
				if site.kind != "Gateway" && !slices.ContainsFunc(slices.Collect(maps.Keys(ann)), m.ReadsExposure) {
					continue
				}
				classes := selfManaged
				// the class doesn't change how a parameter object is read, so it's walked once
				if site.kind != "Gateway" || i > 0 {
					classes = selfManaged[:1]
				}
				for _, cls := range classes {
					o := u(t, strings.ReplaceAll(strings.ReplaceAll(site.yaml, "CLASS", cls), "ANN", annText(ann)))
					for _, comps := range componentStates {
						for _, to := range lbClouds {
							// within one cloud a target profile names the variant, each of which is walked, as it may change the controllers
							for _, prof := range targetVariants(t, m, from, to) {
								n += len(componentStates)
								want := generatedBuilds(from, ann, comps)
								could := generatedCould(from, ann, comps)
								// proven only by a key of the source's own its rules read for certain
								srcRead, _, _ := m.GeneratedExposure(ann, from, comps)
								proven := ownKeys(m, from, ann) && srcRead != ""
								read := func(r *Result) string {
									if p := patchFor(r, site.kind, "shop"); p != nil && p.Delete {
										return builtNone
									}
									out := rendered(t, o, r).Object
									path := site.path
									// Istio reads the Gateway's own annotations only where its infrastructure has none
									if site.name == "metadata" && len(annotationsAt(out, keySites[0].path)) > 0 {
										path = keySites[0].path
									}
									// a public Service made internal is a person's call only where one answered a decision
									chose := slices.ContainsFunc(r.Decisions, func(d Decision) bool { return d.Choose != "" })
									// each controller that may serve it on the target is read, a public one where the source wasn't surely public, or an internal one where it may have been, is a person's call
									// a source no controller builds, or that errs, can't be public, and one whose controllers build it otherwise is neither surely public nor surely not
									for _, tc := range componentStates {
										for _, got := range generatedCould(to, annotationsAt(out, path), tc) {
											// internal is the secure default for a source its own keys don't prove, the cloud's default for a new Service is no proof
											if got == builtPublic && !slices.Equal(slices.Compact(slices.Clone(could)), []string{builtPublic}) || got == builtInternal && slices.Contains(could, builtPublic) && !chose && proven {
												return builtUnsure
											}
										}
									}
									return builtNone
								}
								src := Source{Components: comps.Names, ComponentsKnown: comps.Known, LBCScheme: "internal", Profile: prof}
								if got := walkAll(t, m, []*unstructured.Unstructured{o}, from, to, src, nil, false, read); got == builtUnsure {
									t.Errorf("%s %s of class %s, %s to %s %s, %+v, %v: the source builds %s and the target may differ with no one choosing it", site.kind, site.name, cls, from, to, variantName(prof), comps, ann, want)
								}
							}
						}
					}
				}
			}
		}
	}
	t.Logf("%d cases", n)
}

// targetVariants gives back the target profiles a pair of clouds is walked with, none across clouds, and one naming each of the target's variants within one
func targetVariants(t *testing.T, m *capability.Map, from, to platform.Distribution) []*targetprofile.Profile {
	if from != to {
		return []*targetprofile.Profile{nil}
	}
	var out []*targetprofile.Profile
	for _, v := range m.For(to).VariantNames() {
		out = append(out, profile(t, "target:\n  platform: "+string(to)+"\n  variant: "+v+"\n"))
	}
	return out
}

// variantName names the variant a profile asks for, for a failure, empty with none
func variantName(p *targetprofile.Profile) string {
	if p == nil {
		return ""
	}
	return p.Target.Variant
}

// check keep-source writes the target's spelling where the keys were, keys held as text are asked about, and a label or a Gateway with no keys isn't
func TestExposureGeneratedKeys(t *testing.T) {
	t.Parallel()
	m := load(t)
	gw := func(spec string) *unstructured.Unstructured {
		return u(t, "apiVersion: gateway.networking.k8s.io/v1\nkind: Gateway\nmetadata: {name: shop, namespace: shop}\nspec: {gatewayClassName: istio, listeners: [{name: http, port: 80, protocol: HTTP}]"+spec+"}")
	}
	internal := gw(`, infrastructure: {annotations: {service.beta.kubernetes.io/aws-load-balancer-scheme: internal, service.beta.kubernetes.io/aws-load-balancer-internal: "true"}}`)
	for _, to := range []platform.Distribution{platform.AKS, platform.GKE} {
		r, err := Translate([]*unstructured.Unstructured{internal}, platform.EKS, to, m, nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		d := r.Undecided()
		if len(d) != 1 || d[0].Feature != "object/Gateway/shop/shop" || !slices.Contains(d[0].Options, KeepSource) {
			t.Fatalf("to %s: %+v", to, d)
		}
		r, err = Translate([]*unstructured.Unstructured{internal}, platform.EKS, to, m, chosen(t, r, d[0].Feature, KeepSource), Source{})
		if err != nil {
			t.Fatal(err)
		}
		got := annotationsAt(rendered(t, internal, r).Object, []string{"spec", "infrastructure", "annotations"})
		if want := m.For(to).Translate.LoadBalancer.Internal; !maps.Equal(got, want) {
			t.Errorf("to %s: %v, want %v", to, got, want)
		}
	}
	// text holding a key can't be rewritten, so it's asked about
	text := u(t, "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: shop, namespace: shop}\ndata: {service: \"metadata:\\n  annotations:\\n    service.beta.kubernetes.io/aws-load-balancer-scheme: internal\\n\"}")
	r, err := Translate([]*unstructured.Unstructured{text}, platform.EKS, platform.AKS, m, nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	// it isn't read, so leave-out is its default across clouds
	if d := decisionOf(r, "object/ConfigMap/shop/shop"); d == nil || d.Default != LeaveOut {
		t.Errorf("text: %+v", r.Decisions)
	}
	// no cloud reads a label, and a Gateway with no keys builds by each cloud's default, which proves nothing, so it's asked, keep-source by default, and written internal
	for _, o := range []*unstructured.Unstructured{gw(""), gw(`, infrastructure: {labels: {service.beta.kubernetes.io/azure-load-balancer-internal: "true"}}`)} {
		r, err := Translate([]*unstructured.Unstructured{o}, platform.AKS, platform.GKE, m, nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		if d := decisionOf(r, "object/Gateway/shop/shop"); d == nil || d.Default != KeepSource {
			t.Errorf("no keys: %+v", r.Decisions)
		}
		got := annotationsAt(rendered(t, o, r).Object, []string{"spec", "infrastructure", "annotations"})
		if want := m.For(platform.GKE).Translate.LoadBalancer.Internal; !maps.Equal(got, want) {
			t.Errorf("no keys: %v, want %v", got, want)
		}
	}
}

// check a Gateway of a class no platform has, with no keys, is asked, its source's default for a new Service proves nothing, keep-source by default across clouds and with no default within one
// keep-source writes the target's internal spelling into its infrastructure, which every controller there builds internal, and within EKS it's asked for every variant too
func TestExposureGeneratedKeylessToEKS(t *testing.T) {
	t.Parallel()
	m := load(t)
	gw := u(t, "apiVersion: gateway.networking.k8s.io/v1\nkind: Gateway\nmetadata: {name: shop, namespace: shop}\nspec: {gatewayClassName: istio, listeners: [{name: http, port: 80, protocol: HTTP}]}")
	const feature = "object/Gateway/shop/shop"
	for _, from := range []platform.Distribution{platform.AKS, platform.GKE} {
		r, err := Translate([]*unstructured.Unstructured{gw}, from, platform.EKS, m, nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		if d := decisionOf(r, feature); d == nil || d.Default != KeepSource || !slices.Contains(d.Options, AcceptPublic) {
			t.Fatalf("from %s: %+v", from, r.Decisions)
		}
		ann := annotationsAt(rendered(t, gw, r).Object, []string{"spec", "infrastructure", "annotations"})
		for _, tc := range componentStates {
			if got := generatedBuilds(platform.EKS, ann, tc); got != builtInternal {
				t.Errorf("from %s, %+v, %v: builds %s", from, tc, ann, got)
			}
		}
	}
	// within EKS a target profile may name another variant, and the target's components are never known, so a webhook may give the Service another class there and it's asked too, from every component state to every variant
	// keep-source then writes a spelling every controller there builds as the source did, internal where the source can't be read
	for _, comps := range componentStates {
		for _, prof := range targetVariants(t, m, platform.EKS, platform.EKS) {
			src := Source{Components: comps.Names, ComponentsKnown: comps.Known, LBCScheme: "internal", Profile: prof}
			r, err := Translate([]*unstructured.Unstructured{gw}, platform.EKS, platform.EKS, m, nil, src)
			if err != nil {
				t.Fatal(err)
			}
			d := r.Undecided()
			if len(d) != 1 || d[0].Feature != feature || d[0].Default != "" || !slices.Contains(d[0].Options, KeepSource) {
				t.Fatalf("within EKS to %s, %+v: %+v", prof.Target.Variant, comps, d)
			}
			r, err = Translate([]*unstructured.Unstructured{gw}, platform.EKS, platform.EKS, m, chosen(t, r, feature, KeepSource), src)
			if err != nil {
				t.Fatal(err)
			}
			want := builtInternal
			ann := annotationsAt(rendered(t, gw, r).Object, []string{"spec", "infrastructure", "annotations"})
			for _, tc := range componentStates {
				for _, got := range generatedCould(platform.EKS, ann, tc) {
					if got != want {
						t.Errorf("within EKS to %s, %+v, kept as %v, %+v: builds %s, want %s", prof.Target.Variant, comps, ann, tc, got, want)
					}
				}
			}
		}
	}
	// within AKS and GKE it's asked too, nothing proves the source public, and the translation holds for the answer
	for _, d := range []platform.Distribution{platform.AKS, platform.GKE} {
		for _, prof := range targetVariants(t, m, d, d) {
			r, err := Translate([]*unstructured.Unstructured{gw}, d, d, m, nil, Source{ComponentsKnown: true, Profile: prof})
			if err != nil {
				t.Fatal(err)
			}
			if u := r.Undecided(); len(u) != 1 || u[0].Feature != feature {
				t.Errorf("within %s to %s: %+v", d, prof.Target.Variant, u)
			}
		}
	}
}

// check each way the source's exposure can't be taken as the target's own is asked, and keep-source keeps what a controller copied from the Gateway's own annotations
func TestExposureGeneratedAsks(t *testing.T) {
	t.Parallel()
	m := load(t)
	gw := func(meta, spec string) *unstructured.Unstructured {
		return u(t, "apiVersion: gateway.networking.k8s.io/v1\nkind: Gateway\nmetadata: {name: shop, namespace: shop"+meta+"}\nspec: {gatewayClassName: istio"+spec+"}")
	}
	for _, tc := range []struct {
		name  string
		o     *unstructured.Unstructured
		comps []string
		asks  bool
	}{
		{"a value the source can't read", gw("", ", infrastructure: {annotations: {"+awsScheme+": Internal}}"), nil, true},
		{"no keys under the controller's webhook", gw("", ""), []string{lbcName}, true},
		{"no keys with no webhook", gw("", ""), nil, true},
		{"keys in a template's metadata", u(t, "apiVersion: acme.com/v1\nkind: Proxy\nmetadata: {name: shop, namespace: shop}\nspec: {template: {metadata: {annotations: {"+awsInternal+": \"true\"}}}}"), nil, true},
	} {
		r, err := Translate([]*unstructured.Unstructured{tc.o}, platform.EKS, platform.AKS, m, nil, Source{Components: tc.comps, ComponentsKnown: true, LBCScheme: "internal"})
		if err != nil {
			t.Fatal(err)
		}
		if asked := len(r.Decisions) > 0; asked != tc.asks {
			t.Errorf("%s: asked %t, %+v", tc.name, asked, r.Decisions)
		}
	}
	own := gw(", annotations: {"+azInternal+": \"true\", acme.com/team: shop}", "")
	r, err := Translate([]*unstructured.Unstructured{own}, platform.AKS, platform.GKE, m, []Decision{{Feature: "object/Gateway/shop/shop", Choose: KeepSource}}, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if got := annotationsAt(rendered(t, own, r).Object, []string{"spec", "infrastructure", "annotations"}); got["acme.com/team"] != "shop" || got[gkeType] != "Internal" {
		t.Errorf("infrastructure annotations %v, %+v %+v", got, patchFor(r, "Gateway", "shop"), r.Decisions)
	}
}

// check the snapshot's Deployment of the controller says its default scheme
func TestShapeLBCScheme(t *testing.T) {
	t.Parallel()
	s := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "apps/v1", Kind: "Deployment", ManifestJson: `{"kind":"Deployment","spec":{"template":{"spec":{"containers":[{"image":"eks/aws-load-balancer-controller:v2","args":["--default-load-balancer-scheme=internet-facing"]}]}}}}`}}}
	if got := ShapeOf(s).LBCScheme; got != "internet-facing" {
		t.Errorf("scheme %q", got)
	}
}

// check an ask with a default is never public where the source isn't proven public: a public Ingress whose add-on the export can't show is internal by default, and one narrowing who connects has no default
func TestExposureDefaultsKeepSource(t *testing.T) {
	t.Parallel()
	m := load(t)
	ing := u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: web, namespace: shop, annotations: {kubernetes.io/ingress.class: gce}}\nspec: {rules: [{host: shop.acme.com}]}")
	svc := u(t, "apiVersion: v1\nkind: Service\nmetadata: {name: web, namespace: shop, annotations: {"+awsScheme+": internet-facing, "+awsInternal+": \"false\", service.beta.kubernetes.io/aws-load-balancer-security-groups: sg-1}}\nspec: {type: LoadBalancer, loadBalancerClass: service.k8s.aws/nlb}")
	for _, to := range []platform.Distribution{platform.EKS, platform.AKS} {
		r, err := Translate([]*unstructured.Unstructured{ing}, platform.GKE, to, m, nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range r.Decisions {
			if d.Feature == "ingress-exposure/shop/web" && d.Default != Internal {
				t.Errorf("to %s: default %q", to, d.Default)
			}
		}
		if p := patchFor(r, "Ingress", "web"); p != nil && strings.Contains(strings.Join(p.Why, " "), "your decision") {
			t.Errorf("to %s: %v", to, p.Why)
		}
	}
	r, err := Translate([]*unstructured.Unstructured{svc}, platform.EKS, platform.AKS, m, nil, Source{LBCScheme: "internal"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(r.Undecided(), func(d Decision) bool { return d.Feature == "service-access/shop/web" }) {
		t.Errorf("restricted public Service: %+v", r.Decisions)
	}
}

// check the Load Balancer Controller's own default scheme, from its args, decides what names no scheme, and unread it's asked
func TestExposureLBCDefaultScheme(t *testing.T) {
	t.Parallel()
	m := load(t)
	svc := u(t, "apiVersion: v1\nkind: Service\nmetadata: {name: web, namespace: shop}\nspec: {type: LoadBalancer, loadBalancerClass: service.k8s.aws/nlb}")
	ing := u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: web, namespace: shop}\nspec: {ingressClassName: alb, rules: [{host: shop.acme.com}]}")
	cls := u(t, "apiVersion: networking.k8s.io/v1\nkind: IngressClass\nmetadata: {name: alb}\nspec: {controller: ingress.k8s.aws/alb}")
	lbc := func(args string) *unstructured.Unstructured {
		return u(t, "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: aws-load-balancer-controller, namespace: kube-system}\nspec: {template: {spec: {containers: [{name: c, image: public.ecr.aws/eks/aws-load-balancer-controller:v2.13.0, args: ["+args+"]}]}}}")
	}
	for _, tc := range []struct {
		scheme, args string
		asks         bool
		want         string
	}{
		{"", "", true, ""},
		{"internal", "", false, Internal},
		{"internet-facing", "", false, External},
		{"", "--cluster-name=shop", false, Internal},
		{"", "--default-load-balancer-scheme=internet-facing", false, External},
		{"", "--default-load-balancer-scheme, internet-facing", false, External},
		{"", "--default-load-balancer-scheme=internal", false, Internal},
	} {
		for _, o := range []*unstructured.Unstructured{svc, ing} {
			objs := []*unstructured.Unstructured{o, cls}
			if tc.args != "" {
				objs = append(objs, lbc(tc.args))
			}
			r, err := Translate(objs, platform.EKS, platform.AKS, m, nil, Source{Components: []string{lbcName}, ComponentsKnown: true, LBCScheme: tc.scheme})
			if err != nil {
				t.Fatal(err)
			}
			asked := slices.ContainsFunc(r.Undecided(), func(d Decision) bool {
				return strings.HasPrefix(d.Feature, "exposure/") || strings.HasPrefix(d.Feature, "ingress-group/")
			})
			if asked != tc.asks {
				t.Errorf("%s, %+v: asked %t, %+v", o.GetKind(), tc, asked, r.Undecided())
				continue
			}
			if tc.asks || o.GetKind() != "Service" {
				continue
			}
			ann := rendered(t, o, r).GetAnnotations()
			if got := builds(platform.AKS, lbService{ann: ann}); (got == builtInternal) != (tc.want == Internal) {
				t.Errorf("%+v: %s", tc, got)
			}
		}
	}
}

// check a classless Service in a snapshot with the Load Balancer Controller was built by the legacy provider, which never reads the scheme, and with Auto Mode it's asked
func TestExposureLiveClassless(t *testing.T) {
	t.Parallel()
	m := load(t)
	ann := map[string]string{awsScheme: "internal"}
	x, _, _ := m.SourceExposure("", ann, platform.EKS, capability.Components{Known: true, Names: []string{lbcName}})
	live, _ := m.ServiceExposure("", ann, platform.EKS)
	if x != External || live != x {
		t.Errorf("LBC: %q, live %q", x, live)
	}
	if x, _, _ := m.SourceExposure("", ann, platform.EKS, capability.Components{Known: true, Names: []string{autoModeName}}); x != "" {
		t.Errorf("Auto Mode: %q", x)
	}
	_, by, _ := m.SourceExposure("", map[string]string{azInternal: "true"}, platform.EKS, capability.Components{})
	if strings.HasPrefix(by, azInternal) {
		t.Errorf("reason: %s", by)
	}
}

// ownKeys tells if the source's own controllers read any of the keys, another cloud's left out, so they prove what the Service they're copied onto builds
func ownKeys(m *capability.Map, from platform.Distribution, ann map[string]string) bool {
	foreign := m.ForeignExposureKeys("", ann, from)
	return slices.ContainsFunc(slices.Collect(maps.Keys(ann)), func(k string) bool { return m.ReadsExposure(k) && !slices.Contains(foreign, k) })
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

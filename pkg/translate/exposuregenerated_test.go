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

// check every exposure spelling of the rule tables in every place a controller may copy it from, on every self-managed class, from each cloud to each cloud in every component state
// the Service made on the target is never public where the source's is internal, nor internal where it's public, unless a person chose it, every answer of every decision walked
func TestExposureRuleTableGenerated(t *testing.T) {
	t.Parallel()
	m := load(t)
	n := 0
	for _, from := range lbClouds {
		var anns []map[string]string
		for _, c := range internalServices(m, from) {
			if c.class == "" {
				anns = append(anns, c.ann)
			}
		}
		for _, k := range m.For(from).Translate.LoadBalancer.ExposureKeys() {
			for _, v := range k.ExternalValues {
				anns = append(anns, map[string]string{k.Annotation: v})
			}
		}
		for i, ann := range anns {
			for _, site := range keySites {
				classes := selfManaged
				// the class doesn't change how a parameter object is read, so it's walked once
				if site.kind != "Gateway" || i > 0 {
					classes = selfManaged[:1]
				}
				for _, cls := range classes {
					o := u(t, strings.ReplaceAll(strings.ReplaceAll(site.yaml, "CLASS", cls), "ANN", annText(ann)))
					for _, comps := range componentStates {
						for _, to := range lbClouds {
							if from == to {
								continue
							}
							n++
							want := generatedBuilds(from, ann, comps)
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
								got := builds(to, lbService{ann: annotationsAt(out, path), comps: capability.Components{Known: true}})
								if want == builtInternal && got != builtInternal || want == builtPublic && got == builtInternal {
									return builtUnsure
								}
								return builtNone
							}
							src := Source{Components: comps.Names, ComponentsKnown: comps.Known, LBCScheme: "internal"}
							if got := walkAll(t, m, []*unstructured.Unstructured{o}, from, to, src, nil, false, read); got == builtUnsure {
								t.Errorf("%s %s of class %s, %s to %s, %+v, %v: the source builds %s and the target differs with no one choosing it", site.kind, site.name, cls, from, to, comps, ann, want)
							}
						}
					}
				}
			}
		}
	}
	t.Logf("%d cases", n)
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
	if d := r.Undecided(); len(d) != 1 || d[0].Feature != "object/ConfigMap/shop/shop" {
		t.Errorf("text: %+v", d)
	}
	// no cloud reads a label, and a Gateway with no keys builds by each cloud's default
	for _, o := range []*unstructured.Unstructured{gw(""), gw(`, infrastructure: {labels: {service.beta.kubernetes.io/azure-load-balancer-internal: "true"}}`)} {
		r, err := Translate([]*unstructured.Unstructured{o}, platform.AKS, platform.GKE, m, nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		if d := r.Undecided(); len(d) != 0 {
			t.Errorf("no keys: %+v", d)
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
		{"no keys with no webhook", gw("", ""), nil, false},
		{"keys in a template's metadata", u(t, "apiVersion: acme.com/v1\nkind: Proxy\nmetadata: {name: shop, namespace: shop}\nspec: {template: {metadata: {annotations: {"+awsInternal+": \"true\"}}}}"), nil, true},
	} {
		r, err := Translate([]*unstructured.Unstructured{tc.o}, platform.EKS, platform.AKS, m, nil, Source{Components: tc.comps, ComponentsKnown: true, LBCScheme: "internal"})
		if err != nil {
			t.Fatal(err)
		}
		if asked := len(r.Undecided()) > 0; asked != tc.asks {
			t.Errorf("%s: asked %t, %+v", tc.name, asked, r.Undecided())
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

// check an ask with a default never changes what the source built: a public Ingress whose add-on the export can't show stays public, and one narrowing who connects has no default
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
			if d.Feature == "ingress-exposure/shop/web" && d.Default != External {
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

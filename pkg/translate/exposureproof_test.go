// tests the proof rule over every source cloud, target cloud, exposed kind and source setting: what the source's own controllers prove is kept with nothing asked, an unknown source is asked about before it's ever public, and internal is never made public

package translate

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// proofKinds are the exposed objects the table walks, a Service, an Ingress naming no class, one naming a class the export doesn't hold, one taken by the export's default IngressClass, and a Gateway
var proofKinds = []string{"Service", "Ingress classless", "Ingress named class", "Ingress default class", "Gateway"}

// proofSettings are what the source object carries, nothing, its own cloud's internal or public setting, or another cloud's
var proofSettings = []string{"none", "own internal", "own public", "foreign internal", "foreign public"}

// proofModes are the translate modes, a mode being a request, never proof
var proofModes = []string{ModeMatch, ModeTargetDefaults, ModeSourceFloor}

// proofSources are the source clouds, the empty one a source SetDrift doesn't know
var proofSources = []platform.Distribution{platform.EKS, platform.AKS, platform.GKE, ""}

// proofOwn is each cloud's own internal and public setting on a Service and on an Ingress, by its controllers' docs, the Ingress one as an annotation
// EKS's Service one is the legacy provider's, the cases run no Load Balancer Controller, and that provider never reads the scheme
// https://kubernetes.io/docs/reference/labels-annotations-taints/#service-beta-kubernetes-io-aws-load-balancer-internal
// https://learn.microsoft.com/azure/aks/internal-lb read 2026-12-30
// https://cloud.google.com/kubernetes-engine/docs/concepts/service-load-balancer-parameters read 2026-12-30
// https://kubernetes-sigs.github.io/aws-load-balancer-controller/latest/guide/ingress/annotations/#scheme
// https://azure.github.io/application-gateway-kubernetes-ingress/annotations/#use-private-ip
// https://cloud.google.com/kubernetes-engine/docs/how-to/internal-load-balance-ingress read 2026-12-30, GKE's class annotation
var proofOwn = map[platform.Distribution]map[string][2]string{
	platform.EKS: {"Service": {awsInternal + `: "true"`, awsInternal + `: "false"`}, "Ingress": {"alb.ingress.kubernetes.io/scheme: internal", "alb.ingress.kubernetes.io/scheme: internet-facing"}},
	platform.AKS: {"Service": {azInternal + `: "true"`, azInternal + `: "false"`}, "Ingress": {`appgw.ingress.kubernetes.io/use-private-ip: "true"`, `appgw.ingress.kubernetes.io/use-private-ip: "false"`}},
	platform.GKE: {"Service": {gkeType + ": Internal", gkeType + ": External"}, "Ingress": {"kubernetes.io/ingress.class: gce-internal", "kubernetes.io/ingress.class: gce"}},
}

// proofDefaultClass is the IngressClass marked default the export holds on each source, its name and controller, of its own controller that reads IngressClasses, GKE's reads none, so it's a self-managed nginx's there
// AGIC serves only its own class name
// https://github.com/Azure/application-gateway-kubernetes-ingress/blob/1.9.18/pkg/k8scontext/context.go#L953-L975
var proofDefaultClass = map[platform.Distribution][2]string{
	platform.EKS: {"corp-default", "ingress.k8s.aws/alb"},
	platform.AKS: {"azure-application-gateway", "azure/application-gateway"},
	platform.GKE: {"corp-default", "k8s.io/ingress-nginx"},
	"":           {"corp-default", "k8s.io/ingress-nginx"},
}

// proofGateway is each source's own internal and public GatewayClass, GKE's only, the others come with none
// https://docs.cloud.google.com/kubernetes-engine/docs/concepts/gateway-api#gatewayclass read 2026-12-30
var proofGateway = map[platform.Distribution][2]string{platform.GKE: {"gke-l7-rilb", "gke-l7-global-external-managed"}}

// proofForeign is the cloud whose settings stand in for another cloud's on source from, the next one, EKS's for a source SetDrift doesn't know
func proofForeign(from platform.Distribution) platform.Distribution {
	switch from {
	case platform.EKS:
		return platform.AKS
	case platform.AKS:
		return platform.GKE
	}
	return platform.EKS
}

// proofCase builds one case's objects, the exposed object first, and gives back what the source's own controllers build for it, by their docs and apart from SetDrift's readers, internal, external, none or unknown, ok false where the case can't exist
func proofCase(t *testing.T, from platform.Distribution, kind, setting string) (objs []*unstructured.Unstructured, want string, ok bool) {
	t.Helper()
	own, foreign := strings.HasPrefix(setting, "own"), strings.HasPrefix(setting, "foreign")
	internal := strings.HasSuffix(setting, "internal")
	pick := func(p [2]string) string {
		if internal {
			return p[0]
		}
		return p[1]
	}
	// owner is the cloud whose setting the object carries
	owner := from
	if foreign {
		owner = proofForeign(from)
	}
	// with no source platform there's no own setting, every key is some other cloud's
	if own && from == "" {
		return nil, "", false
	}
	backend := u(t, "apiVersion: v1\nkind: Service\nmetadata: {name: shop, namespace: shop}\nspec: {type: ClusterIP, ports: [{port: 80}]}")
	switch {
	case kind == "Service":
		ann := ""
		if setting != "none" {
			ann = pick(proofOwn[owner]["Service"])
		}
		svc := u(t, "apiVersion: v1\nkind: Service\nmetadata: {name: shop, namespace: shop, annotations: {"+ann+"}}\nspec: {type: LoadBalancer, ports: [{port: 80}]}")
		// every cloud's own provider builds a Service naming no class public unless its own key says internal, another cloud's key it never reads
		switch {
		case from == "":
			want = ""
		case own && internal:
			want = Internal
		default:
			want = External
		}
		return []*unstructured.Unstructured{svc}, want, true
	case kind == "Gateway":
		var cls string
		switch {
		case setting == "none":
			cls = "acme-gateway"
		case own:
			p, has := proofGateway[from]
			if !has {
				return nil, "", false
			}
			cls = pick(p)
		default:
			p, has := proofGateway[proofForeign(from)]
			if !has {
				p, has = proofGateway[platform.GKE]
			}
			if !has || from == platform.GKE {
				return nil, "", false
			}
			cls = pick(p)
		}
		gw := u(t, "apiVersion: gateway.networking.k8s.io/v1\nkind: Gateway\nmetadata: {name: shop, namespace: shop}\nspec: {gatewayClassName: "+cls+", listeners: [{name: http, port: 80, protocol: HTTP}]}")
		switch {
		case from == "":
			want = ""
		// a class no platform has is a self-managed controller's, which may make a LoadBalancer Service the source's provider builds public with no key, but no key of the source's own proves it, so it's unknown
		// https://github.com/istio/istio/blob/6b1e24220efb/pilot/pkg/config/kube/gatewaycommon/deploymentcontroller.go#L541-L575
		case setting == "none":
			want = ""
		// another platform's class builds nothing on the source
		case foreign:
			want = exposureNone
		case internal:
			want = Internal
		default:
			want = External
		}
		return []*unstructured.Unstructured{gw}, want, true
	}
	ann := ""
	if setting != "none" {
		ann = pick(proofOwn[owner]["Ingress"])
	}
	// GKE's setting is the class annotation, which the API server refuses beside spec.ingressClassName on create, but an update can leave the two together, and every controller reads the annotation first
	// https://kubernetes.io/docs/concepts/services-networking/ingress/#deprecated-annotation
	spec := "{defaultBackend: {service: {name: shop, port: {number: 80}}}}"
	if kind == "Ingress named class" {
		spec = "{ingressClassName: corp, defaultBackend: {service: {name: shop, port: {number: 80}}}}"
	}
	objs = []*unstructured.Unstructured{u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop, annotations: {"+ann+"}}\nspec: "+spec), backend}
	if kind == "Ingress default class" {
		objs = append(objs, u(t, "apiVersion: networking.k8s.io/v1\nkind: IngressClass\nmetadata: {name: "+proofDefaultClass[from][0]+", annotations: {ingressclass.kubernetes.io/is-default-class: \"true\"}}\nspec: {controller: "+proofDefaultClass[from][1]+"}"))
	}
	// what the source's own controllers build, by their docs
	// https://kubernetes.io/docs/concepts/services-networking/ingress/#default-ingress-class, a default class takes only an Ingress naming none
	// https://github.com/kubernetes/ingress-gce/blob/v1.44.3/pkg/utils/utils.go#L331-L354, ingress-gce serves an Ingress naming no class and reads only the class annotation
	gkeAnn := owner == platform.GKE && setting != "none"
	switch {
	case from == "":
		want = ""
	// a GKE class annotation on GKE picks ingress-gce whatever the kind, gce-internal internal, gce public, the add-on on
	case from == platform.GKE && gkeAnn:
		want = map[bool]string{true: Internal, false: External}[internal]
	// ingress-gce serves one naming no class, public with no class annotation, another cloud's keys it never reads
	case from == platform.GKE && kind != "Ingress named class":
		want = External
	// the default class is the source's own controller's on EKS and AKS, which reads its own key, the LBC's default scheme internal as its flag reads, AGIC's private IP a controller-wide setting the export can't show
	case kind == "Ingress default class" && from == platform.EKS:
		want = map[bool]string{true: External, false: Internal}[own && !internal]
	// AGIC's use-private-ip true makes it private, false leaves it to the controller-wide USE_PRIVATE_IP, which the export can't show
	// https://azure.github.io/application-gateway-kubernetes-ingress/annotations/#use-private-ip
	case kind == "Ingress default class" && from == platform.AKS && own && internal:
		want = Internal
	// nothing the export shows serves it on the source, or a setting it can't show decides, a class it doesn't hold, no default class, another cloud's class annotation
	default:
		want = ""
	}
	return objs, want, true
}

// proofDecisions are the decisions about a source's exposure, the ones a source its own controllers prove must never raise
var proofDecisions = []string{ExposureOverrideFeature, "exposure/", "ingress-exposure/", "ingress-group/", "ingress-class/"}

// proofAnswer translates, answering every open decision as secure would, internal, keep-source or leave-out, or as public would, external, accept-public or equivalent, so the decisions' defaults are walked too
// it gives back the first translation, the last and its stop
func proofAnswer(t *testing.T, objs []*unstructured.Unstructured, from, to platform.Distribution, src Source, public bool) (first, last *Result, err error) {
	t.Helper()
	// EKS's load balancer class takes the oracle's default kind of cluster, Auto Mode
	order := []string{Internal, KeepSource, LeaveOut, AllowPlain, Equivalent, keepDefaultVariant}
	if public {
		order = []string{External, AcceptPublic, Equivalent, AllowPlain, KeepSource, keepDefaultVariant}
	}
	var earlier []Decision
	for i := range 8 {
		r, err := Translate(objs, from, to, load(t), earlier, src)
		if i == 0 {
			first = r
		}
		if err != nil || len(r.Undecided()) == 0 && !public {
			return first, r, err
		}
		ds := slices.Clone(r.Decisions)
		changed := false
		for j := range ds {
			if open := ds[j].choice() == "" || ds[j].Waiting(); !open && !public {
				continue
			}
			for _, o := range order {
				if slices.Contains(ds[j].Options, o) {
					if ds[j].Choose != o {
						ds[j].Choose, ds[j].Previous, changed = o, "", true
					}
					break
				}
			}
		}
		if !changed {
			return first, r, nil
		}
		earlier = ds
	}
	t.Fatalf("%s to %s: the answers never settle", from, to)
	return nil, nil, nil
}

// check the proof rule over source cloud, target cloud, kind and source setting
// a source its own controllers prove internal, public or no load balancer raises no decision about its exposure, internal or none is never built public, and public is kept public
// a source they don't prove either way is never built public by its defaults or the secure answers, and when the public answers build it public there was a decision to give
// the source's real exposure is read apart from SetDrift's readers, by proofCase, and what the target builds by the keep-source oracle
func TestExposureProofTable(t *testing.T) {
	t.Parallel()
	counts := map[string]int{}
	var mu sync.Mutex
	count := func(k string) {
		mu.Lock()
		defer mu.Unlock()
		counts[k]++
	}
	t.Run("cases", func(t *testing.T) {
		for _, from := range proofSources {
			for _, to := range lbClouds {
				for _, kind := range proofKinds {
					for _, setting := range proofSettings {
						for _, mode := range proofModes {
							name := fmt.Sprintf("%s to %s, %s, %s, mode %q", proofSourceName(from), to, kind, setting, mode)
							t.Run(name, func(t *testing.T) {
								t.Parallel()
								objs, want, ok := proofCase(t, from, kind, setting)
								if !ok {
									count("skipped")
									return
								}
								src := Source{ComponentsKnown: true, Addons: []string{"httpLoadBalancing"}, AddonsRead: true, LBCScheme: "internal", Mode: mode}
								// within one cloud a translation needs a target profile
								if from == to {
									src.Profile = setProfile(t, to, nil)
								}
								first, secure, err := proofAnswer(t, objs, from, to, src, false)
								_, public, perr := proofAnswer(t, objs, from, to, src, true)
								asked := first != nil && slices.ContainsFunc(first.Decisions, func(d Decision) bool {
									return slices.ContainsFunc(proofDecisions, func(p string) bool { return strings.HasPrefix(d.Feature, p) })
								})
								tg := keepTargetOf(from, to, "", "")
								builtBy := func(r *Result) string {
									if r == nil {
										return builtNone
									}
									tg := tg
									if r.Variant != nil {
										tg = keepTargetOf(from, to, r.Variant.Name, "")
									}
									b, _ := keepWritten(t, keepCase{name: name, objs: objs}, r, tg)
									return b
								}
								built := builtNone
								if err == nil {
									built = builtBy(secure)
								}
								switch want {
								case Internal, exposureNone:
									count("provable internal")
									if asked {
										t.Errorf("proven %s, asked %+v", want, first.Decisions)
									}
									if err == nil && (built == builtPublic || built == builtUnsure && from != to) {
										t.Errorf("proven %s, built %s", want, built)
									}
								case External:
									count("provable public")
									if asked {
										t.Errorf("proven public, asked %+v", first.Decisions)
									}
									if err != nil {
										t.Errorf("proven public, stopped: %v", err)
									} else if built != builtPublic && built != builtUnsure && built != builtNone && !(mode == ModeTargetDefaults && built == builtInternal) {
										// target-defaults may write the target's internal default over a public source, the README naming it
										t.Errorf("proven public, built %s", built)
									}
								default:
									count("unknown")
									if err == nil && built == builtPublic {
										t.Errorf("not proven, built public by default: %+v", secure.Decisions)
									}
									// any decision counts here, one offering a public answer is the ask, like equivalent for an internal Ingress the target serves only public
									if perr == nil && builtBy(public) == builtPublic && len(first.Decisions) == 0 {
										t.Errorf("not proven, public with nothing asked: %+v", first.Decisions)
									}
									if first != nil && len(first.Decisions) > 0 {
										count("unknown asked")
									}
								}
							})
						}
					}
				}
			}
		}
	})
	t.Logf("outcomes %v", counts)
	if counts["provable internal"] == 0 || counts["provable public"] == 0 || counts["unknown asked"] == 0 {
		t.Errorf("a row of the outcome table is empty: %v", counts)
	}
}

// proofSourceName names a source for a test, unknown for none
func proofSourceName(d platform.Distribution) string {
	if d == "" {
		return "unknown"
	}
	return string(d)
}

// check the unknown-source decision says what happens: written internal by default across clouds, holding the translation within one, and naming accept-public and the decisions file
func TestExposureOverrideText(t *testing.T) {
	t.Parallel()
	ing := u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop, annotations: {alb.ingress.kubernetes.io/scheme: internet-facing}}\nspec: {ingressClassName: corp, rules: [{host: shop.acme.com}]}")
	const feature = ExposureOverrideFeature + "Ingress/shop/shop"
	for _, from := range []platform.Distribution{platform.AKS, platform.GKE} {
		r := overridden(t, []*unstructured.Unstructured{ing}, from, platform.EKS, Source{}, feature)
		d := r.Decisions[slices.IndexFunc(r.Decisions, func(d Decision) bool { return d.Feature == feature })]
		for _, want := range []string{
			"isn't proven internal or public on the source",
			"class corp, which none of " + load(t).For(from).Name + "'s own controllers SetDrift knows is shown to serve",
			"It's written with EKS's internal setting by default (keep-source)",
			"To make it internet-facing, choose accept-public for " + feature + " in " + DecisionsFile,
			"an IngressClass of that name the export doesn't hold may be",
		} {
			if !strings.Contains(d.What, want) {
				t.Errorf("from %s: %q doesn't say %q", from, d.What, want)
			}
		}
		if strings.Contains(d.What, "kept internal by default") || strings.Contains(d.What, "default IngressClass") {
			t.Errorf("from %s: %q", from, d.What)
		}
		if got := rendered(t, ing, r).GetAnnotations()["alb.ingress.kubernetes.io/scheme"]; got != "internal" {
			t.Errorf("from %s: written %q by default, want internal", from, got)
		}
		p := patchFor(r, "Ingress", "shop")
		if p == nil || !slices.ContainsFunc(p.Why, func(w string) bool {
			return strings.Contains(w, "kept internal on EKS, its exposure on the source isn't proven by default")
		}) {
			t.Errorf("from %s: why %+v", from, p)
		}
	}
	// within one cloud keep-source writes the source's settings back, so the decision has no default and says the translation holds
	ing = u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop}\nspec: {ingressClassName: corp, rules: [{host: shop.acme.com}]}")
	src := Source{Profile: objProfile(t, platform.EKS, "Ingress/shop/shop", map[string]string{"metadata.annotations.alb.ingress.kubernetes.io/scheme": "internet-facing"})}
	r := overridden(t, []*unstructured.Unstructured{ing}, platform.EKS, platform.EKS, src, feature)
	if d := r.Undecided(); len(d) != 1 || !strings.Contains(d[0].What, "The translation holds until you choose") {
		t.Errorf("within EKS: %+v", d)
	}
	// a Service from an export that doesn't say its cloud is asked about, internal by default, whatever target keys it carries, by the target-access decision when it carries the target's own keys
	svc := u(t, "apiVersion: v1\nkind: Service\nmetadata: {name: web, namespace: shop, annotations: {service.beta.kubernetes.io/aws-load-balancer-security-groups: sg-1}}\nspec: {type: LoadBalancer, ports: [{port: 80}]}")
	r, err := Translate([]*unstructured.Unstructured{svc}, "", platform.EKS, load(t), nil, Source{ComponentsKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(r.Decisions, func(d Decision) bool { return d.Feature == TargetAccessFeature+"Service/shop/web" }); i < 0 || r.Decisions[i].Default != Internal {
		t.Errorf("unknown source: %+v", r.Decisions)
	}
	// with none of the target's keys on it, the exposure decision asks it
	bare := u(t, "apiVersion: v1\nkind: Service\nmetadata: {name: web, namespace: shop}\nspec: {type: LoadBalancer, ports: [{port: 80}]}")
	rb, err := Translate([]*unstructured.Unstructured{bare}, "", platform.EKS, load(t), nil, Source{ComponentsKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(rb.Decisions, func(d Decision) bool { return d.Feature == "exposure/shop/web" }); i < 0 || rb.Decisions[i].Default != Internal || !strings.Contains(rb.Decisions[i].What, "written internal on EKS by default") {
		t.Errorf("unknown source, no keys: %+v", rb.Decisions)
	}
	if got := rendered(t, bare, rb).GetAnnotations()[awsScheme]; got != "internal" {
		t.Errorf("unknown source, no keys: written %q", got)
	}
	if got := rendered(t, svc, r).GetAnnotations()[awsScheme]; got != "internal" {
		t.Errorf("unknown source: written %q", got)
	}
	// a classless Ingress names the default IngressClass, never one of its name
	ing = u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop, annotations: {alb.ingress.kubernetes.io/scheme: internet-facing}}\nspec: {rules: [{host: shop.acme.com}]}")
	r = overridden(t, []*unstructured.Unstructured{ing}, platform.AKS, platform.EKS, Source{}, feature)
	if d := r.Decisions[slices.IndexFunc(r.Decisions, func(d Decision) bool { return d.Feature == feature })]; strings.Contains(d.What, "of that name") {
		t.Errorf("classless: %q", d.What)
	}
}

// check a mode is a request, never proof: an EKS Ingress of another cloud's class, unproven on EKS, is asked about under every mode, internal by default, never public by it
// the review's repros, a classless one naming gce by annotation going to AKS and one of class azure-alb-external going to GKE
func TestExposureModeNotProof(t *testing.T) {
	t.Parallel()
	const feature = ExposureOverrideFeature + "Ingress/shop/shop"
	for _, c := range []struct {
		ing string
		to  platform.Distribution
	}{
		{"apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop, annotations: {kubernetes.io/ingress.class: gce}}\nspec: {rules: [{host: shop.acme.com}]}", platform.AKS},
		{"apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop}\nspec: {ingressClassName: azure-alb-external, rules: [{host: shop.acme.com}]}", platform.GKE},
	} {
		for _, mode := range proofModes {
			ing := u(t, c.ing)
			r, err := Translate([]*unstructured.Unstructured{ing}, platform.EKS, c.to, load(t), nil, Source{Mode: mode})
			if err != nil {
				t.Fatal(err)
			}
			if i := slices.IndexFunc(r.Decisions, func(d Decision) bool { return d.Feature == feature }); i < 0 || r.Decisions[i].Default != KeepSource {
				t.Errorf("to %s, mode %s: %+v", c.to, mode, r.Decisions)
			}
			tg := keepTargetOf(platform.EKS, c.to, "", "")
			if b, _ := keepWritten(t, keepCase{objs: []*unstructured.Unstructured{ing}}, r, tg); b == builtPublic {
				t.Errorf("to %s, mode %s: built public by default", c.to, mode)
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

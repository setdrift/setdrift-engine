// checks that every catalog key of a target that may change who connects, from an export that doesn't say its cloud, is the target-access decision and dropped by default, and that a neutral one isn't asked about
// with the r5 review's probes on every target, GKE's global access beside AKS's internal key and EKS's PrivateLink switch, and the Ingress ranges that let in no address in common asked with no default

package translate

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// foreignIngress is the Ingress every case here plants keys on, served internal by another cloud's controller, as TestUnknownSourceTargetIngressAccessKeys's, its annotations and spec
// one of the target's own class is the target's controller's on the source, read as it is
func foreignIngress(to platform.Distribution) (map[string]string, string) {
	rules := "rules: [{http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 80}}}}]}}]"
	if to == platform.GKE {
		return map[string]string{"alb.ingress.kubernetes.io/scheme": "internal"}, "{ingressClassName: alb, " + rules + "}"
	}
	return map[string]string{"kubernetes.io/ingress.class": "gce-internal"}, "{" + rules + "}"
}

// unknownRun translates one Service or Ingress carrying ann from an export that doesn't say its cloud to target to, with the decisions given, and gives back the result and the object's annotations after its patch
func unknownRun(t *testing.T, m *capability.Map, to platform.Distribution, kind string, ann map[string]string, decs []Decision) (*Result, *Patch, map[string]string) {
	t.Helper()
	var o *unstructured.Unstructured
	if kind == "Service" {
		o = &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": map[string]any{"name": "web", "namespace": "shop"}, "spec": map[string]any{"type": "LoadBalancer", "ports": []any{map[string]any{"port": int64(80)}}}}}
	} else {
		base, spec := foreignIngress(to)
		o = u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata:\n  name: web\n  namespace: shop\nspec: "+spec)
		for k, v := range ann {
			base[k] = v
		}
		ann = base
	}
	o.SetAnnotations(maps.Clone(ann))
	r, err := Translate([]*unstructured.Unstructured{o}, platform.Unknown, to, m, append(slices.Clone(autoMode), decs...), Source{})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, kind, "web")
	obj := o.DeepCopy().Object
	if p != nil {
		for _, op := range p.Ops {
			applyOp(t, obj, op)
		}
	}
	final := (&unstructured.Unstructured{Object: obj}).GetAnnotations()
	if final == nil {
		final = map[string]string{}
	}
	return r, p, final
}

// targetAccessCount gives back how many target-access decisions a result asks
func targetAccessCount(r *Result) int {
	n := 0
	for _, d := range r.Decisions {
		if strings.HasPrefix(d.Feature, TargetAccessFeature) {
			n++
		}
	}
	return n
}

// plantedName gives back a key a catalog entry names, a prefix made a key
func plantedName(k string) string {
	if strings.HasSuffix(k, "-") || strings.HasSuffix(k, ".") {
		return k + "tcp-80"
	}
	return k
}

// check that each catalog key of every target, planted alone on a Service or Ingress of an export that doesn't say its cloud, is asked about and dropped by default unless its effect is neutral, which is carried with no decision
// it fails on e87fda8a, which asked only about access and exposure keys and carried every widening setting, like GKE's global access, with no decision
func TestUnknownSourceCatalogKeysByEffect(t *testing.T) {
	m := load(t)
	counts := map[string]int{}
	for _, to := range lbClouds {
		pl := m.For(to)
		svc := map[string]bool{}
		for _, k := range pl.Translate.LoadBalancer.RegistryKeys() {
			svc[k.Key] = true
		}
		for _, k := range pl.CatalogKeys() {
			kind := "Ingress"
			if svc[k] {
				kind = "Service"
			}
			key := plantedName(k)
			eff := pl.AccessEffect(key)
			name := fmt.Sprintf("unknown to %s, %s, %s (%s)", to, kind, key, eff)
			r, p, final := unknownRun(t, m, to, kind, map[string]string{key: "true"}, nil)
			n := targetAccessCount(r)
			switch {
			case eff == capability.Neutral && n != 0:
				t.Errorf("%s: %d target-access decisions for a neutral key", name, n)
			case eff != capability.Neutral && n != 1:
				t.Errorf("%s: %d target-access decisions, want one", name, n)
			case eff != capability.Neutral && p != nil && p.Delete:
				counts["left out"]++
			// the target's own internal annotation is written back for the exposure, so only another value is kept
			case eff != capability.Neutral && final[key] != "" && final[key] != pl.Translate.LoadBalancer.Internal[key] && final[key] != pl.Translate.Ingress.Internal[key]:
				t.Errorf("%s: kept by default: %v", name, final)
			}
			counts[string(eff)]++
		}
	}
	t.Logf("%v", counts)
	if counts[string(capability.Widens)] < 20 || counts[string(capability.Narrows)] < 15 || counts[string(capability.Neutral)] < 60 {
		t.Errorf("too few keys walked: %v", counts)
	}
}

// check the r5 review's probes on every target: AKS's internal key with GKE's global access, and EKS's PrivateLink switch off, are asked about on their own cloud and never carried there by default
func TestUnknownSourceWideningProbes(t *testing.T) {
	m := load(t)
	probes := []struct {
		owner platform.Distribution
		ann   map[string]string
		key   string
	}{
		{platform.GKE, map[string]string{"service.beta.kubernetes.io/azure-load-balancer-internal": "true", "networking.gke.io/internal-load-balancer-allow-global-access": "true"}, "networking.gke.io/internal-load-balancer-allow-global-access"},
		{platform.EKS, map[string]string{"service.beta.kubernetes.io/aws-load-balancer-scheme": "internal", "service.beta.kubernetes.io/aws-load-balancer-inbound-sg-rules-on-private-link-traffic": "off"}, "service.beta.kubernetes.io/aws-load-balancer-inbound-sg-rules-on-private-link-traffic"},
	}
	n := 0
	for _, pr := range probes {
		for _, to := range lbClouds {
			for _, choice := range []string{"", DropKeys, AsWritten} {
				var decs []Decision
				if choice != "" {
					decs = []Decision{{Feature: TargetAccessFeature + "Service/shop/web", Choose: choice}}
				}
				name := fmt.Sprintf("unknown to %s, %v, choice %q", to, pr.ann, choice)
				r, _, final := unknownRun(t, m, to, "Service", pr.ann, decs)
				n++
				if to != pr.owner {
					// another cloud's key does nothing on the target, so it's never carried
					if _, ok := final[pr.key]; ok && targetAccessCount(r) == 0 {
						t.Errorf("%s: %s carried with no decision", name, pr.key)
					}
					continue
				}
				if targetAccessCount(r) != 1 {
					t.Errorf("%s: %d target-access decisions, want one: %+v", name, targetAccessCount(r), r.Decisions)
				}
				_, kept := final[pr.key]
				if kept != (choice == AsWritten) {
					t.Errorf("%s: %s kept %t", name, pr.key, kept)
				}
				if b := builds(to, lbService{ann: final, comps: targetComponents[to]}); choice != AsWritten && b == builtPublic {
					t.Errorf("%s: public on the target: %v", name, final)
				}
			}
		}
	}
	t.Logf("%d probes", n)
}

// check that an Ingress whose target range key and other source ranges let in no address in common is a decision with no default, write-ranges writing the key's CIDRs and leave-out leaving it out
// today only EKS's own controller has an Ingress range key, so no foreign controller reaches it, the map here gives GKE's ingress-gce one, as a future catalog may
func TestUnknownSourceDisjointIngressRanges(t *testing.T) {
	m := load(t)
	gce := &m.For(platform.GKE).Translate.Ingress.Controllers[0]
	gce.Access = append(gce.Access, capability.AccessKey{Key: "networking.gke.io/example-source-ranges", Ranges: true, What: "lets in only these CIDRs"})
	ann := map[string]string{"alb.ingress.kubernetes.io/inbound-cidrs": "192.168.0.0/16", "networking.gke.io/example-source-ranges": "10.0.0.0/8"}
	for _, choice := range []string{"", WriteRanges, LeaveOut} {
		var decs []Decision
		if choice != "" {
			decs = []Decision{{Feature: TargetRangesFeature + "Ingress/shop/web", Choose: choice}}
		}
		r, p, final := unknownRun(t, m, platform.EKS, "Ingress", ann, decs)
		i := slices.IndexFunc(r.Decisions, func(d Decision) bool { return d.Feature == TargetRangesFeature+"Ingress/shop/web" })
		if i < 0 {
			t.Fatalf("choice %q: no target-ranges decision: %+v", choice, r.Decisions)
		}
		if d := r.Decisions[i]; d.Default != "" || !slices.Equal(d.Options, []string{WriteRanges, LeaveOut}) {
			t.Errorf("choice %q: decision %+v, want no default", choice, d)
		}
		switch choice {
		case "":
			if len(r.Undecided()) == 0 {
				t.Errorf("waiting: nothing undecided")
			}
		case WriteRanges:
			if got := final["alb.ingress.kubernetes.io/inbound-cidrs"]; got != "192.168.0.0/16" {
				t.Errorf("write-ranges: inbound-cidrs %q", got)
			}
		case LeaveOut:
			if p == nil || !p.Delete {
				t.Errorf("leave-out: not left out")
			}
		}
	}
}

// check that the source ranges of a Service from an export that doesn't say its cloud are never empty when any reading narrows, so the Service needs no left-out branch
// over every pair of a field, Kubernetes' annotation and AKS's key, each unset, overlapping or apart, on every target
func TestUnknownRangesNeverEmpty(t *testing.T) {
	m := load(t)
	vals := [][]string{nil, {"10.0.0.0/8"}, {"10.1.0.0/16"}, {"192.168.0.0/16"}}
	n := 0
	for _, to := range lbClouds {
		tr := &translator{m: m, from: platform.Unknown, to: to, tgt: m.For(to)}
		for _, spec := range vals {
			for _, annot := range vals {
				for _, az := range vals {
					ann := map[string]string{}
					if annot != nil {
						ann["service.beta.kubernetes.io/load-balancer-source-ranges"] = annot[0]
					}
					if az != nil {
						ann["service.beta.kubernetes.io/azure-allowed-ip-ranges"] = az[0]
					}
					for _, tgt := range []map[string]string{nil, ann} {
						n++
						got, _ := tr.unknownRanges(spec, ann, tgt)
						// AKS's key left on an AKS target is read there, not here
						azRead := az != nil && (to != platform.AKS || tgt != nil)
						if (spec != nil || annot != nil || azRead) && len(got) == 0 {
							t.Errorf("to %s, spec %v, annotation %v, azure %v: no ranges", to, spec, annot, az)
						}
					}
				}
			}
		}
	}
	t.Logf("%d readings", n)
}

// check that an Ingress naming no class from an export that doesn't say its cloud is asked about on GKE, whose controller serves it public, where e87fda8a panicked naming the source
func TestUnknownSourceClasslessIngress(t *testing.T) {
	m := load(t)
	o := u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata:\n  name: web\n  namespace: shop\nspec: {rules: [{http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 80}}}}]}}]}")
	r, err := Translate([]*unstructured.Unstructured{o}, platform.Unknown, platform.GKE, m, nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(r.Decisions, func(d Decision) bool { return d.Feature == "ingress-exposure/shop/web" && d.Default == "" }) {
		t.Errorf("no ingress-exposure decision: %+v", r.Decisions)
	}
}

// pathCase is one way an object can reach its handler, the object and the widening key of the target's it carries, with its value
type pathCase struct {
	name string
	obj  *unstructured.Unstructured
	key  string
	val  string
}

// pathCases gives back a Service, Ingress and Gateway down every path their handling can take on target to, each carrying one of the target's widening keys
// Services of every type and class, Ingresses of each class the target's own controllers serve, another cloud's, a self-managed controller's and none, and Gateways with the key on themselves or their infrastructure
func pathCases(t *testing.T, m *capability.Map, to platform.Distribution) []pathCase {
	t.Helper()
	pl := m.For(to)
	lb := pl.Translate.LoadBalancer
	var out []pathCase
	svcKey, svcVal := lb.Annotation, lb.ExternalValues[0]
	svc := func(name, typ, cls string, key, val string) {
		spec := map[string]any{"type": typ, "ports": []any{map[string]any{"port": int64(80)}}}
		if cls != "" {
			spec["loadBalancerClass"] = cls
		}
		o := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": map[string]any{"name": "web", "namespace": "shop", "annotations": map[string]any{key: val}}, "spec": spec}}
		out = append(out, pathCase{"Service " + name, o, key, val})
	}
	for _, typ := range []string{"LoadBalancer", "ClusterIP", "NodePort"} {
		svc(typ, typ, "", svcKey, svcVal)
	}
	svc("ClusterIP with a class", "ClusterIP", "eks.amazonaws.com/nlb", svcKey, svcVal)
	for _, cls := range []string{"eks.amazonaws.com/nlb", "service.k8s.aws/nlb", "networking.gke.io/l4-regional-external", "example.com/lb"} {
		svc("class "+cls, "LoadBalancer", cls, svcKey, svcVal)
	}
	// a widening setting beside the exposure key, like GKE's global access
	for _, k := range pl.CatalogKeys() {
		if pl.AccessEffect(k) == capability.Widens && slices.ContainsFunc(lb.RegistryKeys(), func(r capability.RegistryKey) bool { return r.Key == k }) && k != svcKey {
			svc("setting "+k, "LoadBalancer", "", plantedName(k), "true")
		}
	}
	// the Ingress's widening key, the target's exposure annotation at its public value, GKE's Ingress has none, its class picks the exposure
	in := pl.Translate.Ingress
	widening := map[platform.Distribution][2]string{platform.EKS: {"alb.ingress.kubernetes.io/scheme", "internet-facing"}, platform.AKS: {"appgw.ingress.kubernetes.io/use-private-ip", "false"}}
	ingKey, ingVal := widening[to][0], widening[to][1]
	rules := "rules: [{http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 80}}}}]}}]"
	ing := func(name, ann, spec string) {
		if ingKey == "" {
			return
		}
		o := u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata:\n  name: web\n  namespace: shop\n  annotations: {"+ann+"\""+ingKey+"\": \""+ingVal+"\"}\nspec: {"+spec+rules+"}")
		out = append(out, pathCase{"Ingress " + name, o, ingKey, ingVal})
	}
	for _, r := range in.Controllers {
		for _, a := range r.Annotations {
			ing("class annotation "+a, "kubernetes.io/ingress.class: "+a+", ", "")
		}
		for _, c := range r.Classes {
			ing("ingressClassName "+c, "", "ingressClassName: "+c+", ")
		}
	}
	ing("another cloud's class", "kubernetes.io/ingress.class: gce-internal, ", "")
	ing("alb", "", "ingressClassName: alb, ")
	ing("nginx", "", "ingressClassName: nginx, ")
	ing("no class", "", "")
	// a Gateway, the key on itself and on its infrastructure
	for _, where := range []string{"metadata", "infrastructure"} {
		o := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "gateway.networking.k8s.io/v1", "kind": "Gateway", "metadata": map[string]any{"name": "web", "namespace": "shop"}, "spec": map[string]any{"gatewayClassName": "envoy", "listeners": []any{map[string]any{"name": "http", "port": int64(80), "protocol": "HTTP"}}}}}
		if where == "metadata" {
			o.SetAnnotations(map[string]string{svcKey: svcVal})
		} else {
			_ = unstructured.SetNestedStringMap(o.Object, map[string]string{svcKey: svcVal}, "spec", "infrastructure", "annotations")
		}
		out = append(out, pathCase{"Gateway key on " + where, o, svcKey, svcVal})
	}
	return out
}

// check that on an export that doesn't say its cloud every path of the Service, Ingress and Gateway handling asks the target-access decision and, by default, drops the target's widening key, so no early return carries it
// it fails on d1a44bc2, whose Ingress of the target's own class returned before the check and kept the key
func TestUnknownSourceEveryPath(t *testing.T) {
	m := load(t)
	n := 0
	for _, to := range lbClouds {
		for _, c := range pathCases(t, m, to) {
			name := fmt.Sprintf("unknown to %s, %s, %s: %s", to, c.name, c.key, c.val)
			r, err := Translate([]*unstructured.Unstructured{c.obj}, platform.Unknown, to, m, autoMode, Source{})
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			n++
			if got := targetAccessCount(r); got != 1 {
				t.Errorf("%s: %d target-access decisions, want one", name, got)
				continue
			}
			p := patchFor(r, c.obj.GetKind(), "web")
			if p == nil {
				t.Errorf("%s: no patch", name)
				continue
			}
			if p.Delete {
				continue
			}
			obj := c.obj.DeepCopy().Object
			for _, op := range p.Ops {
				applyOp(t, obj, op)
			}
			for _, path := range [][]string{{"metadata", "annotations"}, {"spec", "infrastructure", "annotations"}} {
				got, _, _ := unstructured.NestedStringMap(obj, path...)
				if v, ok := got[c.key]; ok && v == c.val {
					t.Errorf("%s: kept in %s: %v", name, strings.Join(path, "."), got)
				}
			}
			switch c.obj.GetKind() {
			case "Service":
				ann := (&unstructured.Unstructured{Object: obj}).GetAnnotations()
				cls, _, _ := unstructured.NestedString(obj, "spec", "loadBalancerClass")
				if typ, _, _ := unstructured.NestedString(obj, "spec", "type"); typ == "LoadBalancer" && builds(to, lbService{ann: ann, class: cls, comps: targetComponents[to]}) == builtPublic {
					t.Errorf("%s: public on the target: %v", name, ann)
				}
			case "Gateway":
				got, _, _ := unstructured.NestedStringMap(obj, "spec", "infrastructure", "annotations")
				for k, v := range m.For(to).Translate.LoadBalancer.Internal {
					if got[k] != v {
						t.Errorf("%s: infrastructure annotations %v, want %s: %s", name, got, k, v)
					}
				}
			}
		}
	}
	t.Logf("%d paths", n)
	if n < 60 {
		t.Errorf("only %d paths", n)
	}
}

// check that a settings map's value has the effect of its strongest setting, an unknown setting or a value that doesn't parse widening
func TestSettingsMapEffects(t *testing.T) {
	m := load(t)
	eks, aks := m.For(platform.EKS), m.For(platform.AKS)
	for _, c := range []struct {
		pl   *capability.Platform
		k, v string
		want capability.Effect
	}{
		{eks, "service.beta.kubernetes.io/aws-load-balancer-attributes", "deletion_protection.enabled=true", capability.Neutral},
		{eks, "service.beta.kubernetes.io/aws-load-balancer-attributes", "deletion_protection.enabled=true,ipv6.deny_all_igw_traffic=false", capability.Widens},
		{eks, "alb.ingress.kubernetes.io/load-balancer-attributes", "ipv6.deny_all_igw_traffic=false", capability.Widens},
		{eks, "alb.ingress.kubernetes.io/load-balancer-attributes", "idle_timeout.timeout_seconds=600", capability.Neutral},
		{eks, "alb.ingress.kubernetes.io/load-balancer-attributes", "example.new_attribute=true", capability.Widens},
		{eks, "alb.ingress.kubernetes.io/load-balancer-attributes", "true", capability.Widens},
		{eks, "service.beta.kubernetes.io/aws-load-balancer-target-group-attributes", "preserve_client_ip.enabled=false", capability.Widens},
		{eks, "service.beta.kubernetes.io/aws-load-balancer-target-group-attributes", "stickiness.enabled=true,stickiness.type=source_ip", capability.Neutral},
		{eks, "service.beta.kubernetes.io/aws-load-balancer-listener-attributes.TCP-80", "tcp.idle_timeout.seconds=400", capability.Neutral},
		{eks, "alb.ingress.kubernetes.io/listener-attributes.HTTPS-443", "routing.http.response.access_control_allow_origin.header_value=*", capability.Widens},
		{aks, "service.beta.kubernetes.io/azure-pip-ip-tags", "RoutingPreference=Internet", capability.Neutral},
		{aks, "service.beta.kubernetes.io/azure-pip-ip-tags", "FirstPartyUsage=/Unprivileged", capability.Widens},
		{aks, "service.beta.kubernetes.io/azure-pip-name", "shop-ip", capability.Widens},
		{eks, "service.beta.kubernetes.io/aws-load-balancer-enable-icmp-for-path-mtu-discovery", "on", capability.Widens},
		{eks, "alb.ingress.kubernetes.io/group.order", "1", capability.Widens},
	} {
		if got := c.pl.AccessEffectOf(c.k, c.v); got != c.want {
			t.Errorf("%s %s=%s: %s, want %s", c.pl.Distribution, c.k, c.v, got, c.want)
		}
	}
	// a neutral value of a settings map is carried with no decision, a widening one is asked about
	for v, want := range map[string]int{"deletion_protection.enabled=true": 0, "ipv6.deny_all_igw_traffic=false": 1} {
		r, _, _ := unknownRun(t, m, platform.EKS, "Service", map[string]string{"service.beta.kubernetes.io/aws-load-balancer-attributes": v}, nil)
		if got := targetAccessCount(r); got != want {
			t.Errorf("attributes %s: %d target-access decisions, want %d", v, got, want)
		}
	}
}

// check that an Application Gateway Ingress Controller annotation SetDrift doesn't list, moved off AKS, is asked about as one that may narrow who connects and never carried, as r7 found override-frontend-port, hostname-extension and rule-priority carried
func TestAGICUnknownKeysAsked(t *testing.T) {
	m := load(t)
	for _, k := range []string{"appgw.ingress.kubernetes.io/override-frontend-port", "appgw.ingress.kubernetes.io/hostname-extension", "appgw.ingress.kubernetes.io/rule-priority"} {
		o := u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata:\n  name: web\n  namespace: shop\n  annotations: {kubernetes.io/ingress.class: azure/application-gateway, \""+k+"\": \"8080\"}\nspec: {rules: [{http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 80}}}}]}}]}")
		r, err := Translate([]*unstructured.Unstructured{o}, platform.AKS, platform.EKS, m, append(slices.Clone(autoMode), Decision{Feature: "ingress-class/azure/application-gateway", Choose: Internal}), Source{})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(r.Decisions, func(d Decision) bool { return d.Feature == "ingress-access/shop/web" && strings.Contains(d.What, k) }) {
			t.Errorf("%s: not asked about: %+v", k, r.Decisions)
		}
		if _, written, removed := annotationOp(patchFor(r, "Ingress", "web"), k); written || !removed {
			t.Errorf("%s: carried", k)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

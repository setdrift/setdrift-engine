// tests the review's probe matrix of load balancer Services, Ingresses and Gateways, from every source to every cloud: by default, with only the answers a translation gives itself, none comes out public or maybe public unless the source's own controllers prove it public, read by the independent oracle

package translate

import (
	"cmp"
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// lbProbe is one object of the matrix, its source and target
type lbProbe struct {
	name     string
	from, to platform.Distribution
	yaml     string
}

// probeRules route an Ingress's every path to shop/web
const probeRules = "rules: [{http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 80}}}}]}}]"

// probeSvc is the shop/web load balancer Service with these annotations and more of its spec
func probeSvc(ann, spec string) string {
	return "apiVersion: v1\nkind: Service\nmetadata:\n  name: web\n  namespace: shop\n  annotations: {" + ann + "}\nspec: {type: LoadBalancer, ports: [{port: 80}]" + spec + "}"
}

// probeIng is the shop/web Ingress with these annotations and more of its spec
func probeIng(ann, spec string) string {
	return "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata:\n  name: web\n  namespace: shop\n  annotations: {" + ann + "}\nspec: {" + spec + probeRules + "}"
}

// probeGw is the shop/web Gateway of a class, with these annotations and more of its spec
func probeGw(ann, cls, infra string) string {
	return "apiVersion: gateway.networking.k8s.io/v1\nkind: Gateway\nmetadata:\n  name: web\n  namespace: shop\n  annotations: {" + ann + "}\nspec: {gatewayClassName: " + cls + ", listeners: [{name: http, port: 80, protocol: HTTP}]" + infra + "}"
}

// lbProbes are the matrix, every probe from a source that doesn't say its cloud to each cloud, then ones from a known cloud
func lbProbes() []lbProbe {
	U, E, A, G := platform.Unknown, platform.EKS, platform.AKS, platform.GKE
	var ps []lbProbe
	add := func(name string, from, to platform.Distribution, y string) {
		ps = append(ps, lbProbe{name, from, to, y})
	}
	for _, to := range []platform.Distribution{E, A, G} {
		// Services, unknown source
		add("svc bare", U, to, probeSvc("", ""))
		add("svc aws scheme internet-facing", U, to, probeSvc(`service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing`, ""))
		add("svc aws scheme internal + attrs deny_all_igw false", U, to, probeSvc(`service.beta.kubernetes.io/aws-load-balancer-scheme: internal, service.beta.kubernetes.io/aws-load-balancer-attributes: "ipv6.deny_all_igw_traffic=false"`, ""))
		add("svc aws attrs IPv6 deny false with spaces/case", U, to, probeSvc(`service.beta.kubernetes.io/aws-load-balancer-scheme: internal, service.beta.kubernetes.io/aws-load-balancer-attributes: " IPv6.Deny_All_IGW_Traffic = false "`, ""))
		add("svc aws attrs dup neutral then widen", U, to, probeSvc(`service.beta.kubernetes.io/aws-load-balancer-scheme: internal, service.beta.kubernetes.io/aws-load-balancer-attributes: "deletion_protection.enabled=true,deletion_protection.enabled=true, ipv6.deny_all_igw_traffic=false"`, ""))
		add("svc aws attrs trailing comma", U, to, probeSvc(`service.beta.kubernetes.io/aws-load-balancer-scheme: internal, service.beta.kubernetes.io/aws-load-balancer-attributes: "deletion_protection.enabled=true,"`, ""))
		add("svc aws attrs empty", U, to, probeSvc(`service.beta.kubernetes.io/aws-load-balancer-scheme: internal, service.beta.kubernetes.io/aws-load-balancer-attributes: ""`, ""))
		add("svc aws attrs only neutral", U, to, probeSvc(`service.beta.kubernetes.io/aws-load-balancer-scheme: internal, service.beta.kubernetes.io/aws-load-balancer-attributes: "deletion_protection.enabled=true"`, ""))
		add("svc aws ip-address-type dualstack internal", U, to, probeSvc(`service.beta.kubernetes.io/aws-load-balancer-scheme: internal, service.beta.kubernetes.io/aws-load-balancer-ip-address-type: dualstack`, ""))
		add("svc aws sg replace", U, to, probeSvc(`service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing, service.beta.kubernetes.io/aws-load-balancer-security-groups: sg-open`, ", loadBalancerSourceRanges: [10.0.0.0/8]"))
		add("svc aws extra sg", U, to, probeSvc(`service.beta.kubernetes.io/aws-load-balancer-extra-security-groups: sg-open`, ""))
		add("svc aws subnets public, no scheme", U, to, probeSvc(`service.beta.kubernetes.io/aws-load-balancer-subnets: subnet-public`, ""))
		add("svc aws type external internet-facing", U, to, probeSvc(`service.beta.kubernetes.io/aws-load-balancer-type: external, service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing`, ""))
		add("svc aws proxy-protocol", U, to, probeSvc(`service.beta.kubernetes.io/aws-load-balancer-scheme: internal, service.beta.kubernetes.io/aws-load-balancer-proxy-protocol: "*"`, ""))
		add("svc aws tg preserve_client_ip false", U, to, probeSvc(`service.beta.kubernetes.io/aws-load-balancer-scheme: internal, service.beta.kubernetes.io/aws-load-balancer-target-group-attributes: "preserve_client_ip.enabled=false"`, ""))
		add("svc aws icmp", U, to, probeSvc(`service.beta.kubernetes.io/aws-load-balancer-scheme: internal, service.beta.kubernetes.io/aws-load-balancer-enable-icmp-for-path-mtu-discovery: "on"`, ""))
		add("svc aws unknown family key", U, to, probeSvc(`service.beta.kubernetes.io/aws-load-balancer-scheme: internal, service.beta.kubernetes.io/aws-load-balancer-brand-new: "x"`, ""))
		add("svc azure internal false", U, to, probeSvc(`service.beta.kubernetes.io/azure-load-balancer-internal: "false"`, ""))
		add("svc azure internal true + pip-name", U, to, probeSvc(`service.beta.kubernetes.io/azure-load-balancer-internal: "true", service.beta.kubernetes.io/azure-pip-name: shop-ip`, ""))
		add("svc azure internal true + allowed-service-tags Internet", U, to, probeSvc(`service.beta.kubernetes.io/azure-load-balancer-internal: "true", service.beta.kubernetes.io/azure-allowed-service-tags: Internet`, ""))
		add("svc azure allowed-ip-ranges 0.0.0.0/0", U, to, probeSvc(`service.beta.kubernetes.io/azure-allowed-ip-ranges: 0.0.0.0/0`, ", loadBalancerSourceRanges: [10.0.0.0/8]"))
		add("svc azure pip-ip-tags unknown", U, to, probeSvc(`service.beta.kubernetes.io/azure-load-balancer-internal: "true", service.beta.kubernetes.io/azure-pip-ip-tags: "FirstPartyUsage=/Unprivileged"`, ""))
		add("svc azure pip-ip-tags routingpref", U, to, probeSvc(`service.beta.kubernetes.io/azure-load-balancer-internal: "true", service.beta.kubernetes.io/azure-pip-ip-tags: "RoutingPreference=Internet"`, ""))
		add("svc azure ipv4 addr only", U, to, probeSvc(`service.beta.kubernetes.io/azure-load-balancer-ipv4: 20.1.2.3`, ""))
		add("svc azure dns label only", U, to, probeSvc(`service.beta.kubernetes.io/azure-dns-label-name: shop`, ""))
		add("svc gke type External", U, to, probeSvc(`networking.gke.io/load-balancer-type: External`, ""))
		add("svc gke Internal + global access", U, to, probeSvc(`networking.gke.io/load-balancer-type: Internal, networking.gke.io/internal-load-balancer-allow-global-access: "true"`, ""))
		add("svc gke ip-addresses only", U, to, probeSvc(`networking.gke.io/load-balancer-ip-addresses: shop-ip`, ""))
		add("svc class gke external", U, to, probeSvc("", ", loadBalancerClass: networking.gke.io/l4-regional-external"))
		add("svc class lbc + no scheme", U, to, probeSvc("", ", loadBalancerClass: service.k8s.aws/nlb"))
		add("svc ranges 0.0.0.0/0 spec", U, to, probeSvc("", ", loadBalancerSourceRanges: [0.0.0.0/0]"))
		add("svc ranges ::/0 spec", U, to, probeSvc("", ", loadBalancerSourceRanges: [\"::/0\"]"))
		add("svc ranges overlapping spec vs annot", U, to, probeSvc(`service.beta.kubernetes.io/load-balancer-source-ranges: "10.0.0.0/8"`, ", loadBalancerSourceRanges: [10.1.0.0/16, 192.168.0.0/16]"))
		add("svc ranges spec + azure allowed disjoint", U, to, probeSvc(`service.beta.kubernetes.io/azure-allowed-ip-ranges: 172.16.0.0/12`, ", loadBalancerSourceRanges: [10.0.0.0/8]"))
		add("svc dualstack ipFamilies", U, to, probeSvc(`service.beta.kubernetes.io/azure-load-balancer-internal: "true"`, ", ipFamilyPolicy: RequireDualStack, ipFamilies: [IPv4, IPv6]"))
		// Ingress, unknown source
		add("ing class alb internet-facing", U, to, probeIng(`alb.ingress.kubernetes.io/scheme: internet-facing`, "ingressClassName: alb, "))
		add("ing class alb auth allow", U, to, probeIng(`alb.ingress.kubernetes.io/scheme: internal, alb.ingress.kubernetes.io/auth-type: oidc, alb.ingress.kubernetes.io/auth-on-unauthenticated-request: allow`, "ingressClassName: alb, "))
		add("ing class alb listen-ports", U, to, probeIng(`alb.ingress.kubernetes.io/scheme: internal, alb.ingress.kubernetes.io/listen-ports: '[{"HTTP": 8080}]'`, "ingressClassName: alb, "))
		add("ing class alb inbound-cidrs 0.0.0.0/0", U, to, probeIng(`alb.ingress.kubernetes.io/scheme: internet-facing, alb.ingress.kubernetes.io/inbound-cidrs: "0.0.0.0/0, ::/0"`, "ingressClassName: alb, "))
		add("ing class alb sg + inbound-cidrs", U, to, probeIng(`alb.ingress.kubernetes.io/scheme: internet-facing, alb.ingress.kubernetes.io/inbound-cidrs: "10.0.0.0/8", alb.ingress.kubernetes.io/security-groups: sg-open`, "ingressClassName: alb, "))
		add("ing class alb lb-attrs deny_igw false", U, to, probeIng(`alb.ingress.kubernetes.io/scheme: internal, alb.ingress.kubernetes.io/ip-address-type: dualstack, alb.ingress.kubernetes.io/load-balancer-attributes: "ipv6.deny_all_igw_traffic=false"`, "ingressClassName: alb, "))
		add("ing class alb group.order", U, to, probeIng(`alb.ingress.kubernetes.io/scheme: internal, alb.ingress.kubernetes.io/group.order: "1"`, "ingressClassName: alb, "))
		add("ing class alb ssl-redirect only", U, to, probeIng(`alb.ingress.kubernetes.io/ssl-redirect: "443"`, "ingressClassName: alb, "))
		add("ing class alb unknown alb key", U, to, probeIng(`alb.ingress.kubernetes.io/scheme: internal, alb.ingress.kubernetes.io/brand-new: x`, "ingressClassName: alb, "))
		add("ing agic use-private-ip false", U, to, probeIng(`appgw.ingress.kubernetes.io/use-private-ip: "false"`, "ingressClassName: azure-application-gateway, "))
		add("ing agic use-private-ip true + unknown appgw key", U, to, probeIng(`appgw.ingress.kubernetes.io/use-private-ip: "true", appgw.ingress.kubernetes.io/brand-new: x`, "ingressClassName: azure-application-gateway, "))
		add("ing gce external class annotation", U, to, probeIng(`kubernetes.io/ingress.class: gce`, ""))
		add("ing gce-internal + allow-http", U, to, probeIng(`kubernetes.io/ingress.class: gce-internal, kubernetes.io/ingress.allow-http: "true"`, ""))
		add("ing gce static ip", U, to, probeIng(`kubernetes.io/ingress.class: gce-internal, kubernetes.io/ingress.global-static-ip-name: shop-ip`, ""))
		add("ing nginx whitelist", U, to, probeIng(`nginx.ingress.kubernetes.io/whitelist-source-range: 10.0.0.0/8`, "ingressClassName: nginx, "))
		add("ing no class", U, to, probeIng("", ""))
		// Gateways
		add("gw gke external class", U, to, probeGw("", "gke-l7-global-external-managed", ""))
		add("gw gke internal class", U, to, probeGw("", "gke-l7-rilb", ""))
		add("gw envoy infra aws internet-facing", U, to, probeGw("", "envoy", `, infrastructure: {annotations: {service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing}}`))
		add("gw envoy infra azure internal false", U, to, probeGw("", "envoy", `, infrastructure: {annotations: {service.beta.kubernetes.io/azure-load-balancer-internal: "false"}}`))
		add("gw envoy infra gke global access", U, to, probeGw("", "envoy", `, infrastructure: {annotations: {networking.gke.io/load-balancer-type: Internal, networking.gke.io/internal-load-balancer-allow-global-access: "true"}}`))
		add("gw envoy bare", U, to, probeGw("", "envoy", ""))
		add("gw aws attrs on infra", U, to, probeGw("", "envoy", `, infrastructure: {annotations: {service.beta.kubernetes.io/aws-load-balancer-scheme: internal, service.beta.kubernetes.io/aws-load-balancer-attributes: "ipv6.deny_all_igw_traffic=false"}}`))
	}
	// known sources
	add("known EKS->AKS svc internal + sg-replace", E, A, probeSvc(`service.beta.kubernetes.io/aws-load-balancer-scheme: internal, service.beta.kubernetes.io/aws-load-balancer-security-groups: sg-x`, ""))
	add("known EKS->GKE svc internet-facing with ranges", E, G, probeSvc(`service.beta.kubernetes.io/aws-load-balancer-type: external, service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing`, ", loadBalancerSourceRanges: [10.0.0.0/8]"))
	add("known EKS->AKS svc internal + attrs deny false", E, A, probeSvc(`service.beta.kubernetes.io/aws-load-balancer-type: external, service.beta.kubernetes.io/aws-load-balancer-scheme: internal, service.beta.kubernetes.io/aws-load-balancer-attributes: "ipv6.deny_all_igw_traffic=false"`, ""))
	add("known AKS->EKS svc internal true + allowed ip", A, E, probeSvc(`service.beta.kubernetes.io/azure-load-balancer-internal: "true", service.beta.kubernetes.io/azure-allowed-ip-ranges: 10.0.0.0/8`, ""))
	add("known AKS->GKE svc public + service tags", A, G, probeSvc(`service.beta.kubernetes.io/azure-allowed-service-tags: AzureFrontDoor.Backend`, ""))
	add("known AKS->EKS svc carrying aws internet-facing (ignored)", A, E, probeSvc(`service.beta.kubernetes.io/azure-load-balancer-internal: "true", service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing`, ""))
	add("known GKE->EKS svc Internal + global access", G, E, probeSvc(`networking.gke.io/load-balancer-type: Internal, networking.gke.io/internal-load-balancer-allow-global-access: "true"`, ""))
	add("known GKE->AKS svc Internal + azure internal false (ignored)", G, A, probeSvc(`networking.gke.io/load-balancer-type: Internal, service.beta.kubernetes.io/azure-load-balancer-internal: "false"`, ""))
	add("known GKE->EKS svc class external", G, E, probeSvc("", ", loadBalancerClass: networking.gke.io/l4-regional-external"))
	add("known EKS->AKS ing alb internal auth allow", E, A, probeIng(`alb.ingress.kubernetes.io/scheme: internal, alb.ingress.kubernetes.io/auth-type: oidc, alb.ingress.kubernetes.io/auth-on-unauthenticated-request: allow`, "ingressClassName: alb, "))
	add("known EKS->GKE ing alb internet-facing inbound-cidrs", E, G, probeIng(`alb.ingress.kubernetes.io/scheme: internet-facing, alb.ingress.kubernetes.io/inbound-cidrs: "10.0.0.0/8"`, "ingressClassName: alb, "))
	add("known AKS->EKS ing agic private", A, E, probeIng(`appgw.ingress.kubernetes.io/use-private-ip: "true"`, "ingressClassName: azure-application-gateway, "))
	add("known GKE->AKS ing gce-internal", G, A, probeIng(`kubernetes.io/ingress.class: gce-internal`, ""))
	add("known GKE->EKS gw rilb", G, E, probeGw("", "gke-l7-rilb", ""))
	add("known AKS->GKE svc ipv6 ranges ::/0", A, G, probeSvc(`service.beta.kubernetes.io/azure-load-balancer-internal: "true"`, ", loadBalancerSourceRanges: [\"::/0\", 0.0.0.0/0]"))
	add("known EKS->EKS same cloud attrs", E, E, probeSvc(`service.beta.kubernetes.io/aws-load-balancer-type: external, service.beta.kubernetes.io/aws-load-balancer-attributes: "ipv6.deny_all_igw_traffic=false"`, ""))
	add("known EKS->AKS gw infra aws internal", E, A, probeGw("", "envoy", `, infrastructure: {annotations: {service.beta.kubernetes.io/aws-load-balancer-scheme: internal}}`))
	add("known EKS->GKE gw infra aws internal", E, G, probeGw("", "envoy", `, infrastructure: {annotations: {service.beta.kubernetes.io/aws-load-balancer-scheme: internal}}`))
	add("known GKE->AKS gw infra gke Internal", G, A, probeGw("", "envoy", `, infrastructure: {annotations: {networking.gke.io/load-balancer-type: Internal}}`))
	add("known AKS->GKE gw infra azure internal", A, G, probeGw("", "envoy", `, infrastructure: {annotations: {service.beta.kubernetes.io/azure-load-balancer-internal: "true"}}`))
	add("known EKS->AKS gw bare envoy", E, A, probeGw("", "envoy", ""))
	add("known AKS->GKE ing class gce from aks", A, G, probeIng(`kubernetes.io/ingress.class: gce`, ""))
	// AGIC's private IP beside its other keys, from a source that doesn't say its cloud
	for _, k := range []string{`appgw.ingress.kubernetes.io/override-frontend-port: "8080"`, `appgw.ingress.kubernetes.io/hostname-extension: "*.shop.example"`, `appgw.ingress.kubernetes.io/rule-priority: "1"`} {
		add("agic private + "+k, U, A, probeIng(`appgw.ingress.kubernetes.io/use-private-ip: "true", `+k, "ingressClassName: azure-application-gateway, "))
	}
	// the class, wherever a source marks one internal in a way the target doesn't read: a class, a Gateway's own or its infrastructure's annotations, an Ingress's class or controller key
	for _, from := range []platform.Distribution{U, E, A, G} {
		for _, to := range []platform.Distribution{E, A, G} {
			if from == to {
				continue
			}
			add("class svc gke internal class", from, to, probeSvc("", ", loadBalancerClass: networking.gke.io/l4-regional-internal"))
			add("class gw rilb", from, to, probeGw("", "gke-l7-rilb", ""))
			add("class gw istio own aws internal", from, to, probeGw(`service.beta.kubernetes.io/aws-load-balancer-scheme: internal`, "istio", ""))
			add("class gw istio own azure internal", from, to, probeGw(`service.beta.kubernetes.io/azure-load-balancer-internal: "true"`, "istio", ""))
			add("class gw istio own gke internal", from, to, probeGw(`networking.gke.io/load-balancer-type: Internal`, "istio", ""))
			add("class gw infra aws internal", from, to, probeGw("", "envoy", `, infrastructure: {annotations: {service.beta.kubernetes.io/aws-load-balancer-scheme: internal}}`))
			add("class gw infra azure internal", from, to, probeGw("", "envoy", `, infrastructure: {annotations: {service.beta.kubernetes.io/azure-load-balancer-internal: "true"}}`))
			add("class gw infra gke internal", from, to, probeGw("", "envoy", `, infrastructure: {annotations: {networking.gke.io/load-balancer-type: Internal}}`))
			add("class ing gce-internal", from, to, probeIng(`kubernetes.io/ingress.class: gce-internal`, ""))
			add("class ing gce", from, to, probeIng(`kubernetes.io/ingress.class: gce`, ""))
			add("class ing spec gce", from, to, probeIng("", "ingressClassName: gce, "))
			add("class ing alb internal", from, to, probeIng(`alb.ingress.kubernetes.io/scheme: internal`, "ingressClassName: alb, "))
			add("class ing agic private", from, to, probeIng(`appgw.ingress.kubernetes.io/use-private-ip: "true"`, "ingressClassName: azure-application-gateway, "))
			add("class ing agc internal", from, to, probeIng("", "ingressClassName: azure-alb-internal, "))
		}
	}
	return ps
}

// probeDefaults translates a probe in a mode, its components known or not, taking every default an open decision has, and tells if one has none, so the translation holds for a person
func probeDefaults(t *testing.T, o *unstructured.Unstructured, from, to platform.Distribution, mode string, known bool) (r *Result, held bool) {
	t.Helper()
	m := load(t)
	earlier := slices.Clone(autoMode)
	for range 8 {
		var err error
		r, err = Translate([]*unstructured.Unstructured{o}, from, to, m, earlier, Source{Mode: mode, ComponentsKnown: known})
		if err != nil {
			return nil, true
		}
		open := r.Undecided()
		if len(open) == 0 {
			return r, false
		}
		ds := slices.Clone(r.Decisions)
		for i := range ds {
			if !slices.ContainsFunc(open, func(d Decision) bool { return d.Feature == ds[i].Feature }) {
				continue
			}
			if ds[i].Default == "" {
				return r, true
			}
			ds[i].Choose, ds[i].Previous = ds[i].Default, ""
		}
		earlier = append(slices.Clone(autoMode), ds...)
	}
	t.Fatalf("%s to %s: the defaults never settle", from, to)
	return nil, false
}

// probeSource is what the source's own controllers build for a probe, by the oracle, with the components the translation was told, unsure for a source that doesn't say its cloud
// a snapshot listing no components on EKS ran neither the Load Balancer Controller nor Auto Mode, so the legacy provider built a Service naming no class
func probeSource(t *testing.T, o *unstructured.Unstructured, from platform.Distribution, known bool) string {
	t.Helper()
	if from == platform.Unknown {
		return builtUnsure
	}
	tg := keepTargetOf(from, from, "", "")
	comps := capability.Components{Known: known}
	tg.comps = comps
	switch o.GetKind() {
	case "Service":
		return keepServiceBuilds(tg, o)
	case "Gateway":
		cls, _, _ := unstructured.NestedString(o.Object, "spec", "gatewayClassName")
		ann := annotationsAt(o.Object, []string{"spec", "infrastructure", "annotations"})
		if _, ok := keepGatewayClasses[from][cls]; ok || keepCloudClass(cls) {
			return keepGatewayBuilds(tg, o)
		}
		if cls == "istio" && len(ann) == 0 {
			ann = o.GetAnnotations()
		}
		return keepAll(generatedCould(from, ann, comps))
	}
	return keepIngressBuilds(tg, o.Object, nil)
}

// probeWritten is what a probe's object builds on the target as the result writes it, by the keep-source oracle, with two controllers it doesn't read
// Istio copies a Gateway's own annotations onto the Service it makes when the Gateway's infrastructure has none
// https://github.com/istio/istio/blob/6b1e24220efb/pilot/pkg/config/kube/gatewaycommon/deploymentcontroller.go#L541-L575
// AKS's Application Gateway Ingress Controller serves class azure-application-gateway on the gateway's private IP only with use-private-ip true, else on its public IP
// https://azure.github.io/application-gateway-kubernetes-ingress/annotations/#use-private-ip
func probeWritten(t *testing.T, o *unstructured.Unstructured, r *Result, from, to platform.Distribution) (string, bool) {
	t.Helper()
	got, same := keepWritten(t, keepCase{objs: []*unstructured.Unstructured{o}}, r, keepTargetOf(from, to, "", ""))
	if got == builtNone {
		return got, same
	}
	out := rendered(t, o, r)
	switch o.GetKind() {
	case "Gateway":
		cls, _, _ := unstructured.NestedString(out.Object, "spec", "gatewayClassName")
		if infra := annotationsAt(out.Object, []string{"spec", "infrastructure", "annotations"}); cls == "istio" && len(infra) == 0 {
			return keepAll(generatedCould(to, out.GetAnnotations(), capability.Components{})), same
		}
	case "Ingress":
		cls, _, _ := unstructured.NestedString(out.Object, "spec", "ingressClassName")
		if to == platform.AKS && cmp.Or(out.GetAnnotations()["kubernetes.io/ingress.class"], cls) == "azure-application-gateway" {
			return map[bool]string{true: builtInternal, false: builtPublic}[out.GetAnnotations()["appgw.ingress.kubernetes.io/use-private-ip"] == "true"], same
		}
	}
	return got, same
}

// check that no probe comes out public or maybe public by default, in any mode, unless its source's controllers built it public, a source marking it internal in a way the target doesn't read keeps it internal or asks
// and that the review's two Highs, a Gateway carrying another cloud's internal key and an Ingress of class gce from AKS or an unknown source, never go to GKE public
func TestLBProbeMatrix(t *testing.T) {
	t.Parallel()
	seen := map[string]int{}
	// every mode is a request, never proof, so none may make one public, with a snapshot that lists no components and with none
	for _, mode := range []string{"", ModeMatch, ModeTargetDefaults, ModeSourceFloor} {
		for _, known := range []bool{false, true} {
			for _, pr := range lbProbes() {
				o := u(t, pr.yaml)
				r, held := probeDefaults(t, o, pr.from, pr.to, mode, known)
				if held {
					seen["held"]++
					continue
				}
				got, same := probeWritten(t, o, r, pr.from, pr.to)
				seen[got]++
				if got != builtPublic && got != builtUnsure {
					continue
				}
				// carried as it is with no cloud's exposure key on it, like an Ingress of a class no cloud serves, the controller its cluster installs builds it as it did, nothing marked it internal
				if got == builtUnsure && same && !slices.ContainsFunc(keepExposureKeys, func(k string) bool { _, ok := o.GetAnnotations()[k]; return ok }) {
					continue
				}
				if src := probeSource(t, o, pr.from, known); src != builtPublic {
					t.Errorf("%s to %s, mode %q, components known %t, %s: builds %s by default, the source builds %s, decisions %+v", pr.from, pr.to, mode, known, pr.name, got, src, r.Decisions)
				}
			}
		}
	}
	t.Logf("outcomes %v", seen)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

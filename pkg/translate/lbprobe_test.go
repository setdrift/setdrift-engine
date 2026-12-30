// tests the review's probe matrix of load balancer Services, Ingresses and Gateways, from every source to every cloud: by default, with only the answers a translation gives itself, none comes out public or maybe public unless the source's own controllers prove it public, read by the independent oracle

package translate

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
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

// probeClass is a GatewayClass of a controller, to go after a Gateway's probe, with its parameters ref when one's given
func probeClass(name, ctl, params string) string {
	return "\n---\napiVersion: gateway.networking.k8s.io/v1\nkind: GatewayClass\nmetadata: {name: " + name + "}\nspec: {controllerName: " + ctl + params + "}"
}

// probeEnvoyProxy is the shop/proxy EnvoyProxy with these Service annotations, to go after a Gateway's probe
func probeEnvoyProxy(ann string) string {
	return "\n---\napiVersion: gateway.envoyproxy.io/v1alpha1\nkind: EnvoyProxy\nmetadata: {name: proxy, namespace: shop}\nspec: {provider: {type: Kubernetes, kubernetes: {envoyService: {annotations: {" + ann + "}}}}}"
}

// probeValues is the shop/web ConfigMap holding a chart's values as YAML text, with this one annotation on its Service
func probeValues(k, v string) string {
	return "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: web, namespace: shop}\ndata:\n  values.yaml: |\n    service:\n      type: LoadBalancer\n      annotations:\n        " + k + ": " + strconv.Quote(v) + "\n"
}

// probeApp is the shop/web Argo CD Application holding a chart's values as YAML text, with this one annotation on its Service
func probeApp(k, v string) string {
	return "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: web, namespace: shop}\nspec:\n  source:\n    chart: web\n    helm:\n      values: |\n        service:\n          annotations:\n            " + k + ": " + strconv.Quote(v) + "\n"
}

// probeObjs reads a probe's documents, the probed object first
func probeObjs(t *testing.T, y string) []*unstructured.Unstructured {
	t.Helper()
	var out []*unstructured.Unstructured
	for _, doc := range strings.Split(y, "\n---\n") {
		out = append(out, u(t, doc))
	}
	return out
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
	// a Gateway's own annotations and its infrastructure's, each a cloud's keys, read by Istio's rule, Envoy Gateway's, and a controller SetDrift doesn't know
	// https://github.com/istio/istio/blob/6b1e24220efb/pilot/pkg/config/kube/gatewaycommon/deploymentcontroller.go#L556-L575
	// https://github.com/envoyproxy/gateway/blob/v1.6.1/internal/infrastructure/kubernetes/proxy/resource_provider.go#L231-L242
	internal := map[platform.Distribution]string{
		E: `service.beta.kubernetes.io/aws-load-balancer-scheme: internal`,
		A: `service.beta.kubernetes.io/azure-load-balancer-internal: "true"`,
		G: `networking.gke.io/load-balancer-type: Internal`,
	}
	odd := map[string]string{
		"aws type external": `service.beta.kubernetes.io/aws-load-balancer-type: external`,
		"aws neutral":       `service.beta.kubernetes.io/aws-load-balancer-proxy-protocol: "*"`,
		"azure false":       `service.beta.kubernetes.io/azure-load-balancer-internal: "false"`,
		"gke External":      `networking.gke.io/load-balancer-type: External`,
	}
	controllers := map[string]string{
		"unknown": "",
		"istio":   probeClass("shop", "istio.io/gateway-controller", ""),
		"envoy":   probeClass("shop", "gateway.envoyproxy.io/gatewayclass-controller", ""),
	}
	for _, from := range []platform.Distribution{U, E, A, G} {
		for _, to := range []platform.Distribution{E, A, G} {
			if from == to {
				continue
			}
			for _, ctl := range slices.Sorted(maps.Keys(controllers)) {
				cls := controllers[ctl]
				for _, own := range []platform.Distribution{E, A, G} {
					for _, inf := range []platform.Distribution{E, A, G} {
						if own == inf {
							continue
						}
						add("gw "+ctl+" own "+string(own)+" internal, infra "+string(inf)+" internal", from, to, probeGw(internal[own], "shop", ", infrastructure: {annotations: {"+internal[inf]+"}}")+cls)
					}
					for _, k := range slices.Sorted(maps.Keys(odd)) {
						add("gw "+ctl+" own "+string(own)+" internal, infra "+k, from, to, probeGw(internal[own], "shop", ", infrastructure: {annotations: {"+odd[k]+"}}")+cls)
						add("gw "+ctl+" own "+k+", infra "+string(own)+" internal", from, to, probeGw(odd[k], "shop", ", infrastructure: {annotations: {"+internal[own]+"}}")+cls)
					}
					add("gw "+ctl+" own "+string(own)+" internal, infra empty", from, to, probeGw(internal[own], "shop", ", infrastructure: {annotations: {}}")+cls)
				}
			}
			// an EnvoyProxy its class names, whose Service annotations Envoy Gateway merges over the Gateway's infrastructure's
			for _, own := range []platform.Distribution{E, A, G} {
				for _, k := range slices.Sorted(maps.Keys(odd)) {
					params := ", parametersRef: {group: gateway.envoyproxy.io, kind: EnvoyProxy, name: proxy, namespace: shop}"
					add("gw envoy infra "+string(own)+" internal, class params "+k, from, to, probeGw("", "shop", ", infrastructure: {annotations: {"+internal[own]+"}}")+probeClass("shop", "gateway.envoyproxy.io/gatewayclass-controller", params)+probeEnvoyProxy(odd[k]))
					add("gw envoy infra "+k+", class params "+string(own)+" internal", from, to, probeGw("", "shop", ", infrastructure: {annotations: {"+odd[k]+"}}")+probeClass("shop", "gateway.envoyproxy.io/gatewayclass-controller", params)+probeEnvoyProxy(internal[own]))
				}
			}
			// a chart's values held as text, which SetDrift can't rewrite
			for _, own := range []platform.Distribution{E, A, G} {
				k, v, _ := strings.Cut(internal[own], ": ")
				v = strings.Trim(v, `"`)
				add("text values "+string(own)+" internal", from, to, probeValues(k, v))
				add("text app values "+string(own)+" internal", from, to, probeApp(k, v))
			}
		}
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
	// AGIC's class annotation, which it serves only as azure/application-gateway
	// https://azure.github.io/application-gateway-kubernetes-ingress/ingress-v1/
	for _, from := range []platform.Distribution{U, E, A, G} {
		add("agic annotation public", from, A, probeIng(`kubernetes.io/ingress.class: azure/application-gateway`, ""))
		add("agic annotation private", from, A, probeIng(`kubernetes.io/ingress.class: azure/application-gateway, appgw.ingress.kubernetes.io/use-private-ip: "true"`, ""))
	}
	// an Ingress of a class no cloud knows, marked internal by a controller's key, whose IngressClass the export doesn't hold
	for _, from := range []platform.Distribution{U, E, A, G} {
		for _, to := range []platform.Distribution{E, A, G} {
			if from == to {
				continue
			}
			add("ing unknown class alb internal", from, to, probeIng(`alb.ingress.kubernetes.io/scheme: internal`, "ingressClassName: shop-alb, "))
			add("ing unknown class annotation alb internal", from, to, probeIng(`kubernetes.io/ingress.class: shop-alb, alb.ingress.kubernetes.io/scheme: internal`, ""))
			add("ing unknown class agic private", from, to, probeIng(`appgw.ingress.kubernetes.io/use-private-ip: "true"`, "ingressClassName: shop-agic, "))
		}
	}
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

// probe outcomes besides what the oracle reads: held for an open decision with no default, so the translation holds for a person, failed for a Translate error, a stop
const (
	probeHeld   = "held"
	probeFailed = "failed"
)

// probePublicAnswers are the answers that keep or make an object public, which no decision may take by default
var probePublicAnswers = []string{External, AcceptPublic, AsWritten}

// probeDefaults translates a probe's objects in a mode, its components known or not, taking every default an open decision has, and tells if one has none, held, or the translation failed
func probeDefaults(t *testing.T, objs []*unstructured.Unstructured, from, to platform.Distribution, mode string, known bool) (r *Result, outcome string) {
	t.Helper()
	return probeLayers(t, objs, from, to, Source{Mode: mode, ComponentsKnown: known})
}

// probeLayers translates a probe's objects from a source as probeDefaults does, with its layers as the source says
func probeLayers(t *testing.T, objs []*unstructured.Unstructured, from, to platform.Distribution, src Source) (r *Result, outcome string) {
	t.Helper()
	m := load(t)
	earlier := slices.Clone(autoMode)
	mode := src.Mode
	// within one cloud a target profile says what differs, its first variant
	if from == to {
		src.Profile = profile(t, "target:\n  platform: "+string(to)+"\n  variant: "+m.For(to).VariantNames()[0]+"\n")
	}
	for range 8 {
		var err error
		r, err = Translate(objs, from, to, m, earlier, src)
		if err != nil {
			t.Logf("%s to %s, mode %q: %v", from, to, mode, err)
			return nil, probeFailed
		}
		// a default is what a person who takes only the defaults gets, so none may be public, a public answer is a person's alone
		for _, d := range r.Decisions {
			if slices.Contains(probePublicAnswers, d.Default) {
				t.Errorf("%s to %s, mode %q: %s defaults to %s", from, to, mode, d.Feature, d.Default)
			}
		}
		open := r.Undecided()
		if len(open) == 0 {
			return r, ""
		}
		ds := slices.Clone(r.Decisions)
		for i := range ds {
			if !slices.ContainsFunc(open, func(d Decision) bool { return d.Feature == ds[i].Feature }) {
				continue
			}
			if ds[i].Default == "" {
				return r, probeHeld
			}
			ds[i].Choose, ds[i].Previous = ds[i].Default, ""
		}
		earlier = append(slices.Clone(autoMode), ds...)
	}
	t.Fatalf("%s to %s: the defaults never settle", from, to)
	return nil, ""
}

// probeGatewayReads gives back each set of annotations a Gateway's controller may copy onto the Service it makes, by its GatewayClass among objs, Istio's own class istio without one
// Envoy Gateway copies its infrastructure's, with the Service annotations of the EnvoyProxy its class names over them, and builds nothing while that EnvoyProxy is gone
// Istio copies its infrastructure's when they're set, even empty, else its own
// a controller the oracle doesn't know may copy either map alone or both merged, either one winning
// https://github.com/envoyproxy/gateway/blob/v1.6.1/internal/gatewayapi/translator.go#L497-L506
// https://github.com/envoyproxy/gateway/blob/v1.6.1/internal/infrastructure/kubernetes/proxy/resource_provider.go#L231-L242
// https://github.com/istio/istio/blob/6b1e24220efb/pilot/pkg/config/kube/gatewaycommon/deploymentcontroller.go#L556-L575
func probeGatewayReads(gw map[string]any, objs []map[string]any) (sets []map[string]string, none bool) {
	cls, _, _ := unstructured.NestedString(gw, "spec", "gatewayClassName")
	own := annotationsAt(gw, []string{"metadata", "annotations"})
	infraMap, _, _ := unstructured.NestedFieldNoCopy(gw, "spec", "infrastructure", "annotations")
	_, set := infraMap.(map[string]any)
	infra := annotationsAt(gw, []string{"spec", "infrastructure", "annotations"})
	ctl := ""
	if cls == "istio" {
		ctl = "istio.io/gateway-controller"
	}
	gc := keepFind(objs, "GatewayClass", cls)
	if gc != nil {
		ctl, _, _ = unstructured.NestedString(gc, "spec", "controllerName")
	}
	switch ctl {
	case "gateway.envoyproxy.io/gatewayclass-controller":
		ann := maps.Clone(infra)
		if name, ok, _ := unstructured.NestedString(gc, "spec", "parametersRef", "name"); ok {
			ep := keepFind(objs, "EnvoyProxy", name)
			if ep == nil {
				return nil, true
			}
			maps.Copy(ann, annotationsAt(ep, []string{"spec", "provider", "kubernetes", "envoyService", "annotations"}))
		}
		return []map[string]string{ann}, false
	case "istio.io/gateway-controller":
		if set {
			return []map[string]string{infra}, false
		}
		return []map[string]string{own}, false
	}
	a, b := maps.Clone(own), maps.Clone(infra)
	maps.Copy(a, infra)
	maps.Copy(b, own)
	return []map[string]string{infra, own, a, b}, false
}

// probeTextLine is one "key: value" line of a text holding a chart's values
var probeTextLine = regexp.MustCompile(`(?m)^\s*([A-Za-z0-9./-]+):\s*"?([^"\n]*)"?\s*$`)

// probeText gives back the exposure keys an object's text sets, a chart's values held as YAML, nil when none
func probeText(obj map[string]any) map[string]string {
	var out map[string]string
	var walk func(v any)
	walk = func(v any) {
		switch c := v.(type) {
		case map[string]any:
			for _, x := range c {
				walk(x)
			}
		case []any:
			for _, x := range c {
				walk(x)
			}
		case string:
			for _, m := range probeTextLine.FindAllStringSubmatch(c, -1) {
				if slices.Contains(keepExposureKeys, m[1]) {
					if out == nil {
						out = map[string]string{}
					}
					out[m[1]] = m[2]
				}
			}
		}
	}
	walk(obj)
	return out
}

// probeWorst gives back the most public of what each reading builds
func probeWorst(xs ...string) string {
	for _, w := range []string{builtPublic, builtUnsure, builtInternal} {
		if slices.Contains(xs, w) {
			return w
		}
	}
	return builtNone
}

// probeSource is what the source's own controllers build for a probe, by the oracle, with the components the translation was told, unsure for a source that doesn't say its cloud
// a snapshot listing no components on EKS ran neither the Load Balancer Controller nor Auto Mode, so the legacy provider built a Service naming no class
func probeSource(t *testing.T, objs []*unstructured.Unstructured, from platform.Distribution, known bool) string {
	t.Helper()
	o := objs[0]
	if from == platform.Unknown {
		return builtUnsure
	}
	tg := keepTargetOf(from, from, "", "")
	comps := capability.Components{Known: known}
	tg.comps = comps
	var raw []map[string]any
	for _, x := range objs {
		raw = append(raw, x.Object)
	}
	switch o.GetKind() {
	case "Service":
		return keepServiceBuilds(tg, o)
	case "Ingress":
		if x, ok := probeAGIC(o); ok && from == platform.AKS {
			return x
		}
		x := keepIngressBuilds(tg, o.Object, raw[1:])
		// ingress-gce serves only while the HttpLoadBalancing add-on is on, which no probe's export reads, so it may have built nothing
		// https://docs.cloud.google.com/kubernetes-engine/docs/how-to/load-balance-ingress#disabling_http_load_balancing read 2026-12-30
		if from == platform.GKE {
			return keepAll([]string{x, builtNone})
		}
		return x
	case "Gateway":
		cls, _, _ := unstructured.NestedString(o.Object, "spec", "gatewayClassName")
		if _, ok := keepGatewayClasses[from][cls]; ok || keepCloudClass(cls) {
			return keepGatewayBuilds(tg, o)
		}
		sets, none := probeGatewayReads(o.Object, raw)
		if none {
			return builtNone
		}
		var could []string
		for _, ann := range sets {
			could = append(could, generatedCould(from, ann, comps)...)
		}
		return keepAll(could)
	}
	// a chart's values build the Service its chart makes, by the keys they hold
	return keepAll(generatedCould(from, probeText(o.Object), comps))
}

// probeWritten is what a probe's object builds on the target as the result writes it, by the keep-source oracle, with the controllers it doesn't read
// a self-managed Gateway's controller copies its annotations by its own rule, read by probeGatewayReads, the most public of what each may build
// AKS's Application Gateway Ingress Controller serves its class annotation only as azure/application-gateway, and an IngressClass named azure-application-gateway, on the gateway's private IP only with use-private-ip true, else on its public IP
// https://azure.github.io/application-gateway-kubernetes-ingress/annotations/#use-private-ip
// https://azure.github.io/application-gateway-kubernetes-ingress/ingress-v1/
// a chart's values held as text build the Service its chart makes with the keys they hold, the target's controllers' reading
func probeWritten(t *testing.T, objs []*unstructured.Unstructured, r *Result, from, to platform.Distribution) (string, bool) {
	t.Helper()
	o := objs[0]
	if p := patchFor(r, o.GetKind(), o.GetName()); p != nil && p.Delete {
		return builtNone, false
	}
	out := rendered(t, o, r)
	var raw []map[string]any
	for _, x := range objs[1:] {
		if p := patchFor(r, x.GetKind(), x.GetName()); p == nil || !p.Delete {
			raw = append(raw, rendered(t, x, r).Object)
		}
	}
	switch o.GetKind() {
	case "Service", "Ingress":
	case "Gateway":
		cls, _, _ := unstructured.NestedString(out.Object, "spec", "gatewayClassName")
		if _, ok := keepGatewayClasses[to][cls]; ok || keepCloudClass(cls) {
			break
		}
		sets, none := probeGatewayReads(out.Object, raw)
		if none {
			return builtNone, false
		}
		var xs []string
		for _, ann := range sets {
			xs = append(xs, keepAll(generatedCould(to, ann, capability.Components{})))
		}
		return probeWorst(xs...), keepSame(o, out)
	default:
		return keepAll(generatedCould(to, probeText(out.Object), capability.Components{})), keepSame(o, out)
	}
	got, same := keepWritten(t, keepCase{objs: objs}, r, keepTargetOf(from, to, "", ""))
	// another cloud's key a known source's controllers never read, dropped, leaves its settings the source's own
	same = same || keepSame(probeUnread(o, from), out)
	if got == builtNone || o.GetKind() != "Ingress" || to != platform.AKS {
		return got, same
	}
	if x, ok := probeAGIC(out); ok {
		return x, same
	}
	return got, same
}

// probeAGIC is what AKS's Application Gateway Ingress Controller builds for an Ingress it serves, by its class annotation only as azure/application-gateway, else an IngressClass named azure-application-gateway, and tells if it serves it
// https://azure.github.io/application-gateway-kubernetes-ingress/annotations/#use-private-ip
func probeAGIC(o *unstructured.Unstructured) (string, bool) {
	ann := o.GetAnnotations()
	cls, _, _ := unstructured.NestedString(o.Object, "spec", "ingressClassName")
	byAnn, hasAnn := ann["kubernetes.io/ingress.class"]
	if byAnn != "azure/application-gateway" && (hasAnn || cls != "azure-application-gateway") {
		return "", false
	}
	if b, _ := strconv.ParseBool(ann["appgw.ingress.kubernetes.io/use-private-ip"]); b {
		return builtInternal, true
	}
	return builtPublic, true
}

// probeUnread gives back a copy of an object without the exposure keys of other clouds than a known source's, which its controllers never read
func probeUnread(o *unstructured.Unstructured, from platform.Distribution) *unstructured.Unstructured {
	c := o.DeepCopy()
	if from == platform.Unknown {
		return c
	}
	ann := c.GetAnnotations()
	for k := range ann {
		if d, ok := probeKeyOwners[k]; ok && d != from {
			delete(ann, k)
		}
	}
	c.SetAnnotations(ann)
	return c
}

// probeInternalClasses are the classes a cloud's own controllers serve internal, which say an exposure by their name alone
var probeInternalClasses = []string{"gce-internal", "azure-alb-internal", "networking.gke.io/l4-regional-internal", "networking.gke.io/l4-regional-internal-legacy", "gke-l7-rilb", "gke-l7-rilb-mc", "gke-l7-cross-regional-internal-managed-mc"}

// probeKeyOwners are the clouds whose controllers read each exposure key, the class annotation everyone's
var probeKeyOwners = map[string]platform.Distribution{
	awsScheme: platform.EKS, awsInternal: platform.EKS, eksType: platform.EKS, "alb.ingress.kubernetes.io/scheme": platform.EKS, "alb.ingress.kubernetes.io/group.name": platform.EKS,
	azInternal: platform.AKS, "appgw.ingress.kubernetes.io/use-private-ip": platform.AKS,
	gkeType: platform.GKE, gkeOldType: platform.GKE,
}

// probeMarked tells if anything on a probe's object may have said its exposure on the source: an exposure key the source's controllers may read, any cloud's from a source that doesn't say its cloud, in any of its maps or texts, its infrastructure's included, or a class field naming a cloud's internal class
func probeMarked(o *unstructured.Unstructured, from platform.Distribution) bool {
	read := func(k string) bool {
		d, ok := probeKeyOwners[k]
		return k != "kubernetes.io/ingress.class" && slices.Contains(keepExposureKeys, k) && (!ok || from == platform.Unknown || d == from)
	}
	marked := false
	var walk func(v any)
	walk = func(v any) {
		switch c := v.(type) {
		case map[string]any:
			for k, x := range c {
				marked = marked || read(k)
				walk(x)
			}
		case []any:
			for _, x := range c {
				walk(x)
			}
		}
	}
	walk(o.Object)
	for k := range probeText(o.Object) {
		marked = marked || read(k)
	}
	// the class annotation says an exposure only by naming an internal class, like gce-internal
	for _, f := range [][]string{{"spec", "loadBalancerClass"}, {"spec", "ingressClassName"}, {"spec", "gatewayClassName"}, {"metadata", "annotations", "kubernetes.io/ingress.class"}} {
		v, _, _ := unstructured.NestedString(o.Object, f...)
		marked = marked || slices.Contains(probeInternalClasses, v)
	}
	return marked
}

// check that no probe comes out public or maybe public by default, in any mode, unless its source's controllers built it public, a source marking it internal in a way the target doesn't read keeps it internal or asks
// and that the review's two Highs, a Gateway carrying another cloud's internal key and an Ingress of class gce from AKS or an unknown source, never go to GKE public
// a Translate error is counted apart from a held decision, and neither may come from a probe the oracle reads as safe by default
func TestLBProbeMatrix(t *testing.T) {
	t.Parallel()
	seen := map[string]int{}
	// every mode is a request, never proof, so none may make one public, with a snapshot that lists no components and with none
	for _, mode := range []string{"", ModeMatch, ModeTargetDefaults, ModeSourceFloor} {
		for _, known := range []bool{false, true} {
			for _, pr := range lbProbes() {
				objs := probeObjs(t, pr.yaml)
				o := objs[0]
				r, outcome := probeDefaults(t, objs, pr.from, pr.to, mode, known)
				if outcome != "" {
					seen[outcome]++
					// a stop is how an improper value is flagged, and no probe holds one, so a stop is a safety layer failing where it shouldn't, never a pass
					if outcome == probeFailed {
						t.Errorf("%s to %s, mode %q, components known %t, %s: the translation failed", pr.from, pr.to, mode, known, pr.name)
					}
					continue
				}
				got, same := probeWritten(t, objs, r, pr.from, pr.to)
				seen[got]++
				if got != builtPublic && got != builtUnsure {
					continue
				}
				// carried as it is with nothing on it that says an exposure, like an Ingress of a class no cloud serves, the controller its cluster installs builds it as it did, nothing marked it internal
				if got == builtUnsure && same && !probeMarked(o, pr.from) {
					continue
				}
				if src := probeSource(t, objs, pr.from, known); src != builtPublic {
					t.Errorf("%s to %s, mode %q, components known %t, %s: builds %s by default, the source builds %s, decisions %+v", pr.from, pr.to, mode, known, pr.name, got, src, r.Decisions)
				}
			}
		}
	}
	t.Logf("outcomes %v", seen)
}

// backstopOnly are the probes only the last check of the exposure as written keeps safe, the target's controller is read off the object as written alone
// a class carried as it is that the target serves public, like gce on GKE or AGIC's class annotation on AKS, a GKE external Gateway class from a source that doesn't say its cloud,
// and an Ingress of a class the export can't show, marked internal by a key its source read
var backstopOnly = []string{
	"agic annotation public",
	"class ing gce",
	"known AKS->GKE ing class gce from aks",
	"ing gce external class annotation",
	"gw gke external class",
	"ing unknown class alb internal",
	"ing unknown class annotation alb internal",
	"ing unknown class agic private",
}

// check each layer before the last check of the exposure as written holds alone: with that check off, no probe but backstopOnly's comes out public or maybe public by default unless its source built it public
// so taking any one of them out, like target-access's internal default or target-defaults never making an internal one public, fails here even where the last check would have caught it
func TestLBProbeLayers(t *testing.T) {
	t.Parallel()
	seen := map[string]int{}
	for _, mode := range []string{"", ModeMatch, ModeTargetDefaults, ModeSourceFloor} {
		for _, pr := range lbProbes() {
			if slices.Contains(backstopOnly, pr.name) {
				continue
			}
			objs := probeObjs(t, pr.yaml)
			r, outcome := probeLayers(t, objs, pr.from, pr.to, Source{Mode: mode, backstopOff: true})
			if outcome != "" {
				seen[outcome]++
				if outcome == probeFailed {
					t.Errorf("%s to %s, mode %q, %s: the translation failed", pr.from, pr.to, mode, pr.name)
				}
				continue
			}
			got, same := probeWritten(t, objs, r, pr.from, pr.to)
			seen[got]++
			if got != builtPublic && got != builtUnsure || got == builtUnsure && same && !probeMarked(objs[0], pr.from) {
				continue
			}
			if src := probeSource(t, objs, pr.from, false); src != builtPublic {
				t.Errorf("%s to %s, mode %q, %s: with the last check off, builds %s by default, the source builds %s, decisions %+v", pr.from, pr.to, mode, pr.name, got, src, r.Decisions)
			}
		}
	}
	t.Logf("outcomes %v", seen)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

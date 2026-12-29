// tests the feature notes, the target's equivalent of the export's mesh, monitoring, ingress, load balancing, DNS and registry features said in the README

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// featureNotes translates objects and gives back the notes that start as a feature's do
func featureNotes(t *testing.T, from, to platform.Distribution, docs ...string) []string {
	t.Helper()
	return featureNotesFrom(t, from, to, Source{}, docs...)
}

// featureNotesFrom translates objects with what's known about the source and gives back the notes that start as a feature's do
func featureNotesFrom(t *testing.T, from, to platform.Distribution, src Source, docs ...string) []string {
	t.Helper()
	var objs []*unstructured.Unstructured
	for _, d := range docs {
		objs = append(objs, u(t, d))
	}
	r, err := Translate(objs, from, to, load(t), nil, src)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, n := range r.Notes {
		if strings.HasPrefix(n, "The export uses ") {
			out = append(out, n)
		}
	}
	return out
}

const podMonitoring = `apiVersion: monitoring.googleapis.com/v1
kind: PodMonitoring
metadata: {name: web, namespace: shop}
spec: {selector: {matchLabels: {app: web}}, endpoints: [{port: metrics}]}`

const serviceMonitor = `apiVersion: monitoring.coreos.com/v1
kind: ServiceMonitor
metadata: {name: web, namespace: shop}
spec: {selector: {matchLabels: {app: web}}, endpoints: [{port: metrics}]}`

const virtualNode = `apiVersion: appmesh.k8s.aws/v1beta2
kind: VirtualNode
metadata: {name: web, namespace: shop}
spec: {podSelector: {matchLabels: {app: web}}}`

const envoyFilter = `apiVersion: networking.istio.io/v1alpha3
kind: EnvoyFilter
metadata: {name: web, namespace: shop}
spec: {}`

// check that GKE's Managed Prometheus on AKS names Azure's and the monitors' gap, not the rules', and on GKE itself says nothing
func TestFeatureNoteManagedPrometheus(t *testing.T) {
	notes := featureNotes(t, platform.GKE, platform.AKS, podMonitoring)
	if len(notes) != 1 {
		t.Fatalf("notes %q, want one", notes)
	}
	n := notes[0]
	for _, want := range []string{"Google Cloud Managed Service for Prometheus (PodMonitoring)", "On AKS the equivalent is Azure Monitor managed service for Prometheus", "azmonitoring.coreos.com/v1"} {
		if !strings.Contains(n, want) {
			t.Errorf("note %q doesn't say %q", n, want)
		}
	}
	if strings.Contains(n, "rule groups") {
		t.Errorf("note %q speaks of rules the export doesn't have", n)
	}
	if notes := featureNotes(t, platform.AKS, platform.GKE, podMonitoring); len(notes) != 0 {
		t.Errorf("on GKE, its own feature got notes %q", notes)
	}
}

// check that the Prometheus Operator's monitors get a note on every cloud, since they run anywhere
func TestFeatureNoteOperatorMonitors(t *testing.T) {
	for to, says := range map[platform.Distribution]string{platform.AKS: "group, `azmonitoring.coreos.com/v1`", platform.GKE: "PodMonitorings", platform.EKS: "aws amp create-scraper"} {
		from := platform.EKS
		if to == platform.EKS {
			from = platform.AKS
		}
		notes := featureNotes(t, from, to, serviceMonitor)
		if len(notes) != 1 || !strings.Contains(notes[0], says) || !strings.Contains(notes[0], "carry over as they are") {
			t.Errorf("%s: notes %q, want one saying %q", to, notes, says)
		}
	}
}

// check that retired App Mesh is said retired on every target, its own EKS too, with what to run instead
func TestFeatureNoteRetiredAppMesh(t *testing.T) {
	for to, says := range map[platform.Distribution]string{platform.EKS: "Run Istio yourself", platform.AKS: "On AKS the equivalent is AKS's Istio", platform.GKE: "On GKE the equivalent is Cloud Service Mesh"} {
		// a translation within EKS needs a target profile, so the EKS case comes from another cloud
		from := platform.EKS
		if to == platform.EKS {
			from = platform.AKS
		}
		notes := featureNotes(t, from, to, virtualNode)
		if len(notes) != 1 || !strings.Contains(notes[0], "September 30, 2026") || !strings.Contains(notes[0], says) || !strings.Contains(notes[0], "Write their routing again") {
			t.Errorf("%s: notes %q, want one saying %q", to, notes, says)
		}
	}
}

// check that an EnvoyFilter on AKS gets the add-on's support caveat, and on EKS the note says theres no managed mesh
func TestFeatureNoteIstio(t *testing.T) {
	notes := featureNotes(t, platform.GKE, platform.AKS, envoyFilter)
	if len(notes) != 1 || !strings.Contains(notes[0], "outside its support") || strings.Contains(notes[0], "blocks ProxyConfig") {
		t.Errorf("AKS: notes %q", notes)
	}
	notes = featureNotes(t, platform.GKE, platform.EKS, envoyFilter)
	if len(notes) != 1 || !strings.Contains(notes[0], "EKS has no managed service mesh") {
		t.Errorf("EKS: notes %q", notes)
	}
}

const backendConfig = `apiVersion: cloud.google.com/v1
kind: BackendConfig
metadata: {name: web, namespace: shop}
spec: {healthCheck: {requestPath: /healthz}}`

const managedCertificate = `apiVersion: networking.gke.io/v1
kind: ManagedCertificate
metadata: {name: web, namespace: shop}
spec: {domains: [shop.example.com]}`

const targetGroupBinding = `apiVersion: elbv2.k8s.aws/v1beta1
kind: TargetGroupBinding
metadata: {name: web, namespace: shop}
spec: {serviceRef: {name: web, port: 80}, targetGroupARN: arn, targetType: ip}`

const routePolicy = `apiVersion: alb.networking.azure.io/v1
kind: RoutePolicy
metadata: {name: web, namespace: shop}
spec: {targetRef: {group: gateway.networking.k8s.io, kind: HTTPRoute, name: web}, default: {sessionAffinity: {affinityType: managed-cookie}}}`

const nginxController = `apiVersion: approuting.kubernetes.azure.com/v1alpha1
kind: NginxIngressController
metadata: {name: shop}
spec: {ingressClassName: shop, controllerNamePrefix: shop}`

// check that GKE Ingress's objects on EKS name the controller's annotations for the kinds the export has, and not the FrontendConfig's
func TestFeatureNoteGKEIngress(t *testing.T) {
	notes := featureNotes(t, platform.GKE, platform.EKS, backendConfig, managedCertificate)
	if len(notes) != 1 {
		t.Fatalf("notes %q, want one", notes)
	}
	n := notes[0]
	for _, want := range []string{"GKE Ingress (BackendConfig, ManagedCertificate)", "On EKS the equivalent is the AWS Load Balancer Controller", "healthcheck-path", "create-acm-cert"} {
		if !strings.Contains(n, want) {
			t.Errorf("note %q doesn't say %q", n, want)
		}
	}
	if strings.Contains(n, "ssl-policy") {
		t.Errorf("note %q speaks of a FrontendConfig the export doesn't have", n)
	}
	if notes := featureNotes(t, platform.GKE, platform.AKS, backendConfig); len(notes) != 1 || !strings.Contains(notes[0], "HealthCheckPolicy of `alb.networking.azure.io`") {
		t.Errorf("AKS: notes %q", notes)
	}
}

// check that a TargetGroupBinding on GKE and AKS gets each one's nearest, a standalone NEG and a bring-your-own deployment
func TestFeatureNoteTargetGroupBinding(t *testing.T) {
	for to, says := range map[platform.Distribution]string{platform.GKE: "standalone NEG", platform.AKS: "bring-your-own deployment"} {
		notes := featureNotes(t, platform.EKS, to, targetGroupBinding)
		if len(notes) != 1 || !strings.Contains(notes[0], "the AWS Load Balancer Controller (TargetGroupBinding)") || !strings.Contains(notes[0], says) {
			t.Errorf("%s: notes %q, want one saying %q", to, notes, says)
		}
	}
}

// check that Application Gateway for Containers' cookie affinity on GKE says a GCPBackendPolicy doesn't support it
func TestFeatureNoteApplicationGatewayForContainers(t *testing.T) {
	notes := featureNotes(t, platform.AKS, platform.GKE, routePolicy)
	if len(notes) != 1 || !strings.Contains(notes[0], "doesn't support cookie session affinity") || strings.Contains(notes[0], "Cloud Armor") {
		t.Errorf("notes %q", notes)
	}
}

// check that the application routing add-on on EKS names the controller and says upstream ingress-nginx's maintenance ended
func TestFeatureNoteAppRouting(t *testing.T) {
	notes := featureNotes(t, platform.AKS, platform.EKS, nginxController)
	if len(notes) != 1 || !strings.Contains(notes[0], "IngressClassParams") || !strings.Contains(notes[0], "maintenance ended in March 2026") {
		t.Errorf("notes %q", notes)
	}
}

// appRoutingGateway writes a Gateway in shop of the class given
func appRoutingGateway(name, class string) string {
	return `apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata: {name: ` + name + `, namespace: shop}
spec: {gatewayClassName: ` + class + `, listeners: [{name: http, port: 80, protocol: HTTP}]}`
}

// check that Gateways of class approuting-istio on GKE and EKS name the target's Gateway API controller and its classes, and say only the Gateways' gaps
func TestFeatureNoteAppRoutingGateways(t *testing.T) {
	for to, says := range map[platform.Distribution][]string{
		platform.GKE: {"For its Gateways, on GKE the equivalent is GKE Gateway", "gke-l7-global-external-managed", "gke-l7-rilb", "GCPBackendPolicy"},
		platform.EKS: {"For its Gateways, on EKS the equivalent is the AWS Load Balancer Controller's Gateway API support, from version 2.13.0", "gateway.k8s.aws/alb", "`internet-facing`"},
	} {
		notes := featureNotes(t, platform.AKS, to, appRoutingGateway("web", "approuting-istio"), appRoutingGateway("api", "approuting-istio"), appRoutingGateway("own", "shop"))
		if len(notes) != 1 {
			t.Fatalf("%s: notes %q, want one", to, notes)
		}
		n := notes[0]
		for _, want := range append(says, "AKS's application routing add-on (Gateways shop/api, shop/web of class approuting-istio)") {
			if !strings.Contains(n, want) {
				t.Errorf("%s: note %q doesn't say %q", to, n, want)
			}
		}
		// checking if the Ingress side, which the export doesnt have, is left out, and the Gateway of another class isnt named
		for _, not := range []string{"NginxIngressController", "ingress-nginx", "shop/own"} {
			if strings.Contains(n, not) {
				t.Errorf("%s: note %q says %q", to, n, not)
			}
		}
	}
	// checking if Gateways of another class alone show nothing, and the add-on's own AKS says nothing
	if notes := featureNotes(t, platform.AKS, platform.GKE, appRoutingGateway("own", "shop")); len(notes) != 0 {
		t.Errorf("another class got notes %q", notes)
	}
	if notes := featureNotes(t, platform.EKS, platform.AKS, appRoutingGateway("web", "approuting-istio")); len(notes) != 0 {
		t.Errorf("on AKS itself, notes %q", notes)
	}
}

// check that an export with both an NginxIngressController and an approuting-istio Gateway names both equivalents and both gaps
func TestFeatureNoteAppRoutingBoth(t *testing.T) {
	notes := featureNotes(t, platform.AKS, platform.GKE, nginxController, appRoutingGateway("web", "approuting-istio"))
	if len(notes) != 1 {
		t.Fatalf("notes %q, want one", notes)
	}
	for _, want := range []string{"(NginxIngressController, Gateway shop/web of class approuting-istio)", "On GKE the equivalent is GKE Ingress", "For its Gateways, on GKE the equivalent is GKE Gateway", "FrontendConfig", "HealthCheckPolicy"} {
		if !strings.Contains(notes[0], want) {
			t.Errorf("note %q doesn't say %q", notes[0], want)
		}
	}
	// checking if the NGINX side alone says nothing of Gateways, even with a Gateway of another class
	notes = featureNotes(t, platform.AKS, platform.GKE, nginxController, appRoutingGateway("own", "shop"))
	if len(notes) != 1 || strings.Contains(notes[0], "Gateway") {
		t.Errorf("notes %q", notes)
	}
}

const addonNamespace = `apiVersion: v1
kind: Namespace
metadata: {name: shop, labels: {istio.io/rev: asm-1-24}}`

// check that namespaces labeled with an AKS Istio add-on revision get the add-on's note on GKE, named by the namespaces, and that the add-on's own AKS gets none
func TestFeatureNoteAKSIstioAddon(t *testing.T) {
	notes := featureNotes(t, platform.AKS, platform.GKE, addonNamespace)
	if len(notes) != 1 {
		t.Fatalf("notes %q, want one", notes)
	}
	for _, want := range []string{"AKS's Istio-based service mesh add-on (namespaces shop with istio.io/rev=asm-1-24)", "On GKE the equivalent is Cloud Service Mesh", "`istio.io/rev=asm-managed`"} {
		if !strings.Contains(notes[0], want) {
			t.Errorf("note %q doesn't say %q", notes[0], want)
		}
	}
	if notes := featureNotes(t, platform.GKE, platform.AKS, addonNamespace); len(notes) != 0 {
		t.Errorf("on AKS, the add-on got notes %q", notes)
	}
}

// check that the cluster profile's aks-istio-addon component alone gets the add-on's note, and that the profile's istio, a feature with kinds, adds none without them
func TestFeatureNoteAKSIstioAddonFromProfile(t *testing.T) {
	ns := `apiVersion: v1
kind: Namespace
metadata: {name: shop}`
	notes := featureNotesFrom(t, platform.AKS, platform.EKS, Source{Components: []string{"aks-istio-addon", "istio"}}, ns)
	if len(notes) != 1 || !strings.Contains(notes[0], "(the source cluster's profile lists aks-istio-addon)") || !strings.Contains(notes[0], "EKS has no managed service mesh") {
		t.Errorf("notes %q", notes)
	}
}

// check that namespaces still labeled with an add-on revision get no mesh note when the profile lists the application routing add-on and not the Istio add-on
func TestFeatureNoteAKSAppRoutingLeftoverLabel(t *testing.T) {
	notes := featureNotesFrom(t, platform.AKS, platform.GKE, Source{Components: []string{"aks-app-routing", "coredns"}}, addonNamespace)
	for _, n := range notes {
		if strings.Contains(n, "service mesh") {
			t.Errorf("note %q, want no mesh note", n)
		}
	}
	notes = featureNotesFrom(t, platform.AKS, platform.GKE, Source{Components: []string{"aks-istio-addon"}}, addonNamespace)
	if len(notes) != 1 || !strings.Contains(notes[0], "(namespaces shop with istio.io/rev=asm-1-24)") {
		t.Errorf("profile with the add-on: notes %q", notes)
	}
}

// check that ExternalDNS, known by the profile's component, names the target's provider, the TXT owner gap and the annotation prefix 0.22 changed
func TestFeatureNoteExternalDNS(t *testing.T) {
	ns := `apiVersion: v1
kind: Namespace
metadata: {name: shop}`
	notes := featureNotesFrom(t, platform.GKE, platform.AKS, Source{Components: []string{"external-dns", "kube-dns"}}, ns)
	if len(notes) != 1 || !strings.Contains(notes[0], "(the source cluster's profile lists external-dns)") || !strings.Contains(notes[0], "--provider=azure-private-dns") || !strings.Contains(notes[0], "--txt-owner-id") || !strings.Contains(notes[0], "`external-dns.kubernetes.io/` by default and ignores `external-dns.alpha.kubernetes.io/`") || !strings.Contains(notes[0], "--annotation-prefix=external-dns.alpha.kubernetes.io/") {
		t.Errorf("notes %q", notes)
	}
	if notes := featureNotes(t, platform.GKE, platform.AKS, ns); len(notes) != 0 {
		t.Errorf("without the component: notes %q, want none", notes)
	}
}

// check that ExternalDNS's note says 0.22 needs `--policy` and names the old default, on every target
func TestFeatureNoteExternalDNSPolicy(t *testing.T) {
	ns := `apiVersion: v1
kind: Namespace
metadata: {name: shop}`
	for _, to := range []platform.Distribution{platform.EKS, platform.AKS, platform.GKE} {
		from := platform.GKE
		if to == platform.GKE {
			from = platform.EKS
		}
		notes := featureNotesFrom(t, from, to, Source{Components: []string{"external-dns"}}, ns)
		if len(notes) != 1 || !strings.Contains(notes[0], "From 0.22 ExternalDNS won't start without `--policy`, which before defaulted to `sync`") || !strings.Contains(notes[0], "`--policy=sync`") || !strings.Contains(notes[0], "`--policy=upsert-only`") {
			t.Errorf("to %s: notes %q", to, notes)
		}
	}
}

// check that ExternalDNS's --policy gap is said for a source below 0.22 and one whose version is unknown, and left out at or above it, while the annotation prefix gap is said at every version
func TestFeatureNoteExternalDNSPolicyVersion(t *testing.T) {
	ns := `apiVersion: v1
kind: Namespace
metadata: {name: shop}`
	policy, prefix := "won't start without `--policy`", "--annotation-prefix=external-dns.alpha.kubernetes.io/"
	cases := []struct {
		name     string
		versions map[string]string
		said     bool
	}{
		{"below", map[string]string{"external-dns": "v0.21.0"}, true},
		{"release candidate of 0.22", map[string]string{"external-dns": "v0.22.0-rc.1"}, false},
		{"at", map[string]string{"external-dns": "v0.22.0"}, false},
		{"above", map[string]string{"external-dns": "v0.23.1"}, false},
		{"unknown", nil, true},
		{"not a version", map[string]string{"external-dns": "latest"}, true},
		{"another component's", map[string]string{"kube-dns": "v0.23.0"}, true},
	}
	for _, c := range cases {
		notes := featureNotesFrom(t, platform.GKE, platform.AKS, Source{Components: []string{"external-dns", "kube-dns"}, ComponentVersions: c.versions}, ns)
		if len(notes) != 1 || strings.Contains(notes[0], policy) != c.said || !strings.Contains(notes[0], prefix) || !strings.Contains(notes[0], "--txt-owner-id") {
			t.Errorf("%s: notes %q, want the --policy gap said %v", c.name, notes, c.said)
		}
	}
}

// check that the cloud DNS configuration the profile lists names the target's own, AKS's coredns-custom as stub domains on GKE, an EKS Corefile as coredns-custom entries on AKS and an EKS Auto Mode Corefile as stub domains on GKE
func TestFeatureNoteCoreDNS(t *testing.T) {
	ns := `apiVersion: v1
kind: Namespace
metadata: {name: shop}`
	notes := featureNotesFrom(t, platform.AKS, platform.GKE, Source{Components: []string{"coredns", "aks-coredns-custom"}}, ns)
	if len(notes) != 1 || !strings.Contains(notes[0], "AKS's CoreDNS custom configuration (the source cluster's profile lists aks-coredns-custom)") || !strings.Contains(notes[0], "`stubDomains`") {
		t.Errorf("AKS to GKE: notes %q", notes)
	}
	notes = featureNotesFrom(t, platform.EKS, platform.AKS, Source{Components: []string{"coredns", "eks-coredns-corefile"}}, ns)
	if len(notes) != 1 || !strings.Contains(notes[0], "EKS's CoreDNS Corefile") || !strings.Contains(notes[0], "`.override`") {
		t.Errorf("EKS to AKS: notes %q", notes)
	}
	notes = featureNotesFrom(t, platform.EKS, platform.GKE, Source{Components: []string{"eks-auto-mode-coredns-custom"}}, ns)
	if len(notes) != 1 || !strings.Contains(notes[0], "EKS Auto Mode's custom CoreDNS Corefile") || !strings.Contains(notes[0], "`stubDomains`") {
		t.Errorf("EKS Auto Mode to GKE: notes %q", notes)
	}
	notes = featureNotesFrom(t, platform.GKE, platform.EKS, Source{Components: []string{"kube-dns", "gke-kube-dns-stub-domains"}}, ns)
	if len(notes) != 1 || !strings.Contains(notes[0], "GKE's kube-dns stub domains") || !strings.Contains(notes[0], "`corefile`") {
		t.Errorf("GKE to EKS: notes %q", notes)
	}
}

// check that ACK's Route 53 objects name Config Connector's on GKE, with the gaps of the kinds the export has only
func TestFeatureNoteRoute53(t *testing.T) {
	zone := `apiVersion: route53.services.k8s.aws/v1alpha1
kind: HostedZone
metadata: {name: shop, namespace: shop}
spec: {name: shop.example.com.}`
	notes := featureNotes(t, platform.EKS, platform.GKE, zone)
	if len(notes) != 1 || !strings.Contains(notes[0], "(HostedZone)") || !strings.Contains(notes[0], "Config Connector's Cloud DNS zones") || !strings.Contains(notes[0], "visibility: private") {
		t.Fatalf("notes %q", notes)
	}
	if strings.Contains(notes[0], "routing policies") || strings.Contains(notes[0], "health checks") {
		t.Errorf("note %q, want no RecordSet or HealthCheck gap", notes[0])
	}
}

// check that an Azure Container Registry with cache rules names ECR's pull through cache and the pull identity on EKS
func TestFeatureNoteContainerRegistry(t *testing.T) {
	rule := `apiVersion: containerregistry.azure.com/v1api20241101preview
kind: RegistryCacheRule
metadata: {name: hub, namespace: shop}
spec: {owner: {name: shop}, sourceRepository: docker.io/library/nginx, targetRepository: nginx}`
	notes := featureNotes(t, platform.AKS, platform.EKS, rule)
	if len(notes) != 1 || !strings.Contains(notes[0], "ACK's ECR repositories") || !strings.Contains(notes[0], "Microsoft Artifact Registry") || !strings.Contains(notes[0], "AmazonEC2ContainerRegistryPullOnly") {
		t.Errorf("notes %q", notes)
	}
}

// check that a registry held back from the generic set, as export holds cloud resources in cloud-resources/, still gets its note
func TestFeatureNoteHeldRegistry(t *testing.T) {
	rule := `apiVersion: containerregistry.azure.com/v1api20241101preview
kind: RegistryCacheRule
metadata: {name: hub, namespace: shop}
spec: {owner: {name: shop}, sourceRepository: docker.io/library/nginx, targetRepository: nginx}`
	notes := featureNotesFrom(t, platform.AKS, platform.EKS, Source{Held: []*unstructured.Unstructured{u(t, rule)}})
	if len(notes) != 1 || !strings.Contains(notes[0], "(RegistryCacheRule)") || !strings.Contains(notes[0], "ACK's ECR repositories") {
		t.Errorf("notes %q", notes)
	}
}

// check that a workload identity the profile lists names the target's equivalent, and a row its component shows names the component
func TestFeatureNoteWorkloadIdentity(t *testing.T) {
	ns := `apiVersion: v1
kind: Namespace
metadata: {name: shop}`
	notes := featureNotesFrom(t, platform.EKS, platform.AKS, Source{WorkloadIdentity: []string{"IRSA"}}, ns)
	if len(notes) != 1 || !strings.Contains(notes[0], "IAM roles for service accounts (IRSA) (the source cluster's profile lists workload identity IRSA)") || !strings.Contains(notes[0], "Microsoft Entra Workload ID") {
		t.Errorf("EKS to AKS: notes %q", notes)
	}
	notes = featureNotesFrom(t, platform.AKS, platform.GKE, Source{Components: []string{"azure-workload-identity"}, WorkloadIdentity: []string{"Azure Workload Identity"}}, ns)
	if len(notes) != 1 || !strings.Contains(notes[0], "(the source cluster's profile lists azure-workload-identity)") || !strings.Contains(notes[0], "Workload Identity Federation for GKE") {
		t.Errorf("AKS to GKE: notes %q", notes)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

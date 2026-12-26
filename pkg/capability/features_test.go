// tests the feature table, which features an export's kinds show and what each says on a target

package capability

import (
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that the table loads with every mesh, monitoring, ingress, load balancing, DNS, registry and identity feature, and each other platform has an entry
func TestFeatureTable(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range m.Features {
		names = append(names, f.Name)
	}
	for _, want := range []string{"gke-cloud-service-mesh", "aks-istio-addon", "aws-app-mesh", "istio", "gke-managed-prometheus", "azure-managed-prometheus", "amazon-managed-prometheus", "prometheus-operator-monitors", "aws-load-balancer-controller", "eks-auto-mode-load-balancing", "gke-ingress", "gke-gateway", "application-gateway-for-containers", "application-gateway-ingress-controller", "aks-app-routing", "external-dns", "aks-app-routing-dns", "ack-route53", "aso-dns", "config-connector-dns", "aks-coredns-custom", "eks-coredns-corefile", "eks-auto-mode-coredns-custom", "gke-kube-dns-stub-domains", "ack-ecr", "aso-container-registry", "config-connector-artifact-registry", "eks-irsa", "eks-pod-identity-agent", "azure-workload-identity", "gke-metadata-server"} {
		if !slices.Contains(names, want) {
			t.Errorf("features.yaml has no %s", want)
		}
	}
}

// check that kinds show their features, a feature's own platform gets nothing unless its retired, and gaps follow the kinds in the export
func TestFeaturesOf(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{"PodMonitoring.monitoring.googleapis.com": true, "VirtualNode.appmesh.k8s.aws": true, "ConfigMap.": true}
	var got []string
	for _, f := range m.FeaturesOf(kinds) {
		got = append(got, f.Name)
	}
	if !slices.Equal(got, []string{"aws-app-mesh", "gke-managed-prometheus"}) {
		t.Fatalf("features %v, want aws-app-mesh and gke-managed-prometheus", got)
	}
	gmp, mesh := m.FeaturesOf(kinds)[1], m.FeaturesOf(kinds)[0]
	if gmp.For(platform.GKE) != nil {
		t.Error("GKE's own Managed Prometheus has an entry on GKE")
	}
	if mesh.For(platform.EKS) == nil {
		t.Error("retired App Mesh has no entry on its own EKS")
	}
	// a PodMonitoring without Rules gets the monitors' gap, not the rules'
	gaps := gmp.For(platform.EKS).GapsFor(kinds, "")
	if len(gaps) != 1 || !strings.Contains(gaps[0], "scrape configuration") {
		t.Errorf("gaps on EKS %q, want only the scrape configuration's", gaps)
	}
	kinds["Rules.monitoring.googleapis.com"] = true
	if gaps := gmp.For(platform.EKS).GapsFor(kinds, ""); len(gaps) != 2 {
		t.Errorf("gaps on EKS with Rules %q, want two", gaps)
	}
}

// check that the table's check refuses each kind of mistake
func TestCheckFeaturesRefuses(t *testing.T) {
	ok := map[platform.Distribution]Equivalent{platform.AKS: {Equivalent: "x"}, platform.EKS: {Instead: "y"}}
	cases := []struct {
		name string
		f    Feature
		want string
	}{
		{"category", Feature{Name: "a", Title: "A", Category: "databases", Platform: "gke", On: ok}, "category"},
		{"platform", Feature{Name: "a", Title: "A", Category: "monitoring", Platform: "kind", On: ok}, "platform"},
		{"missing target", Feature{Name: "a", Title: "A", Category: "monitoring", Platform: "gke", On: map[platform.Distribution]Equivalent{platform.AKS: {Equivalent: "x"}}}, "it needs aks and eks"},
		{"own target", Feature{Name: "a", Title: "A", Category: "monitoring", Platform: "aks", On: ok}, "it needs eks and gke"},
		{"empty entry", Feature{Name: "a", Title: "A", Category: "monitoring", Platform: "gke", On: map[platform.Distribution]Equivalent{platform.AKS: {}, platform.EKS: {Instead: "y"}}}, "needs an equivalent"},
		{"kind", Feature{Name: "a", Title: "A", Category: "monitoring", Platform: "gke", Kinds: []string{"podmonitoring"}, On: ok}, "kind.group"},
		{"gap kind", Feature{Name: "a", Title: "A", Category: "monitoring", Platform: "gke", On: map[platform.Distribution]Equivalent{platform.AKS: {Equivalent: "x", Lost: []Gap{{Kinds: []string{"Rules.monitoring.googleapis.com"}, What: "z"}}}, platform.EKS: {Instead: "y"}}}, "isn't one of the feature's"},
		{"pairs with a missing row", Feature{Name: "a", Title: "A", Category: "monitoring", Platform: "gke", On: map[platform.Distribution]Equivalent{platform.AKS: {Equivalent: "x", Features: []string{"nope"}}, platform.EKS: {Instead: "y"}}}, "isn't a row"},
		{"pairs with itself", Feature{Name: "a", Title: "A", Category: "monitoring", Platform: "gke", On: map[platform.Distribution]Equivalent{platform.AKS: {Equivalent: "x", Features: []string{"a"}}, platform.EKS: {Instead: "y"}}}, "the row itself"},
		{"gateway gap without classes", Feature{Name: "a", Title: "A", Category: "ingress", Platform: "gke", On: map[platform.Distribution]Equivalent{platform.AKS: {Equivalent: "x", Lost: []Gap{{Kinds: []string{GatewayKind}, What: "z"}}}, platform.EKS: {Instead: "y"}}}, "isn't one of the feature's"},
		{"gateways without classes", Feature{Name: "a", Title: "A", Category: "ingress", Platform: "gke", On: map[platform.Distribution]Equivalent{platform.AKS: {Equivalent: "x", Gateways: "g"}, platform.EKS: {Instead: "y"}}}, "gateways goes with"},
		{"classes without gateways", Feature{Name: "a", Title: "A", Category: "ingress", Platform: "gke", GatewayClasses: []string{"c"}, On: ok}, "gateways goes with"},
		{"default ingress class not its own", Feature{Name: "a", Title: "A", Category: "ingress", Platform: "gke", IngressClasses: []string{"gce"}, DefaultIngressClass: "nginx", On: ok}, "isn't one of its ingressClasses"},
		{"default load balancer not load balancing", Feature{Name: "a", Title: "A", Category: "ingress", Platform: "gke", DefaultLoadBalancer: true, On: ok}, "needs category load-balancing"},
		{"workload identity not identity", Feature{Name: "a", Title: "A", Category: "monitoring", Platform: "gke", WorkloadIdentity: "IRSA", On: ok}, "needs category identity"},
		{"period", Feature{Name: "a", Title: "A", Category: "monitoring", Platform: "gke", On: map[platform.Distribution]Equivalent{platform.AKS: {Equivalent: "x", Lost: []Gap{{What: "z."}}}, platform.EKS: {Instead: "y"}}}, "closing period"},
		{"gate not a version", Feature{Name: "a", Title: "A", Category: "monitoring", Platform: "gke", On: map[platform.Distribution]Equivalent{platform.AKS: {Equivalent: "x", Lost: []Gap{{What: "z", SourceBelow: "latest"}}}, platform.EKS: {Instead: "y"}}}, "must be a version like 0.22"},
		{"gate a tag", Feature{Name: "a", Title: "A", Category: "monitoring", Platform: "gke", On: map[platform.Distribution]Equivalent{platform.AKS: {Equivalent: "x", Lost: []Gap{{What: "z", SourceAtLeast: "v0.22.0"}}}, platform.EKS: {Instead: "y"}}}, "must be a version like 0.22"},
		{"empty gate range", Feature{Name: "a", Title: "A", Category: "monitoring", Platform: "gke", On: map[platform.Distribution]Equivalent{platform.AKS: {Equivalent: "x", Lost: []Gap{{What: "z", SourceAtLeast: "0.22", SourceBelow: "0.22"}}}, platform.EKS: {Instead: "y"}}}, "must be below its sourceBelow"},
	}
	for _, c := range cases {
		errs := checkFeatures([]Feature{c.f})
		if !strings.Contains(strings.Join(errs, "; "), c.want) {
			t.Errorf("%s: problems %q, want one saying %q", c.name, errs, c.want)
		}
	}
	// a row with gateway classes, a Gateways equivalent on each target and a gap about its Gateways is fine
	gw := Feature{Name: "a", Title: "A", Category: "ingress", Platform: "gke", GatewayClasses: []string{"c"}, On: map[platform.Distribution]Equivalent{platform.AKS: {Equivalent: "x", Gateways: "g", Lost: []Gap{{Kinds: []string{GatewayKind}, What: "z"}}}, platform.EKS: {Instead: "y", Gateways: "g"}}}
	if errs := checkFeatures([]Feature{gw}); len(errs) != 0 {
		t.Errorf("a row with gateway classes: problems %q", errs)
	}
	// a row paired with another platform's row is refused
	g := Feature{Name: "g", Title: "G", Category: "monitoring", Platform: "gke", On: map[platform.Distribution]Equivalent{platform.AKS: {Equivalent: "x"}, platform.EKS: {Instead: "y"}}}
	e := Feature{Name: "e", Title: "E", Category: "monitoring", Platform: "eks", On: map[platform.Distribution]Equivalent{platform.AKS: {Equivalent: "x", Features: []string{"g"}}, platform.GKE: {Equivalent: "z"}}}
	if errs := checkFeatures([]Feature{g, e}); !strings.Contains(strings.Join(errs, "; "), "which is gke's") {
		t.Errorf("paired with another platform's row: problems %q", errs)
	}
	// a kind in two rows is refused too
	a := Feature{Name: "a", Title: "A", Category: "monitoring", Platform: "gke", Kinds: []string{"X.g.io"}, On: ok}
	b := a
	b.Name = "b"
	if errs := checkFeatures([]Feature{a, b}); !strings.Contains(strings.Join(errs, "; "), "also a's") {
		t.Errorf("two rows with one kind: problems %q", errs)
	}
	// two rows of a platform serving a Service naming no class are refused
	l1 := Feature{Name: "l1", Title: "L1", Category: "load-balancing", Platform: "gke", LoadBalancerClasses: []string{"x"}, DefaultLoadBalancer: true, On: ok}
	l2 := l1
	l2.Name, l2.LoadBalancerClasses = "l2", []string{"y"}
	if errs := checkFeatures([]Feature{l1, l2}); !strings.Contains(strings.Join(errs, "; "), "is also served by l1") {
		t.Errorf("two rows serving a Service naming no class: problems %q", errs)
	}
}

// check that GKE serves an Ingress and a Service naming no class, as gce and by its L4 load balancing, AKS a Service by its Azure Standard Load Balancer, EKS a Service by the AWS cloud provider's, and neither an Ingress
func TestNoClassFeature(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if f, cls := m.NoClassFeature(false, platform.GKE); f == nil || f.Name != "gke-ingress" || cls != "gce" {
		t.Errorf("GKE Ingress naming none: %v, %q", f, cls)
	}
	if f, _ := m.NoClassFeature(true, platform.GKE); f == nil || f.Name != "gke-l4-load-balancing" {
		t.Errorf("GKE Service naming none: %v", f)
	}
	if f, _ := m.NoClassFeature(true, platform.AKS); f == nil || f.Name != "aks-standard-load-balancer" {
		t.Errorf("AKS Service naming none: %v", f)
	}
	if f, _ := m.NoClassFeature(false, platform.AKS); f != nil {
		t.Errorf("AKS Ingress naming none: served by %s", f.Name)
	}
	if f, _ := m.NoClassFeature(true, platform.EKS); f == nil || f.Name != "eks-cloud-provider-load-balancer" {
		t.Errorf("EKS Service naming none: %v", f)
	}
	if f, _ := m.NoClassFeature(false, platform.EKS); f != nil {
		t.Errorf("EKS Ingress naming none: served by %s", f.Name)
	}
}

// check that a feature's counterparts on another cloud are the rows its entry names, the rows naming it back, and itself when it runs anywhere, never a retired one
func TestCounterparts(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	names := func(f *Feature, from, to platform.Distribution) []string {
		var out []string
		for _, c := range m.Counterparts(f, from, to) {
			out = append(out, c.Name)
		}
		return out
	}
	for _, c := range []struct {
		feature  string
		from, to platform.Distribution
		want     []string
	}{
		// its entry names Azure's
		{"gke-managed-prometheus", platform.GKE, platform.AKS, []string{"azure-managed-prometheus", "prometheus-operator-monitors"}},
		// Istio stands for itself, and Cloud Service Mesh for it on GKE, App Mesh is retired and stands for nothing
		{"istio", platform.AKS, platform.GKE, []string{"gke-cloud-service-mesh", "istio"}},
		{"gke-cloud-service-mesh", platform.GKE, platform.EKS, []string{"istio"}},
		// on AKS the add-on stands for Istio and for Cloud Service Mesh
		{"istio", platform.GKE, platform.AKS, []string{"aks-istio-addon", "istio"}},
		{"gke-cloud-service-mesh", platform.GKE, platform.AKS, []string{"aks-istio-addon", "istio"}},
		// application routing names GKE Ingress, for its Ingresses, and GKE Gateway, for its Gateways
		{"aks-app-routing", platform.AKS, platform.GKE, []string{"gke-ingress", "gke-gateway"}},
		// GKE Gateway names it back on AKS, beside Application Gateway for Containers, and AGIC names GKE Gateway
		{"gke-gateway", platform.GKE, platform.AKS, []string{"application-gateway-for-containers", "application-gateway-ingress-controller", "aks-app-routing"}},
		// ExternalDNS stands for itself, and on AKS the application routing add-on's managed one for it too
		{"external-dns", platform.GKE, platform.AKS, []string{"external-dns", "aks-app-routing-dns"}},
		{"aks-app-routing-dns", platform.AKS, platform.EKS, []string{"external-dns"}},
		// each cloud's DNS zones and registries from the cluster pair with the other clouds' own
		{"ack-route53", platform.EKS, platform.GKE, []string{"config-connector-dns"}},
		{"aso-container-registry", platform.AKS, platform.GKE, []string{"config-connector-artifact-registry"}},
		// a feature on a cluster of another platform is that platform's own, it pairs with nothing
		{"gke-ingress", platform.AKS, platform.EKS, nil},
	} {
		if got := names(m.Feature(c.feature), c.from, c.to); !slices.Equal(got, c.want) {
			t.Errorf("%s from %s to %s: %v, want %v", c.feature, c.from, c.to, got, c.want)
		}
	}
	if m.Feature("nope") != nil {
		t.Error("a missing feature was found")
	}
}

// check that the ingress controllers' own kinds show their features, and their groups are their platforms', so the objects get a decision too
func TestIngressFeatures(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for kind, want := range map[string]string{
		"TargetGroupBinding.elbv2.k8s.aws":                       "aws-load-balancer-controller",
		"LoadBalancerConfiguration.gateway.k8s.aws":              "aws-load-balancer-controller",
		"IngressClassParams.eks.amazonaws.com":                   "eks-auto-mode-load-balancing",
		"BackendConfig.cloud.google.com":                         "gke-ingress",
		"GCPBackendPolicy.networking.gke.io":                     "gke-gateway",
		"IngressExtension.alb.networking.azure.io":               "application-gateway-for-containers",
		"AzureIngressProhibitedTarget.appgw.ingress.k8s.io":      "application-gateway-ingress-controller",
		"NginxIngressController.approuting.kubernetes.azure.com": "aks-app-routing",
	} {
		fs := m.FeaturesOf(map[string]bool{kind: true})
		if len(fs) != 1 || fs[0].Name != want {
			t.Errorf("%s shows %v, want %s", kind, fs, want)
			continue
		}
		_, group, _ := strings.Cut(kind, ".")
		if owners := m.GroupOwners(group); len(owners) != 1 || string(owners[0]) != fs[0].Platform {
			t.Errorf("group %s is %v's, want %s's", group, owners, fs[0].Platform)
		}
	}
}

// check that GKE's own load balancer classes show its L4 load balancing row, which pairs with the EKS rows serving Service classes either way round and isn't always seen
func TestL4LoadBalancing(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for class, want := range map[string]string{
		"networking.gke.io/l4-regional-external":        "gke-l4-load-balancing",
		"networking.gke.io/l4-regional-internal":        "gke-l4-load-balancing",
		"networking.gke.io/l4-regional-external-legacy": "gke-l4-load-balancing",
		"networking.gke.io/l4-regional-internal-legacy": "gke-l4-load-balancing",
		"service.k8s.aws/nlb":                           "aws-load-balancer-controller",
		"eks.amazonaws.com/nlb":                         "eks-auto-mode-load-balancing",
	} {
		f := m.ClassFeature(class, true, platform.Distribution(m.Feature(want).Platform))
		if f == nil || f.Name != want {
			t.Errorf("%s is served by %v, want %s", class, f, want)
			continue
		}
		// checking the class is one the platform's own mapping names, so the class and the row agree on whose it is
		if owners := m.LoadBalancerClassOwners(class); !slices.Contains(owners, platform.Distribution(f.Platform)) {
			t.Errorf("%s is %v's, want %s's", class, owners, f.Platform)
		}
	}
	// a GKE class on an EKS cluster, or as an ingress class, is no row's
	if f := m.ClassFeature("networking.gke.io/l4-regional-external", true, platform.EKS); f != nil {
		t.Errorf("a GKE class on EKS is %s's", f.Name)
	}
	if f := m.ClassFeature("networking.gke.io/l4-regional-external", false, platform.GKE); f != nil {
		t.Errorf("a load balancer class as an ingress class is %s's", f.Name)
	}
	l4 := m.Feature("gke-l4-load-balancing")
	if l4.AlwaysSeen || l4.Category != "load-balancing" {
		t.Errorf("always seen %v, category %s", l4.AlwaysSeen, l4.Category)
	}
	names := func(f *Feature, from, to platform.Distribution) []string {
		var out []string
		for _, c := range m.Counterparts(f, from, to) {
			out = append(out, c.Name)
		}
		return out
	}
	for _, c := range []struct {
		feature  string
		from, to platform.Distribution
		want     []string
	}{
		{"gke-l4-load-balancing", platform.GKE, platform.EKS, []string{"aws-load-balancer-controller", "eks-auto-mode-load-balancing", "eks-cloud-provider-load-balancer"}},
		{"eks-cloud-provider-load-balancer", platform.EKS, platform.GKE, []string{"gke-l4-load-balancing"}},
		{"eks-cloud-provider-load-balancer", platform.EKS, platform.AKS, []string{"aks-standard-load-balancer"}},
		{"aws-load-balancer-controller", platform.EKS, platform.GKE, []string{"gke-l4-load-balancing", "gke-ingress", "gke-gateway"}},
		{"eks-auto-mode-load-balancing", platform.EKS, platform.GKE, []string{"gke-l4-load-balancing", "gke-ingress"}},
		// AKS's Service load balancer has no class, its row stands for GKE's and the EKS rows serving Service classes either way round
		{"gke-l4-load-balancing", platform.GKE, platform.AKS, []string{"aks-standard-load-balancer"}},
		{"aks-standard-load-balancer", platform.AKS, platform.GKE, []string{"gke-l4-load-balancing"}},
		{"aks-standard-load-balancer", platform.AKS, platform.EKS, []string{"aws-load-balancer-controller", "eks-auto-mode-load-balancing", "eks-cloud-provider-load-balancer"}},
		{"aws-load-balancer-controller", platform.EKS, platform.AKS, []string{"aks-standard-load-balancer", "application-gateway-for-containers", "application-gateway-ingress-controller", "aks-app-routing"}},
	} {
		if got := names(m.Feature(c.feature), c.from, c.to); !slices.Equal(got, c.want) {
			t.Errorf("%s from %s to %s: %v, want %v", c.feature, c.from, c.to, got, c.want)
		}
	}
}

// check that GKE's Config Sync and Backup for GKE pair with their counterparts on AKS and EKS, and those pair back
func TestGitOpsAndBackupFeatures(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		feature  string
		from, to platform.Distribution
		want     []string
	}{
		{"config-sync", platform.GKE, platform.AKS, []string{"flux", "argo-cd"}},
		{"config-sync", platform.GKE, platform.EKS, []string{"flux", "argo-cd", "eks-argo-cd-capability"}},
		{"flux", platform.AKS, platform.GKE, []string{"config-sync", "flux"}},
		{"eks-argo-cd-capability", platform.EKS, platform.GKE, []string{"config-sync", "flux", "argo-cd"}},
		{"backup-for-gke", platform.GKE, platform.AKS, []string{"azure-backup-for-aks", "velero"}},
		{"backup-for-gke", platform.GKE, platform.EKS, []string{"aws-backup-for-eks", "velero"}},
		{"aws-backup-for-eks", platform.EKS, platform.GKE, []string{"backup-for-gke", "velero"}},
	} {
		var got []string
		for _, f := range m.Counterparts(m.Feature(c.feature), c.from, c.to) {
			got = append(got, f.Name)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s from %s to %s pairs with %v, want %v", c.feature, c.from, c.to, got, c.want)
		}
	}
	// the GKE features are always seen, from their definitions, and Azure Backup from its extension's workloads, AWS Backup and the EKS capability for Argo CD never are
	if !m.Feature("config-sync").AlwaysSeen || !m.Feature("backup-for-gke").AlwaysSeen || !m.Feature("azure-backup-for-aks").AlwaysSeen {
		t.Error("config-sync, backup-for-gke and azure-backup-for-aks are always seen")
	}
	if m.Feature("aws-backup-for-eks").AlwaysSeen || m.Feature("eks-argo-cd-capability").AlwaysSeen {
		t.Error("aws-backup-for-eks and eks-argo-cd-capability aren't always seen")
	}
}

// check that the storage, policy and security rows pair each cloud's driver, policy engine and runtime threat detection with the other clouds', and which are always seen
func TestStoragePolicySecurityFeatures(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		feature  string
		from, to platform.Distribution
		want     []string
	}{
		{"aws-ebs-csi-driver", platform.EKS, platform.AKS, []string{"azuredisk-csi-driver"}},
		{"gcp-pd-csi-driver", platform.GKE, platform.EKS, []string{"aws-ebs-csi-driver"}},
		{"azurefile-csi-driver", platform.AKS, platform.GKE, []string{"gcp-filestore-csi-driver"}},
		{"aws-fsx-csi-driver", platform.EKS, platform.GKE, []string{"gke-managed-lustre-csi-driver"}},
		{"gcs-fuse-csi-driver", platform.GKE, platform.EKS, []string{"mountpoint-s3-csi-driver"}},
		{"azureblob-csi-driver", platform.AKS, platform.GKE, []string{"gcs-fuse-csi-driver"}},
		{"azure-policy", platform.AKS, platform.GKE, []string{"gke-policy-controller", "gatekeeper"}},
		{"gke-policy-controller", platform.GKE, platform.AKS, []string{"azure-policy"}},
		{"gatekeeper", platform.GKE, platform.AKS, []string{"azure-policy", "gatekeeper"}},
		{"gatekeeper", platform.AKS, platform.EKS, []string{"gatekeeper"}},
		{"guardduty-runtime-monitoring", platform.EKS, platform.GKE, []string{"container-threat-detection"}},
		{"defender-for-containers", platform.AKS, platform.EKS, []string{"guardduty-runtime-monitoring"}},
	} {
		var got []string
		for _, f := range m.Counterparts(m.Feature(c.feature), c.from, c.to) {
			got = append(got, f.Name)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s from %s to %s pairs with %v, want %v", c.feature, c.from, c.to, got, c.want)
		}
	}
	// a used CSI driver is always seen from the classes, volumes and pod volumes naming it, Policy Controller isn't, its labels aren't documented on any one object
	if !m.Feature("aws-ebs-csi-driver").AlwaysSeen || !m.Feature("gcs-fuse-csi-driver").AlwaysSeen || !m.Feature("guardduty-runtime-monitoring").AlwaysSeen {
		t.Error("the CSI drivers and GuardDuty Runtime Monitoring are always seen")
	}
	if m.Feature("gke-policy-controller").AlwaysSeen {
		t.Error("gke-policy-controller isn't always seen")
	}
	// a ConstraintTemplate shows Gatekeeper
	if fs := m.FeaturesOf(map[string]bool{"ConstraintTemplate.templates.gatekeeper.sh": true}); len(fs) != 1 || fs[0].Name != "gatekeeper" {
		t.Errorf("a ConstraintTemplate shows %v, want gatekeeper", fs)
	}
}

// check that each workload identity the profile lists shows its cloud's row, and one that shows two rows is refused
func TestIdentityFeature(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for mode, want := range map[string]string{"IRSA": "eks-irsa", "Azure Workload Identity": "azure-workload-identity", "GKE Workload Identity": "gke-metadata-server"} {
		if f := m.IdentityFeature(mode); f == nil || f.Name != want || f.Category != "identity" {
			t.Errorf("%s shows %v, want %s", mode, f, want)
		}
	}
	if f := m.IdentityFeature(""); f != nil {
		t.Errorf("no workload identity shows %s, want none", f.Name)
	}
	ok := map[platform.Distribution]Equivalent{platform.AKS: {Equivalent: "x"}, platform.EKS: {Instead: "y"}}
	a := Feature{Name: "a", Title: "A", Category: "identity", Platform: "gke", WorkloadIdentity: "IRSA", On: ok}
	b := Feature{Name: "b", Title: "B", Category: "identity", Platform: "gke", WorkloadIdentity: "IRSA", On: ok}
	if errs := checkFeatures([]Feature{a, b}); !strings.Contains(strings.Join(errs, "; "), "workload identity IRSA is also a's") {
		t.Errorf("two rows of one workload identity: problems %q", errs)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

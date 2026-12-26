// tests that the profile lists the ingress and gateway classes, the CSI drivers, the workload identities and the node provisioning the cloud runs

package profile

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/capability"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that ingress and gateway classes are listed by name with their controllers and the default, sorted
func TestBuildClasses(t *testing.T) {
	p := Build(objects(t, `
apiVersion: networking.k8s.io/v1
kind: IngressClass
metadata:
  name: nginx
  annotations: {ingressclass.kubernetes.io/is-default-class: "true"}
spec: {controller: k8s.io/ingress-nginx}
`, `
apiVersion: networking.k8s.io/v1
kind: IngressClass
metadata: {name: alb}
spec: {controller: ingress.k8s.aws/alb}
`, `
apiVersion: gateway.networking.k8s.io/v1
kind: GatewayClass
metadata: {name: gke-l7-rilb}
spec: {controllerName: networking.gke.io/gateway}
`))
	want := []*snapshotv1alpha1.ProfileClass{
		{Name: "alb", Controller: "ingress.k8s.aws/alb"},
		{Name: "nginx", Controller: "k8s.io/ingress-nginx", Default: true},
	}
	// checking if the ingress classes are listed sorted, with only nginx the default
	if !reflect.DeepEqual(p.IngressClasses, want) {
		t.Errorf("ingress classes %v, want %v", p.IngressClasses, want)
	}
	// checking if the gateway class is listed with its controller
	if len(p.GatewayClasses) != 1 || p.GatewayClasses[0].Name != "gke-l7-rilb" || p.GatewayClasses[0].Controller != "networking.gke.io/gateway" {
		t.Errorf("gateway classes %v", p.GatewayClasses)
	}
	// checking if each class is evidence with where it was found
	if !slices.Contains(evidence(p), "gateway class gke-l7-rilb (networking.gke.io/gateway) <- gateway.networking.k8s.io/GatewayClass gke-l7-rilb") {
		t.Errorf("evidence %v", evidence(p))
	}
}

// check that the registered CSI drivers are listed, the managed ones that run no workload in the cluster included
func TestBuildCSIDrivers(t *testing.T) {
	p := Build(objects(t, `
apiVersion: storage.k8s.io/v1
kind: CSIDriver
metadata: {name: ebs.csi.eks.amazonaws.com}
spec: {attachRequired: true}
`, `
apiVersion: storage.k8s.io/v1
kind: CSIDriver
metadata: {name: efs.csi.aws.com}
spec: {attachRequired: false}
`))
	// checking if both drivers are listed, sorted
	if want := []string{"ebs.csi.eks.amazonaws.com", "efs.csi.aws.com"}; !slices.Equal(p.CsiDrivers, want) {
		t.Errorf("CSI drivers %v, want %v", p.CsiDrivers, want)
	}
}

// check that ServiceAccounts annotated for a cloud identity give its way once each, and one without an annotation gives none
func TestBuildWorkloadIdentity(t *testing.T) {
	p := Build(objects(t, `
apiVersion: v1
kind: ServiceAccount
metadata:
  name: shop
  namespace: acme
  annotations: {eks.amazonaws.com/role-arn: "arn:aws:iam::111122223333:role/shop"}
`, `
apiVersion: v1
kind: ServiceAccount
metadata:
  name: orders
  namespace: acme
  annotations: {eks.amazonaws.com/role-arn: "arn:aws:iam::111122223333:role/orders"}
`, `
apiVersion: v1
kind: ServiceAccount
metadata:
  name: cart
  namespace: acme
  annotations: {azure.workload.identity/client-id: 00000000-0000-0000-0000-000000000000}
`, `
apiVersion: v1
kind: ServiceAccount
metadata:
  name: web
  namespace: acme
  annotations: {iam.gke.io/gcp-service-account: web@example-project.iam.gserviceaccount.com}
`, `
apiVersion: v1
kind: ServiceAccount
metadata: {name: default, namespace: acme}
`))
	// checking if each way is listed once, sorted
	if want := []string{"Azure Workload Identity", "GKE Workload Identity", "IRSA"}; !slices.Equal(p.WorkloadIdentity, want) {
		t.Errorf("workload identity %v, want %v", p.WorkloadIdentity, want)
	}
	// checking if both IRSA ServiceAccounts are evidence
	ev := evidence(p)
	if !slices.Contains(ev, "workload identity IRSA <- ServiceAccount acme/shop") || !slices.Contains(ev, "workload identity IRSA <- ServiceAccount acme/orders") {
		t.Errorf("evidence %v", ev)
	}
}

// check that EKS Auto Mode and AKS node auto provisioning are listed from their node classes, and the identity agents from their images
func TestBuildManagedComponents(t *testing.T) {
	p := Build(objects(t, `
apiVersion: eks.amazonaws.com/v1
kind: NodeClass
metadata: {name: default}
spec: {role: shop-nodes}
`, `
apiVersion: karpenter.azure.com/v1beta1
kind: AKSNodeClass
metadata: {name: default}
spec: {imageFamily: Ubuntu}
`, `
apiVersion: karpenter.azure.com/v1beta1
kind: AKSNodeClass
metadata: {name: system-surge}
spec: {imageFamily: Ubuntu}
`, `
apiVersion: apps/v1
kind: DaemonSet
metadata: {name: eks-pod-identity-agent, namespace: kube-system}
spec:
  template:
    spec:
      containers:
      - {name: agent, image: registry.example.com/eks/eks-pod-identity-agent:v0.2.7}
`, `
apiVersion: apps/v1
kind: Deployment
metadata: {name: azure-wi-webhook-controller-manager, namespace: kube-system}
spec:
  template:
    spec:
      containers:
      - {name: manager, image: mcr.microsoft.com/oss/v2/azure/workload-identity/webhook:v1.5.1}
`, `
apiVersion: apps/v1
kind: DaemonSet
metadata: {name: gke-metadata-server, namespace: kube-system}
spec:
  template:
    spec:
      containers:
      - {name: gke-metadata-server, image: gke.gcr.io/gke-metadata-server:gke_metadata_server_20260928.00_p0}
`))
	var got []string
	// going over the components, each as role, name and where it was found
	for _, c := range p.Components {
		got = append(got, c.Role+" "+c.Name+" "+c.Version+" <- "+c.Workload)
	}
	want := []string{
		"identity azure-workload-identity v1.5.1 <- apps/Deployment kube-system/azure-wi-webhook-controller-manager",
		"identity eks-pod-identity-agent v0.2.7 <- apps/DaemonSet kube-system/eks-pod-identity-agent",
		"identity gke-metadata-server gke_metadata_server_20260928.00_p0 <- apps/DaemonSet kube-system/gke-metadata-server",
		"node-autoscaling aks-node-auto-provisioning  <- karpenter.azure.com/AKSNodeClass default",
		"node-autoscaling eks-auto-mode  <- eks.amazonaws.com/NodeClass default",
	}
	// checking if each is listed once, AKS's under its first node class
	if !slices.Equal(got, want) {
		t.Errorf("components\n%v\nwant\n%v", got, want)
	}
	// checking if a component without a version reads without a trailing space as evidence
	if !slices.Contains(evidence(p), "node-autoscaling eks-auto-mode <- eks.amazonaws.com/NodeClass default") {
		t.Errorf("evidence %v", evidence(p))
	}
}

// check that the mesh and monitoring objects list the feature they show once each, under the first object found, and the Prometheus Operator's monitors apart from the operator
func TestBuildMeshAndMonitoringFeatures(t *testing.T) {
	p := Build(objects(t, `
apiVersion: mesh.cloud.google.com/v1beta1
kind: ControlPlaneRevision
metadata: {name: asm-managed, namespace: istio-system}
`, `
apiVersion: monitoring.googleapis.com/v1
kind: PodMonitoring
metadata: {name: api, namespace: shop}
`, `
apiVersion: monitoring.googleapis.com/v1
kind: ClusterPodMonitoring
metadata: {name: shop}
`, `
apiVersion: azmonitoring.coreos.com/v1
kind: ServiceMonitor
metadata: {name: api, namespace: shop}
`, `
apiVersion: monitoring.coreos.com/v1
kind: PrometheusRule
metadata: {name: shop-alerts, namespace: shop}
`, `
apiVersion: monitoring.coreos.com/v1
kind: ServiceMonitor
metadata: {name: api, namespace: shop}
`, `
apiVersion: monitoring.coreos.com/v1
kind: Prometheus
metadata: {name: main, namespace: monitoring}
`))
	var got []string
	// going over the components, each as role, name and where it was found
	for _, c := range p.Components {
		got = append(got, c.Role+" "+c.Name+" <- "+c.Workload)
	}
	want := []string{
		"observability azure-managed-prometheus <- azmonitoring.coreos.com/ServiceMonitor shop/api",
		"observability gke-managed-prometheus <- monitoring.googleapis.com/ClusterPodMonitoring shop",
		"observability prometheus-operator-monitors <- monitoring.coreos.com/PrometheusRule shop/shop-alerts",
		"service-mesh gke-cloud-service-mesh <- mesh.cloud.google.com/ControlPlaneRevision istio-system/asm-managed",
	}
	// checking if each feature is listed once, and a Prometheus object, which only the operator acts on, shows none
	if !slices.Equal(got, want) {
		t.Errorf("components\n%v\nwant\n%v", got, want)
	}
}

// check that a cluster whose only Managed Prometheus objects are GlobalRules still lists the feature
func TestBuildGlobalRulesOnly(t *testing.T) {
	p := Build(objects(t, `
apiVersion: monitoring.googleapis.com/v1
kind: GlobalRules
metadata: {name: shop-slos}
`))
	var got []string
	for _, c := range p.Components {
		got = append(got, c.Role+" "+c.Name+" <- "+c.Workload)
	}
	if want := []string{"observability gke-managed-prometheus <- monitoring.googleapis.com/GlobalRules shop-slos"}; !slices.Equal(got, want) {
		t.Errorf("components %v, want %v", got, want)
	}
}

// check that the ingress and load balancing controllers' objects list their features once each, the first object found naming it
func TestBuildIngressFeatures(t *testing.T) {
	p := Build(objects(t, `
apiVersion: cloud.google.com/v1
kind: BackendConfig
metadata: {name: web, namespace: shop}
`, `
apiVersion: networking.gke.io/v1
kind: ManagedCertificate
metadata: {name: web, namespace: shop}
`, `
apiVersion: alb.networking.azure.io/v1
kind: IngressExtension
metadata: {name: web, namespace: shop}
`, `
apiVersion: approuting.kubernetes.azure.com/v1alpha1
kind: NginxIngressController
metadata: {name: shop}
`, `
apiVersion: eks.amazonaws.com/v1
kind: IngressClassParams
metadata: {name: alb}
`))
	var got []string
	for _, c := range p.Components {
		got = append(got, c.Role+" "+c.Name+" <- "+c.Workload)
	}
	slices.Sort(got)
	want := []string{
		"ingress aks-app-routing <- approuting.kubernetes.azure.com/NginxIngressController shop",
		"ingress application-gateway-for-containers <- alb.networking.azure.io/IngressExtension shop/web",
		"ingress gke-ingress <- cloud.google.com/BackendConfig shop/web",
		"load-balancer eks-auto-mode-load-balancing <- eks.amazonaws.com/IngressClassParams alb",
	}
	if !slices.Equal(got, want) {
		t.Errorf("components\n%v\nwant\n%v", got, want)
	}
}

// check that the DNS zones and records, the container registries and the application routing add-on's ExternalDNS objects list their features once each, on each cloud
func TestBuildDNSAndRegistryFeatures(t *testing.T) {
	p := Build(objects(t, `
apiVersion: route53.services.k8s.aws/v1alpha1
kind: HostedZone
metadata: {name: shop-acme-com, namespace: shop}
`, `
apiVersion: route53.services.k8s.aws/v1alpha1
kind: RecordSet
metadata: {name: www, namespace: shop}
`, `
apiVersion: ecr.services.k8s.aws/v1alpha1
kind: Repository
metadata: {name: shop-web, namespace: shop}
`, `
apiVersion: network.azure.com/v1api20180501
kind: DnsZonesARecord
metadata: {name: www, namespace: shop}
`, `
apiVersion: containerregistry.azure.com/v1api20230701
kind: Registry
metadata: {name: acmeshop, namespace: shop}
`, `
apiVersion: approuting.kubernetes.azure.com/v1alpha1
kind: ClusterExternalDNS
metadata: {name: shop}
`, `
apiVersion: dns.cnrm.cloud.google.com/v1beta1
kind: DNSManagedZone
metadata: {name: shop-acme-com, namespace: shop}
`, `
apiVersion: artifactregistry.cnrm.cloud.google.com/v1beta1
kind: ArtifactRegistryRepository
metadata: {name: shop, namespace: shop}
`))
	var got []string
	for _, c := range p.Components {
		got = append(got, c.Role+" "+c.Name+" <- "+c.Workload)
	}
	slices.Sort(got)
	want := []string{
		"dns-records ack-route53 <- route53.services.k8s.aws/HostedZone shop/shop-acme-com",
		"dns-records aks-app-routing-dns <- approuting.kubernetes.azure.com/ClusterExternalDNS shop",
		"dns-records aso-dns <- network.azure.com/DnsZonesARecord shop/www",
		"dns-records config-connector-dns <- dns.cnrm.cloud.google.com/DNSManagedZone shop/shop-acme-com",
		"registry ack-ecr <- ecr.services.k8s.aws/Repository shop/shop-web",
		"registry aso-container-registry <- containerregistry.azure.com/Registry shop/acmeshop",
		"registry config-connector-artifact-registry <- artifactregistry.cnrm.cloud.google.com/ArtifactRegistryRepository shop/shop",
	}
	if !slices.Equal(got, want) {
		t.Errorf("components\n%v\nwant\n%v", got, want)
	}
}

// check that every kind of the feature table's DNS and registry features with kinds is one the profile reads, so diff pairs them whichever kind a cluster has
func TestDNSAndRegistryKindsProfiled(t *testing.T) {
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range m.Features {
		if f.Category != "dns" && f.Category != "registry" {
			continue
		}
		for _, k := range f.Kinds {
			kind, group, _ := strings.Cut(k, ".")
			if featureKinds[group+"/"+kind].name != f.Name {
				t.Errorf("%s is %s's in the feature table, the profile doesn't read it", k, f.Name)
			}
		}
	}
}

// check that every kind the profile reads a feature from is that feature's in the capability map's feature table, so translate's notes and the profile name it the same
func TestFeatureKindsMatchTable(t *testing.T) {
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	for gk, k := range featureKinds {
		group, kind, _ := strings.Cut(gk, "/")
		fs := m.FeaturesOf(map[string]bool{kind + "." + group: true})
		if len(fs) != 1 || fs[0].Name != k.name {
			t.Errorf("%s is %s in the profile, the feature table has %v", gk, k.name, fs)
		}
	}
}

// check that each group whose definitions show a feature has kinds in featureKinds, all of one feature, so a definition of it names the same feature whatever kind it defines
func TestDefinedFeaturesHaveOneFeature(t *testing.T) {
	for group := range definedFeatures {
		names := map[string]bool{}
		for gk, k := range featureKinds {
			if strings.HasPrefix(gk, group+"/") {
				names[k.name] = true
			}
		}
		if len(names) != 1 {
			t.Errorf("%s shows %d features in featureKinds, want 1", group, len(names))
		}
	}
}

// check that every feature the table says is always seen is a name the profile gives, from a kind, a workload or a workload identity, so diff counts its absence only when the profile would list it
func TestAlwaysSeenFeaturesAreProfiled(t *testing.T) {
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	profiled := map[string]bool{}
	for _, k := range featureKinds {
		profiled[k.name] = true
	}
	for _, k := range components {
		profiled[k.name] = true
	}
	for _, k := range csiDriverComponents {
		profiled[k.name] = true
	}
	profiled[aksIstioAddon.name] = true
	profiled[guardDuty.name] = true
	modes := map[string]bool{}
	for _, id := range identityAnnotations {
		modes[id.mode] = true
	}
	for _, f := range m.Features {
		// checking if a workload identity the profile lists shows the row, if so the profile lists it that way too
		if f.WorkloadIdentity != "" {
			if !modes[f.WorkloadIdentity] {
				t.Errorf("%s is shown by workload identity %s, which the profile never lists", f.Name, f.WorkloadIdentity)
			}
			profiled[f.Name] = true
		}
	}
	for _, f := range m.Features {
		if f.AlwaysSeen && !profiled[f.Name] {
			t.Errorf("%s is always seen, but the profile never lists it", f.Name)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

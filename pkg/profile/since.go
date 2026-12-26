// names the components the profile lists that v0.6.1 never did, so diff leaves them out of the components line against a snapshot of v0.6.1 or before

package profile

// newComponents are the names the profile lists that v0.6.1's never did, read from kinds, ConfigMaps, node classes, the cloud's own workloads and images it didnt know
// every other name it lists v0.6.1 listed too, since_test.go fails for a name in neither, so a component added later goes here
var newComponents = []string{
	// read from kinds, see featureKinds in classes.go
	"ack-ecr", "ack-route53", "aks-app-routing-dns", "application-gateway-for-containers", "application-gateway-ingress-controller",
	"aso-container-registry", "aso-dns", "azure-managed-prometheus", "backup-for-gke", "config-connector-artifact-registry",
	"config-connector-dns", "config-sync", "eks-auto-mode-load-balancing", "gke-cloud-service-mesh", "gke-gateway", "gke-ingress",
	"gke-managed-prometheus", "prometheus-operator-monitors",
	// read from node classes, see managedProvisioning in classes.go
	"eks-auto-mode", "aks-node-auto-provisioning",
	// read from ConfigMaps, see dns.go
	"aks-coredns-custom", "eks-coredns-corefile", "gke-kube-dns-stub-domains",
	// the cloud's own workloads, which v0.6.1 listed under the upstream name, see renamed and aksIstioAddon in components.go
	"aks-app-routing", "aks-istio-addon", "gke-cloud-logging",
	// images v0.6.1 didnt know, see components in components.go
	"amazon-cloudwatch-observability", "azure-cni-cilium", "azure-monitor-container-insights", "azure-policy", "azure-workload-identity",
	"azurefile-csi-driver", "eks-pod-identity-agent", "gcp-filestore-csi-driver", "gcs-fuse-csi-driver", "gke-metadata-server",
	"gke-secret-manager", "node-local-dns", "retina",
}

// NewComponents gives back the names of the components the profile lists that a snapshot of v0.6.1, diff's featuresSince, or before never lists
func NewComponents() map[string]bool {
	out := map[string]bool{}
	for _, n := range newComponents {
		out[n] = true
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

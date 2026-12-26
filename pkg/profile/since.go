// names the components the profile lists that v0.6.1 never did, so diff leaves them out of the components line against a snapshot of v0.6.1 or before
// and names an older snapshot's cloud components as the current profile does, v0.6.1 listed some under the upstream name

package profile

import (
	"slices"
	"strings"

	"google.golang.org/protobuf/proto"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// newComponents are the names the profile lists that v0.6.1's never did, read from kinds, ConfigMaps, node classes, the cloud's own workloads and images it didnt know
// every other name it lists v0.6.1 listed too, since_test.go fails for a name in neither, so a component added later goes here
var newComponents = []string{
	// read from kinds, see featureKinds in classes.go
	"ack-ecr", "ack-route53", "aks-app-routing-dns", "application-gateway-for-containers", "application-gateway-ingress-controller",
	"aso-container-registry", "aso-dns", "aws-app-mesh", "azure-managed-prometheus", "backup-for-gke", "config-connector-artifact-registry",
	"config-connector-dns", "config-sync", "eks-auto-mode-load-balancing", "gke-cloud-service-mesh", "gke-gateway", "gke-ingress",
	"gke-managed-prometheus", "prometheus-operator-monitors",
	// read from kinds and its backup extension's workloads, see featureKinds in classes.go and azureBackup in components.go
	"azure-backup-for-aks",
	// read from Argo CD's Applications and notifications ConfigMap, see argoCDCapability in classes.go
	"eks-argo-cd-capability",
	// read from node classes, see managedProvisioning in classes.go
	"eks-auto-mode", "aks-node-auto-provisioning",
	// read from ConfigMaps, see dns.go
	"aks-coredns-custom", "eks-coredns-corefile", "gke-kube-dns-stub-domains",
	// read from EKS Auto Mode's NodeClasses, see autoModeCoreDNS in dns.go
	"eks-auto-mode-coredns-custom",
	// read from LoadBalancer Services, see loadbalancers.go
	"aks-standard-load-balancer", "eks-cloud-provider-load-balancer", "gke-l4-load-balancing",
	// the cloud's own workloads, which v0.6.1 listed under the upstream name, see renamed and aksIstioAddon in components.go
	"aks-app-routing", "aks-istio-addon", "gke-cloud-logging",
	// images v0.6.1 didnt know, see components in components.go
	"amazon-cloudwatch-observability", "azure-cni-cilium", "azure-monitor-container-insights", "azure-policy", "azure-workload-identity",
	"azurefile-csi-driver", "eks-pod-identity-agent", "gcp-filestore-csi-driver", "gcs-fuse-csi-driver", "gke-metadata-server",
	"gke-secret-manager", "node-local-dns", "retina",
	// CSI drivers read from what uses them, see csiDriverComponents in classes.go and csi.go
	"aws-fsx-csi-driver", "azureblob-csi-driver", "azurelustre-csi-driver", "gke-managed-lustre-csi-driver", "mountpoint-s3-csi-driver",
	// the clouds' runtime threat detection, read from their agents, and GKE's Policy Controller, read from its labels, see components.go and gkePolicyController in classes.go
	"container-threat-detection", "defender-for-containers", "guardduty-runtime-monitoring", "gke-policy-controller",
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

// AsCurrent takes the profile of a snapshot of v0.6.1 or before and gives back a copy naming the cloud's own components as the current profile does, by the workload each was found in
// v0.6.1 listed GKE's anetd and fluentbit-gke and AKS's add-on istiods under the upstream name, cilium, fluent-bit and istio, and its network plugin as cilium for anetd
// a component run yourself keeps its name, its workload isnt the cloud's, and one listed twice once renamed is kept once
func AsCurrent(p *snapshotv1alpha1.Profile) *snapshotv1alpha1.Profile {
	// checking if theres no profile, if so theres nothing to rename
	if p == nil {
		return nil
	}
	out := proto.Clone(p).(*snapshotv1alpha1.Profile)
	cni := map[string]string{}
	var cs []*snapshotv1alpha1.ProfileComponent
	// going through the components, each renamed by its workload
	for _, c := range out.GetComponents() {
		// invoking workloadOf for the workload it was found in and cloudsOwn for the name the current profile gives it, theyre defined below and in components.go
		if o := workloadOf(c.GetWorkload()); o != nil {
			// the known is filled field by field, since_test.go reads every known literal as a name the profile lists
			var k known
			k.role, k.name = c.GetRole(), c.GetName()
			k = cloudsOwn(k, o)
			// checking if its a network plugin renamed, if so the network's list names it the same way
			if k.name != c.GetName() && c.GetRole() == "cni" {
				cni[c.GetName()] = k.name
			}
			c.Role, c.Name = k.role, k.name
		}
		// checking if its already listed under its new name, the current profile lists each name once, and one listed at another version says its versions differ
		if i := slices.IndexFunc(cs, func(have *snapshotv1alpha1.ProfileComponent) bool { return have.GetName() == c.GetName() }); i < 0 {
			cs = append(cs, c)
		} else if v := c.GetVersion(); v != "" && cs[i].GetVersion() != "" && v != cs[i].GetVersion() {
			cs[i].MixedVersions = true
		}
	}
	out.Components = cs
	// checking if a network plugin was renamed, if so the network's list is renamed the same way, each name once
	if len(cni) > 0 && out.Network != nil {
		var names []string
		for _, n := range strings.Split(out.Network.Cni, ", ") {
			if to, ok := cni[n]; ok {
				n = to
			}
			if !slices.Contains(names, n) {
				names = append(names, n)
			}
		}
		out.Network.Cni = strings.Join(names, ", ")
	}
	return out
}

// workloadOf takes a component's workload as the profile names it, like apps/DaemonSet kube-system/anetd, and gives back an object of its namespace and name, nil when it isnt a namespaced object
func workloadOf(ref string) *resource.Object {
	_, nsName, ok := strings.Cut(ref, " ")
	ns, name, ok2 := strings.Cut(nsName, "/")
	// checking if it names a namespace and a name, a cluster-scoped object or a source that isnt an object has no namespace
	if !ok || !ok2 || ns == "" || name == "" {
		return nil
	}
	u := &unstructured.Unstructured{Object: map[string]any{}}
	u.SetNamespace(ns)
	u.SetName(name)
	return resource.New(u)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

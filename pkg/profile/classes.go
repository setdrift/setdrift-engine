// reads what the cluster offers its workloads beyond its network, the ingress and gateway classes, the CSI drivers, the cloud identities, the node provisioning the cloud runs and the mesh and monitoring features its objects show

package profile

import (
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// identityAnnotations are the ServiceAccount annotations that give a workload a cloud identity, and the way each one does
var identityAnnotations = []struct {
	annotation string
	mode       string
}{
	{"eks.amazonaws.com/role-arn", "IRSA"},
	{"azure.workload.identity/client-id", "Azure Workload Identity"},
	{"iam.gke.io/gcp-service-account", "GKE Workload Identity"},
}

// managedProvisioning are the node classes that show the cloud runs node provisioning itself, with no workload of its own in the cluster, by group and kind
var managedProvisioning = map[string]known{
	"eks.amazonaws.com/NodeClass":      {role: "node-autoscaling", name: "eks-auto-mode"},
	"karpenter.azure.com/AKSNodeClass": {role: "node-autoscaling", name: "aks-node-auto-provisioning"},
}

// featureKinds are the kinds whose objects show the cluster has a mesh or monitoring feature, by group and kind, for the features whose own workloads may not run in the cluster
// the cloud runs GKE's Cloud Service Mesh control plane and Managed Prometheus's rule evaluation, and Azure Managed Prometheus's ServiceMonitors have a group of their own
// the Prometheus Operator's monitors show the workloads count on something reading them, the operator or another agent that reads them, so they get a name of their own, not the operator's
var featureKinds = map[string]known{
	"mesh.cloud.google.com/ControlPlaneRevision":     {role: "service-mesh", name: "gke-cloud-service-mesh"},
	"monitoring.googleapis.com/PodMonitoring":        {role: "observability", name: "gke-managed-prometheus"},
	"monitoring.googleapis.com/ClusterPodMonitoring": {role: "observability", name: "gke-managed-prometheus"},
	"monitoring.googleapis.com/Rules":                {role: "observability", name: "gke-managed-prometheus"},
	"monitoring.googleapis.com/ClusterRules":         {role: "observability", name: "gke-managed-prometheus"},
	"monitoring.googleapis.com/GlobalRules":          {role: "observability", name: "gke-managed-prometheus"},
	"azmonitoring.coreos.com/ServiceMonitor":         {role: "observability", name: "azure-managed-prometheus"},
	"azmonitoring.coreos.com/PodMonitor":             {role: "observability", name: "azure-managed-prometheus"},
	"monitoring.coreos.com/ServiceMonitor":           {role: "observability", name: "prometheus-operator-monitors"},
	"monitoring.coreos.com/PodMonitor":               {role: "observability", name: "prometheus-operator-monitors"},
	"monitoring.coreos.com/PrometheusRule":           {role: "observability", name: "prometheus-operator-monitors"},
	"monitoring.coreos.com/Probe":                    {role: "observability", name: "prometheus-operator-monitors"},
	"monitoring.coreos.com/ScrapeConfig":             {role: "observability", name: "prometheus-operator-monitors"},
}

// feature takes an object's group and kind and where it was found, and lists the mesh or monitoring feature its kind shows, if any, once under the first object found
func (b *builder) feature(group, kind, src string) {
	// checking if its a kind that shows a feature
	if k, ok := featureKinds[group+"/"+kind]; ok {
		// invoking addComponent to list it once, its defined in components.go
		b.addComponent(k, "", src)
	}
}

// ingressClass takes an IngressClass and lists it with its controller and whether its the cluster's default
func (b *builder) ingressClass(o *resource.Object, src string) {
	controller, _, _ := unstructured.NestedString(o.Object, "spec", "controller")
	// checking the annotation that makes a class the default, Ingresses that name no class get it
	def := o.GetAnnotations()["ingressclass.kubernetes.io/is-default-class"] == "true"
	b.p.IngressClasses = append(b.p.IngressClasses, &snapshotv1alpha1.ProfileClass{Name: o.GetName(), Controller: controller, Default: def})
	b.found("ingress class "+o.GetName()+" ("+controller+")", src)
}

// gatewayClass takes a GatewayClass and lists it with its controller
func (b *builder) gatewayClass(o *resource.Object, src string) {
	controller, _, _ := unstructured.NestedString(o.Object, "spec", "controllerName")
	b.p.GatewayClasses = append(b.p.GatewayClasses, &snapshotv1alpha1.ProfileClass{Name: o.GetName(), Controller: controller})
	b.found("gateway class "+o.GetName()+" ("+controller+")", src)
}

// serviceAccount takes a ServiceAccount and notes the way its workloads get a cloud identity, if its annotated for one
func (b *builder) serviceAccount(o *resource.Object, src string) {
	ann := o.GetAnnotations()
	// going through the annotations that give a cloud identity
	for _, id := range identityAnnotations {
		// checking if the ServiceAccount has this one with a value
		if ann[id.annotation] != "" {
			b.add(&b.p.WorkloadIdentity, id.mode, "workload identity", src)
		}
	}
}

// nodeProvisioning takes a node class and lists the node provisioning the cloud runs for it, the class is the only sign of it in the cluster
func (b *builder) nodeProvisioning(group, kind string, src string) {
	// checking if its a node class only the cloud's own provisioning uses
	if k, ok := managedProvisioning[group+"/"+kind]; ok {
		b.addComponent(k, "", src)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

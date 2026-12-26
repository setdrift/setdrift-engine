// reads what the cluster offers its workloads beyond its network, the ingress and gateway classes, the CSI drivers, the cloud identities, the node provisioning the cloud runs and the mesh, monitoring, ingress, load balancing, GitOps, backup, DNS and registry features its objects show

package profile

import (
	"regexp"
	"strings"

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

// featureKinds are the kinds whose objects show the cluster has a mesh, monitoring, ingress, load balancing, GitOps, backup, DNS or registry feature, by group and kind, for the features whose own workloads may not run in the cluster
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
	// AWS App Mesh's objects, its controller turns them into App Mesh resources in AWS, retired since September 30, 2026
	// https://docs.aws.amazon.com/app-mesh/latest/userguide/getting-started-kubernetes.html
	"appmesh.k8s.aws/Mesh":           {role: "service-mesh", name: "aws-app-mesh"},
	"appmesh.k8s.aws/VirtualNode":    {role: "service-mesh", name: "aws-app-mesh"},
	"appmesh.k8s.aws/VirtualService": {role: "service-mesh", name: "aws-app-mesh"},
	"appmesh.k8s.aws/VirtualRouter":  {role: "service-mesh", name: "aws-app-mesh"},
	"appmesh.k8s.aws/VirtualGateway": {role: "service-mesh", name: "aws-app-mesh"},
	"appmesh.k8s.aws/GatewayRoute":   {role: "service-mesh", name: "aws-app-mesh"},
	// the ingress and load balancing controllers' own kinds, EKS Auto Mode's and GKE's controllers run in the cloud, so only their objects show them
	// the AWS Load Balancer Controller runs in the cluster and is listed from its workload, in components.go
	"eks.amazonaws.com/TargetGroupBinding":                   {role: "load-balancer", name: "eks-auto-mode-load-balancing"},
	"eks.amazonaws.com/IngressClassParams":                   {role: "load-balancer", name: "eks-auto-mode-load-balancing"},
	"cloud.google.com/BackendConfig":                         {role: "ingress", name: "gke-ingress"},
	"networking.gke.io/FrontendConfig":                       {role: "ingress", name: "gke-ingress"},
	"networking.gke.io/ManagedCertificate":                   {role: "ingress", name: "gke-ingress"},
	"networking.gke.io/HealthCheckPolicy":                    {role: "ingress", name: "gke-gateway"},
	"networking.gke.io/GCPBackendPolicy":                     {role: "ingress", name: "gke-gateway"},
	"networking.gke.io/GCPGatewayPolicy":                     {role: "ingress", name: "gke-gateway"},
	"alb.networking.azure.io/ApplicationLoadBalancer":        {role: "ingress", name: "application-gateway-for-containers"},
	"alb.networking.azure.io/IngressExtension":               {role: "ingress", name: "application-gateway-for-containers"},
	"alb.networking.azure.io/HealthCheckPolicy":              {role: "ingress", name: "application-gateway-for-containers"},
	"alb.networking.azure.io/FrontendTLSPolicy":              {role: "ingress", name: "application-gateway-for-containers"},
	"alb.networking.azure.io/BackendTLSPolicy":               {role: "ingress", name: "application-gateway-for-containers"},
	"alb.networking.azure.io/BackendLoadBalancingPolicy":     {role: "ingress", name: "application-gateway-for-containers"},
	"alb.networking.azure.io/RoutePolicy":                    {role: "ingress", name: "application-gateway-for-containers"},
	"alb.networking.azure.io/WebApplicationFirewallPolicy":   {role: "ingress", name: "application-gateway-for-containers"},
	"appgw.ingress.k8s.io/AzureIngressProhibitedTarget":      {role: "ingress", name: "application-gateway-ingress-controller"},
	"approuting.kubernetes.azure.com/NginxIngressController": {role: "ingress", name: "aks-app-routing"},
	// GKE's GitOps and backup features, Config Sync's RootSyncs and RepoSyncs and Backup for GKE's ProtectedApplications
	// https://docs.cloud.google.com/kubernetes-engine/enterprise/config-sync/docs/reference/rootsync-reposync-fields
	// https://docs.cloud.google.com/kubernetes-engine/docs/add-on/backup-for-gke/how-to/protected-application
	"configsync.gke.io/RootSync":            {role: "gitops", name: "config-sync"},
	"configsync.gke.io/RepoSync":            {role: "gitops", name: "config-sync"},
	"gkebackup.gke.io/ProtectedApplication": {role: "backup", name: "backup-for-gke"},
	// the DNS zones and records and the container registries made from the cluster, with ACK, Azure Service Operator or Config Connector, and AKS's application routing add-on's ExternalDNS objects
	// their objects show them wherever the controller runs, export holds the zones, records and registries back in cloud-resources/
	"approuting.kubernetes.azure.com/ExternalDNS":                       {role: "dns-records", name: "aks-app-routing-dns"},
	"approuting.kubernetes.azure.com/ClusterExternalDNS":                {role: "dns-records", name: "aks-app-routing-dns"},
	"route53.services.k8s.aws/HostedZone":                               {role: "dns-records", name: "ack-route53"},
	"route53.services.k8s.aws/RecordSet":                                {role: "dns-records", name: "ack-route53"},
	"route53.services.k8s.aws/HealthCheck":                              {role: "dns-records", name: "ack-route53"},
	"network.azure.com/DnsZone":                                         {role: "dns-records", name: "aso-dns"},
	"network.azure.com/DnsZonesAAAARecord":                              {role: "dns-records", name: "aso-dns"},
	"network.azure.com/DnsZonesARecord":                                 {role: "dns-records", name: "aso-dns"},
	"network.azure.com/DnsZonesCAARecord":                               {role: "dns-records", name: "aso-dns"},
	"network.azure.com/DnsZonesCNAMERecord":                             {role: "dns-records", name: "aso-dns"},
	"network.azure.com/DnsZonesMXRecord":                                {role: "dns-records", name: "aso-dns"},
	"network.azure.com/DnsZonesNSRecord":                                {role: "dns-records", name: "aso-dns"},
	"network.azure.com/DnsZonesPTRRecord":                               {role: "dns-records", name: "aso-dns"},
	"network.azure.com/DnsZonesSRVRecord":                               {role: "dns-records", name: "aso-dns"},
	"network.azure.com/DnsZonesTXTRecord":                               {role: "dns-records", name: "aso-dns"},
	"network.azure.com/PrivateDnsZone":                                  {role: "dns-records", name: "aso-dns"},
	"network.azure.com/PrivateDnsZonesAAAARecord":                       {role: "dns-records", name: "aso-dns"},
	"network.azure.com/PrivateDnsZonesARecord":                          {role: "dns-records", name: "aso-dns"},
	"network.azure.com/PrivateDnsZonesCNAMERecord":                      {role: "dns-records", name: "aso-dns"},
	"network.azure.com/PrivateDnsZonesMXRecord":                         {role: "dns-records", name: "aso-dns"},
	"network.azure.com/PrivateDnsZonesPTRRecord":                        {role: "dns-records", name: "aso-dns"},
	"network.azure.com/PrivateDnsZonesSRVRecord":                        {role: "dns-records", name: "aso-dns"},
	"network.azure.com/PrivateDnsZonesTXTRecord":                        {role: "dns-records", name: "aso-dns"},
	"network.azure.com/PrivateDnsZonesVirtualNetworkLink":               {role: "dns-records", name: "aso-dns"},
	"network.azure.com/DnsResolver":                                     {role: "dns-records", name: "aso-dns"},
	"network.azure.com/DnsForwardingRuleset":                            {role: "dns-records", name: "aso-dns"},
	"dns.cnrm.cloud.google.com/DNSManagedZone":                          {role: "dns-records", name: "config-connector-dns"},
	"dns.cnrm.cloud.google.com/DNSRecordSet":                            {role: "dns-records", name: "config-connector-dns"},
	"dns.cnrm.cloud.google.com/DNSPolicy":                               {role: "dns-records", name: "config-connector-dns"},
	"ecr.services.k8s.aws/Repository":                                   {role: "registry", name: "ack-ecr"},
	"ecr.services.k8s.aws/PullThroughCacheRule":                         {role: "registry", name: "ack-ecr"},
	"ecr.services.k8s.aws/RepositoryCreationTemplate":                   {role: "registry", name: "ack-ecr"},
	"containerregistry.azure.com/Registry":                              {role: "registry", name: "aso-container-registry"},
	"containerregistry.azure.com/RegistryCacheRule":                     {role: "registry", name: "aso-container-registry"},
	"containerregistry.azure.com/RegistryReplication":                   {role: "registry", name: "aso-container-registry"},
	"artifactregistry.cnrm.cloud.google.com/ArtifactRegistryRepository": {role: "registry", name: "config-connector-artifact-registry"},
	// Azure Backup for AKS's backup and restore hooks, served by its backup extension
	// https://learn.microsoft.com/azure/backup/azure-kubernetes-service-backup-overview
	"clusterbackup.dataprotection.microsoft.com/BackupHook":  {role: "backup", name: "azure-backup-for-aks"},
	"clusterbackup.dataprotection.microsoft.com/RestoreHook": {role: "backup", name: "azure-backup-for-aks"},
}

// csiDriverComponents are the storage components the feature table has rows for, by the driver's name, listed only when a StorageClass, PersistentVolume or pod's volume uses the driver, csi.go says how
// https://docs.aws.amazon.com/eks/latest/userguide/ebs-csi.html
// https://learn.microsoft.com/azure/aks/csi-storage-drivers
// https://learn.microsoft.com/azure/aks/azure-managed-lustre-static-provisioning
// https://docs.cloud.google.com/kubernetes-engine/docs/how-to/persistent-volumes/gce-pd-csi-driver
// https://docs.cloud.google.com/filestore/docs/csi-driver
// https://docs.cloud.google.com/kubernetes-engine/docs/how-to/cloud-storage-fuse-csi-driver-setup
// https://docs.cloud.google.com/kubernetes-engine/docs/concepts/managed-lustre
var csiDriverComponents = map[string]known{
	"ebs.csi.aws.com":              {role: "storage", name: "aws-ebs-csi-driver"},
	"efs.csi.aws.com":              {role: "storage", name: "aws-efs-csi-driver"},
	"fsx.csi.aws.com":              {role: "storage", name: "aws-fsx-csi-driver"},
	"s3.csi.aws.com":               {role: "storage", name: "mountpoint-s3-csi-driver"},
	"disk.csi.azure.com":           {role: "storage", name: "azuredisk-csi-driver"},
	"file.csi.azure.com":           {role: "storage", name: "azurefile-csi-driver"},
	"blob.csi.azure.com":           {role: "storage", name: "azureblob-csi-driver"},
	"azurelustre.csi.azure.com":    {role: "storage", name: "azurelustre-csi-driver"},
	"pd.csi.storage.gke.io":        {role: "storage", name: "gcp-pd-csi-driver"},
	"filestore.csi.storage.gke.io": {role: "storage", name: "gcp-filestore-csi-driver"},
	"gcsfuse.csi.storage.gke.io":   {role: "storage", name: "gcs-fuse-csi-driver"},
	"lustre.csi.storage.gke.io":    {role: "storage", name: "gke-managed-lustre-csi-driver"},
}

// gkePolicyController is GKE's Policy Controller, listed from the labels Google names as its own
// https://docs.cloud.google.com/kubernetes-engine/docs/deprecations/policy-controller
var gkePolicyController = known{role: "policy", name: "gke-policy-controller"}

// definedFeatures are the groups of featureKinds whose custom resource definitions show the feature too, by group, since the cloud installs them only when the feature is on
// the definitions show it in an export of the whole cluster, before any object of theirs is made, an export of some namespaces doesnt read them
// Config Sync installs the configsync.gke.io definitions, and Backup for GKE's agent the gkebackup.gke.io ones, whatever their kinds
var definedFeatures = map[string]bool{
	"configsync.gke.io": true,
	"gkebackup.gke.io":  true,
}

// feature takes an object, its group and kind and where it was found, and lists the feature its kind shows, if any, once under the first object found
// a custom resource definition of one of definedFeatures' groups shows the feature its group's kinds show
func (b *builder) feature(o *resource.Object, group, kind, src string) {
	// invoking argoCDCapability for the EKS capability for Argo CD, whose kinds are Argo CD's own, its defined below
	b.argoCDCapability(o, group, kind, src)
	// checking if its labeled as Policy Controller's, by its manager or a bundle's name
	if l := o.GetLabels(); l["app.kubernetes.io/managed-by"] == "anthospolicycontroller.googleapis.com" || l["policycontroller.gke.io/bundleName"] != "" {
		b.addComponent(gkePolicyController, "", src)
	}
	// checking if its a kind that shows a feature
	if k, ok := featureKinds[group+"/"+kind]; ok {
		// invoking addComponent to list it once, its defined in components.go
		b.addComponent(k, "", src)
		return
	}
	// checking if its a custom resource definition, if so the group it defines is the one that counts
	if group != "apiextensions.k8s.io" || kind != "CustomResourceDefinition" {
		return
	}
	defined, _, _ := unstructured.NestedString(o.Object, "spec", "group")
	// checking if its a group whose definitions show its feature
	if !definedFeatures[defined] {
		return
	}
	// going through the kinds, for the feature the group's kinds show, every one of them shows the same
	for gk, k := range featureKinds {
		if strings.HasPrefix(gk, defined+"/") {
			b.addComponent(k, "", src)
			return
		}
	}
}

// eksArgoCDCapability is the EKS capability for Argo CD, which runs Argo CD in AWS, so the cluster has none of its workloads
var eksArgoCDCapability = known{role: "gitops", name: "eks-argo-cd-capability"}

// eksClusterARN matches an EKS cluster's ARN, in any AWS partition
var eksClusterARN = regexp.MustCompile(`^arn:aws[a-z-]*:eks:`)

// argoCDCapability takes an object, its group and kind and where it was found, and lists the EKS capability for Argo CD when the object is one only the capability reads
// the capability's Argo CD uses the same definitions as Argo CD run yourself, so its objects show it only where they differ
// an Application whose destination is an EKS cluster's ARN, since the capability registers clusters by ARN and Argo CD run yourself by its API server's URL
// a ConfigMap argocd-notifications-cm with the label the capability reads its notifications from
// neither is always there, an Application can name its destination by name and notifications are optional
// https://docs.aws.amazon.com/eks/latest/userguide/argocd-comparison.html
func (b *builder) argoCDCapability(o *resource.Object, group, kind, src string) {
	switch group + "/" + kind {
	case "argoproj.io/Application":
		server, _, _ := unstructured.NestedString(o.Object, "spec", "destination", "server")
		// checking if its destination is an EKS cluster's ARN
		if eksClusterARN.MatchString(server) {
			b.addComponent(eksArgoCDCapability, "", src)
		}
	case "/ConfigMap":
		// checking if its the notifications ConfigMap labeled for the capability
		if o.GetName() == "argocd-notifications-cm" && o.GetLabels()["eks.amazonaws.com/managed-notifications"] == "enabled" {
			b.addComponent(eksArgoCDCapability, "", src)
		}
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
	// checking if its the class AKS creates for the application routing add-on's Gateway API implementation, if so the add-on is listed
	if o.GetName() == appRoutingGatewayClass {
		b.addComponent(aksAppRouting, "", src)
	}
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

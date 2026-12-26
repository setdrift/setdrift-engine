// finds the system components a cluster runs by the images of its workloads, and reads the settings some of them carry in their args and env

package profile

import (
	"regexp"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/imageref"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// known is one component the profile recognizes, by a part of its image
type known struct {
	// what the component does in the cluster, see ProfileComponent's role in the snapshot schema
	role string
	// the name the profile gives it
	name string
	// what the image path must be, without its registry and tag, a pattern with a slash is looked for anywhere in the path, one without must be the last part
	image string
}

// components are the components the profile recognizes, a few per role, the ones that shape what recreating a cluster needs
var components = []known{
	{"cni", "aws-vpc-cni", "amazon-k8s-cni"},
	// AKS's Azure CNI powered by Cilium, Microsoft's own Cilium build, before upstream Cilium so its not taken for Cilium run yourself
	// https://learn.microsoft.com/azure/aks/azure-cni-powered-by-cilium
	{"cni", "azure-cni-cilium", "containernetworking/cilium/cilium-distroless"},
	{"cni", "cilium", "cilium"},
	{"cni", "calico", "calico/node"},
	{"cni", "flannel", "flannel"},
	{"cni", "kindnet", "kindnetd"},
	{"cni", "azure-cni", "azure-cns"},
	{"cni", "gke-dataplane-v2", "anetd"},
	// GKE's own networking when Dataplane V2 is off
	{"cni", "gke-netd", "netd"},
	{"cni", "weave", "weave-kube"},
	{"kube-proxy", "kube-proxy", "kube-proxy"},
	{"dns", "coredns", "coredns"},
	// GKE's cluster DNS
	{"dns", "kube-dns", "k8s-dns-kube-dns"},
	{"dns", "kube-dns", "kubedns"},
	// NodeLocal DNSCache, a DNS cache on every node, GKE's add-on and the upstream one run the same image
	// https://kubernetes.io/docs/tasks/administer-cluster/nodelocaldns/
	// https://cloud.google.com/kubernetes-engine/docs/how-to/nodelocal-dns-cache
	{"dns", "node-local-dns", "k8s-dns-node-cache"},
	{"dns-records", "external-dns", "external-dns"},
	{"ingress", "ingress-nginx", "ingress-nginx/controller"},
	{"ingress", "traefik", "traefik"},
	{"ingress", "contour", "contour"},
	{"ingress", "envoy-gateway", "envoyproxy/gateway"},
	{"ingress", "kong", "kong"},
	{"ingress", "haproxy-ingress", "haproxy-ingress"},
	{"load-balancer", "aws-load-balancer-controller", "aws-load-balancer-controller"},
	{"service-mesh", "istio", "istio/pilot"},
	{"service-mesh", "linkerd", "linkerd/controller"},
	// AWS App Mesh's controller, from the eks/appmesh-controller chart, whose image is amazon/appmesh-controller
	// https://github.com/aws/eks-charts/blob/master/stable/appmesh-controller/values.yaml
	{"service-mesh", "aws-app-mesh", "appmesh-controller"},
	{"certificates", "cert-manager", "cert-manager-controller"},
	{"node-autoscaling", "cluster-autoscaler", "cluster-autoscaler"},
	{"node-autoscaling", "karpenter", "karpenter/controller"},
	{"autoscaling", "metrics-server", "metrics-server"},
	{"autoscaling", "keda", "kedacore/keda"},
	{"autoscaling", "vertical-pod-autoscaler", "vpa-recommender"},
	// what gives pods cloud identities, EKS Pod Identity's agent, the Azure Workload Identity webhook and GKE's metadata server
	{"identity", "eks-pod-identity-agent", "eks-pod-identity-agent"},
	{"identity", "azure-workload-identity", "workload-identity/webhook"},
	{"identity", "gke-metadata-server", "gke-metadata-server"},
	{"secrets", "external-secrets", "external-secrets"},
	{"secrets", "secrets-store-csi-driver", "secrets-store-csi-driver"},
	// AKS's Azure Key Vault provider add-on runs the Secrets Store CSI Driver from Microsoft's images
	// https://learn.microsoft.com/azure/aks/csi-secrets-store-driver
	{"secrets", "secrets-store-csi-driver", "secrets-store/driver"},
	// GKE's Secret Manager add-on, a Secrets Store CSI Driver of Google's own
	// https://cloud.google.com/secret-manager/docs/secret-manager-managed-csi-component
	{"secrets", "gke-secret-manager", "secret_manager_csi/driver"},
	{"secrets", "vault", "hashicorp/vault"},
	{"storage", "aws-ebs-csi-driver", "aws-ebs-csi-driver"},
	{"storage", "aws-efs-csi-driver", "aws-efs-csi-driver"},
	{"storage", "gcp-pd-csi-driver", "gcp-compute-persistent-disk-csi-driver"},
	{"storage", "azuredisk-csi-driver", "azuredisk-csi"},
	{"storage", "azurefile-csi-driver", "azurefile-csi"},
	{"storage", "gcp-filestore-csi-driver", "gcp-filestore-csi-driver"},
	{"storage", "gcs-fuse-csi-driver", "gcs-fuse-csi-driver"},
	{"storage", "longhorn", "longhorn-manager"},
	{"storage", "rook-ceph", "rook/ceph"},
	{"storage", "local-path-provisioner", "local-path-provisioner"},
	{"gitops", "argo-cd", "argoproj/argocd"},
	{"gitops", "flux", "fluxcd/source-controller"},
	{"observability", "prometheus-operator", "prometheus-operator"},
	// Azure Monitor's agents, ama-metrics is the managed Prometheus collector and ama-logs Container insights, ama-metrics's image path holds ama-logs's so its first
	// https://learn.microsoft.com/azure/azure-monitor/containers/prometheus-metrics-enable
	// https://learn.microsoft.com/azure/azure-monitor/containers/container-insights-overview
	{"observability", "azure-managed-prometheus", "prometheus-collector/images"},
	{"observability", "azure-monitor-container-insights", "containerinsights/ciprod"},
	// Retina, the network observability of AKS's Advanced Container Networking Services
	// https://learn.microsoft.com/azure/aks/advanced-container-networking-services-overview
	{"observability", "retina", "retina-agent"},
	// the operator of EKS's Amazon CloudWatch Observability add-on, which runs the CloudWatch agent and Fluent Bit
	// https://docs.aws.amazon.com/AmazonCloudWatch/latest/monitoring/install-CloudWatch-Observability-EKS-addon.html
	{"observability", "amazon-cloudwatch-observability", "cloudwatch-agent-operator"},
	{"observability", "datadog", "datadog/agent"},
	{"observability", "opentelemetry-collector", "opentelemetry-collector"},
	{"observability", "fluent-bit", "fluent-bit"},
	{"observability", "grafana-alloy", "grafana/alloy"},
	{"policy", "kyverno", "kyverno/kyverno"},
	{"policy", "gatekeeper", "openpolicyagent/gatekeeper"},
	// Gatekeeper from Microsoft's images, as AKS's Azure Policy add-on runs it
	{"policy", "gatekeeper", "open-policy-agent/gatekeeper"},
	// the Azure Policy add-on, which writes Azure's policy assignments into Gatekeeper
	// https://learn.microsoft.com/azure/governance/policy/concepts/policy-for-kubernetes
	{"policy", "azure-policy", "policy-kubernetes-addon-prod"},
	{"backup", "velero", "velero/velero"},
	// Microsoft Defender for Containers' sensor, its publisher DaemonSet, on AKS and through Azure Arc on other clusters
	// https://learn.microsoft.com/azure/defender-for-cloud/defender-for-containers-introduction
	{"security", "defender-for-containers", "azuredefender/stable/security-publisher"},
	// Security Command Center's Container Threat Detection, its container-watcher DaemonSet in kube-system
	// https://docs.cloud.google.com/security-command-center/docs/how-to-use-container-threat-detection
	{"security", "container-threat-detection", "watcher-daemonset"},
}

// renamed are the components a cloud runs in the cluster from an image another component is recognized by, by that component and the name of the cloud's workload
// GKE's Dataplane V2 runs Cilium's image as anetd and GKE's logging agent runs Fluent Bit's as fluentbit-gke, each with a DaemonSet per node size, like anetd-xl or fluentbit-gke-max
// https://cloud.google.com/kubernetes-engine/docs/concepts/dataplane-v2
// https://cloud.google.com/kubernetes-engine/docs/troubleshooting/logging
var renamed = []struct {
	// the component the image is recognized as
	from string
	// the workload's name, or the start of it before a dash
	workload string
	// the component the cloud's workload is
	to known
}{
	{"cilium", "anetd", known{role: "cni", name: "gke-dataplane-v2"}},
	{"fluent-bit", "fluentbit-gke", known{role: "observability", name: "gke-cloud-logging"}},
}

// rename takes a recognized component and the workload running it and gives back the cloud's own component when its one the cloud runs in kube-system from that image, the component itself otherwise
func rename(k known, o *resource.Object) known {
	// checking if its in kube-system, the cloud's workloads run there
	if o.GetNamespace() != "kube-system" {
		return k
	}
	// going through the components the cloud runs from another's image
	for _, r := range renamed {
		// checking if its this component in the cloud's workload, by its name or a per node size one
		if k.name == r.from && (o.GetName() == r.workload || strings.HasPrefix(o.GetName(), r.workload+"-")) {
			return r.to
		}
	}
	return k
}

// aksIstioAddon is AKS's Istio-based service mesh add-on, the Istio AKS runs for you, told apart from Istio run yourself by where its control plane runs and how its revisions are named
// AKS runs istiod in aks-istio-system as one Deployment per revision, istiod-asm-1-24 for revision asm-1-24, from Microsoft's images (mcr.microsoft.com/oss/istio/pilot)
// and namespaces join the mesh with the revision's label, istio.io/rev=asm-1-24, the add-on skips istio-injection=enabled
// https://learn.microsoft.com/azure/aks/istio-about
// https://learn.microsoft.com/azure/aks/istio-deploy-addon
// https://learn.microsoft.com/azure/aks/istio-upgrade
var aksIstioAddon = known{role: "service-mesh", name: "aks-istio-addon"}

// AKSIstioNamespace is the namespace AKS runs the Istio add-on's control plane in
const AKSIstioNamespace = "aks-istio-system"

// istioRevisionLabel is the label that names an Istio revision, on istiod and on the namespaces whose Pods that revision injects
const istioRevisionLabel = "istio.io/rev"

// aksIstioRevision matches the add-on's revision names, asm-1-24, Cloud Service Mesh's asm-managed and older Anthos Service Mesh revisions like asm-1157-3 don't match
var aksIstioRevision = regexp.MustCompile(`^asm-[1-9]-[0-9]{1,3}$`)

// IsAKSIstioRevision takes an Istio revision and tells if its named as the AKS Istio add-on names its revisions, like asm-1-24
func IsAKSIstioRevision(rev string) bool {
	return aksIstioRevision.MatchString(rev)
}

// AKSIstioRevisionOf takes an object's labels and gives back the AKS Istio add-on revision they name, empty when they name none
// a namespace with it has joined the add-on's mesh, one labeled with a revision tag like prod-stable is read with the tag's webhook, see revisionTag
func AKSIstioRevisionOf(labels map[string]string) string {
	// checking if the revision label names one of the add-on's revisions
	if rev := labels[istioRevisionLabel]; IsAKSIstioRevision(rev) {
		return rev
	}
	return ""
}

// aksIstiod tells if a workload running Istio's pilot is the AKS Istio add-on's istiod, in aks-istio-system with one of the add-on's revisions in its label or name
// the application routing add-on's Gateway API implementation runs an istiod there too, named istiod without a revision, so it isnt taken for the mesh add-on, see appRoutingIstiod
func aksIstiod(o *resource.Object) bool {
	if o.GetNamespace() != AKSIstioNamespace {
		return false
	}
	rev, ok := strings.CutPrefix(o.GetName(), "istiod-")
	return AKSIstioRevisionOf(o.GetLabels()) != "" || ok && IsAKSIstioRevision(rev)
}

// aksAppRouting is AKS's application routing add-on, its managed NGINX and its Gateway API implementation, an ingress, never a mesh
var aksAppRouting = known{role: "ingress", name: "aks-app-routing"}

// appRoutingGatewayClass is the GatewayClass AKS creates for the application routing add-on's Gateway API implementation, the Istio add-on's is istio
const appRoutingGatewayClass = "approuting-istio"

// appRoutingIstiod tells if a workload running Istio's pilot is the application routing add-on's istiod, the Deployment istiod in aks-istio-system with no add-on revision
// that istiod only runs the infrastructure of Gateways of class approuting-istio, it injects no sidecars and serves no Istio kinds, its upgraded in place so it has no revision
// and AKS runs it or the Istio add-on, never both, so a cluster running it runs no AKS mesh
// https://learn.microsoft.com/azure/aks/app-routing-gateway-api
// https://learn.microsoft.com/troubleshoot/azure/azure-kubernetes/extensions/application-routing-gateway-api
func appRoutingIstiod(o *resource.Object) bool {
	return o.GetNamespace() == AKSIstioNamespace && o.GetName() == "istiod" && !aksIstiod(o)
}

// istioTagLabel is the label naming the revision tag on the MutatingWebhookConfiguration istioctl tag set creates, next to istio.io/rev naming the revision the tag points at
const istioTagLabel = "istio.io/tag"

// namespace takes a Namespace labeled with an Istio revision or revision tag and keeps it, finish lists the AKS Istio add-on for it once every object is read
// so the add-on shows even when its control plane wasnt collected, a tag is read once its webhook is, and a cluster running the application routing add-on's istiod lists no mesh for it
func (b *builder) namespace(o *resource.Object, src string) {
	// checking if the namespace names a revision or tag at all, default is upstream Istio's own revision
	if rev := o.GetLabels()[istioRevisionLabel]; rev != "" && rev != "default" {
		b.meshNamespaces = append(b.meshNamespaces, [2]string{rev, src})
	}
}

// revisionTag takes a MutatingWebhookConfiguration and, when its the webhook of a revision tag pointing at an AKS Istio add-on revision, keeps the tag's revision
// the add-on's docs move namespaces between revisions with tags, istioctl tag set prod-stable --revision asm-1-24 --istioNamespace aks-istio-system
// istioctl creates the webhook istio-revision-tag-prod-stable-aks-istio-system, labeled istio.io/tag=prod-stable and istio.io/rev=asm-1-24
// https://learn.microsoft.com/azure/aks/istio-upgrade
// https://github.com/istio/istio/blob/master/manifests/charts/istio-control/istio-discovery/templates/revision-tags-mwc.yaml
func (b *builder) revisionTag(o *resource.Object, src string) {
	labels := o.GetLabels()
	tag, rev := labels[istioTagLabel], labels[istioRevisionLabel]
	// checking if its a tag pointing at one of the add-on's revisions
	if tag == "" || !IsAKSIstioRevision(rev) {
		return
	}
	b.istioTags[tag] = rev
	b.found("istio revision tag "+tag+" ("+rev+")", src)
}

// meshNamespaceAddon lists the AKS Istio add-on for the namespaces labeled with one of its revisions, or with a tag pointing at one, unless the application routing add-on's istiod runs and the add-on's doesnt
// AKS never runs both, so a revision label there is left from an add-on turned off, its docs say to remove it after the switch
// https://learn.microsoft.com/azure/aks/app-routing-gateway-api
func (b *builder) meshNamespaceAddon() {
	// checking if the application routing add-on's istiod runs without the Istio add-on's, if so the labels are left over
	if b.appRoutingIstiod && !b.addonIstiod {
		return
	}
	for _, ns := range b.meshNamespaces {
		rev := ns[0]
		// checking if its a tag, if so the revision its webhook points at stands for it
		if tagged, ok := b.istioTags[rev]; ok {
			rev = tagged
		}
		if IsAKSIstioRevision(rev) {
			b.addComponent(aksIstioAddon, "", ns[1])
			b.found("service-mesh aks-istio-addon", ns[1])
		}
	}
}

// cloudsOwn takes a recognized component and the workload running it and gives back the cloud's own component when the cloud runs it from that image, the component itself otherwise
// AsCurrent in since.go names an older snapshot's components with it too, by namespace and name only, old snapshots kept no labels
// so an istiod labeled with an add-on revision but not named for one can get another name there, both names are in newComponents so diff leaves them out
func cloudsOwn(k known, o *resource.Object) known {
	// invoking rename for GKE's workloads run from another's image, its defined above
	k = rename(k, o)
	// checking if its Istio's pilot run by one of AKS's add-ons, the Istio add-on's istiod is the add-on and the application routing add-on's is that ingress, not Istio run yourself
	// invoking aksIstiod and appRoutingIstiod, theyre defined above
	if k.name == "istio" && aksIstiod(o) {
		return aksIstioAddon
	} else if k.name == "istio" && appRoutingIstiod(o) {
		return aksAppRouting
	}
	return k
}

// container is what the profile reads from one container of a pod template
type container struct {
	// the container's image
	image string
	// the container's command and args, as one list
	args []string
	// the container's env values given inline, by name
	env map[string]string
}

// azureBackupNamespace is the namespace Azure Backup for AKS's backup extension runs in, its workloads are named after it
// https://learn.microsoft.com/azure/backup/azure-kubernetes-service-cluster-manage-backups
const azureBackupNamespace = "dataprotection-microsoft"

// azureBackup is Azure Backup for AKS, listed from its backup extension's workloads
var azureBackup = known{role: "backup", name: "azure-backup-for-aks"}

// guardDuty is GuardDuty Runtime Monitoring for EKS, listed from its agent's DaemonSet, amazon-guardduty/aws-guardduty-agent, whose image path AWS doesn't document
// https://docs.aws.amazon.com/guardduty/latest/ug/eks-runtime-monitoring-coverage.html
var guardDuty = known{role: "security", name: "guardduty-runtime-monitoring"}

// workload takes a Deployment, DaemonSet or StatefulSet and lists the components its containers run, then reads the settings of the ones that keep them in args or env
func (b *builder) workload(o *resource.Object, src string) {
	// checking if its one of Azure Backup for AKS's extension workloads, like dataprotection-microsoft-kubernetes-agent
	// the extension runs Velero and Fluent Bit sidecars, which are its own, not Velero or Fluent Bit run yourself, so nothing else is listed for them
	if o.GetNamespace() == azureBackupNamespace && strings.HasPrefix(o.GetName(), azureBackupNamespace+"-") {
		b.addComponent(azureBackup, "", src)
		return
	}
	// checking if its GuardDuty's agent
	if o.GetKind() == "DaemonSet" && o.GetNamespace() == "amazon-guardduty" && o.GetName() == "aws-guardduty-agent" {
		b.addComponent(guardDuty, "", src)
	}
	// going through each container of the pod template, init containers too since some CNIs run their setup in one
	for _, c := range templateContainers(o) {
		// invoking networkPolicyAgent to read whether the EKS VPC CNI enforces NetworkPolicies, its defined below
		b.networkPolicyAgent(c, src)
		// invoking recognize to find which component the image is, its defined below
		k, version, ok := recognize(c.image)
		// checking if the image is one the profile knows
		if !ok {
			continue
		}
		// invoking cloudsOwn for the component the cloud runs from this image, its defined below
		k = cloudsOwn(k, o)
		b.addonIstiod = b.addonIstiod || k == aksIstioAddon
		b.appRoutingIstiod = b.appRoutingIstiod || k == aksAppRouting
		// invoking addComponent to list it once, its defined below
		b.addComponent(k, version, src)
		// invoking settings to read what the component says about the cluster, its defined below
		b.settings(k.name, c, src)
	}
}

// addComponent takes a recognized component, its version and the workload running it and lists the component once, the first workload found is the one named
// a component first found without a version, like the AKS Istio add-on from a namespace's label, takes the version of a workload found later
func (b *builder) addComponent(k known, version, src string) {
	// checking if its a CSI driver the feature table has a row for and the export isnt all read yet, if so its held until finish knows whether the driver is used
	if _, ok := csiDriverOf[k.name]; ok && !b.csiSettled {
		b.csiHeld = append(b.csiHeld, heldComponent{k, version, src})
		return
	}
	// going through the components already listed, an already listed one is skipped
	for _, have := range b.p.Components {
		// checking if its the same one
		if have.Name == k.name {
			// checking if it was listed without a version and this has one, if so it gets it
			if have.Version == "" && version != "" {
				have.Version = version
				b.found(strings.TrimSpace(k.role+" "+k.name+" "+version), src)
			}
			return
		}
	}
	b.p.Components = append(b.p.Components, &snapshotv1alpha1.ProfileComponent{Role: k.role, Name: k.name, Version: version, Workload: src})
	// checking if its the cluster's network plugin, if so the network gets its name, more than one when one chains to another
	if k.role == "cni" && !slices.Contains(strings.Split(b.p.Network.Cni, ", "), k.name) {
		b.p.Network.Cni = strings.TrimPrefix(b.p.Network.Cni+", "+k.name, ", ")
	}
	b.found(strings.TrimSpace(k.role+" "+k.name+" "+version), src)
}

// settings takes a recognized component's name and container and reads the settings it carries that shape the cluster's network or DNS
func (b *builder) settings(name string, c container, src string) {
	// checking which component it is, only these carry settings the profile reads
	switch name {
	case "aws-vpc-cni":
		// the VPC CNI's switches, each "true" when on
		for env, setting := range map[string]string{
			"ENABLE_PREFIX_DELEGATION":           "prefix delegation",
			"AWS_VPC_K8S_CNI_CUSTOM_NETWORK_CFG": "custom networking",
			"AWS_VPC_K8S_CNI_EXTERNALSNAT":       "external SNAT",
			"ENABLE_POD_ENI":                     "security groups for pods",
			"ENABLE_IPv6":                        "IPv6 pods",
		} {
			// checking if this switch is on
			if strings.EqualFold(c.env[env], "true") {
				b.add(&b.p.Network.CniSettings, setting, "CNI setting", src)
			}
		}
	case "kindnet":
		// kind gives kindnet the pod network in its env
		for _, cidr := range strings.Split(c.env["POD_SUBNET"], ",") {
			b.add(&b.p.Network.PodCidrs, cidr, "pod network", src)
		}
	case "aws-load-balancer-controller":
		// invoking flag to read the VPC id from --aws-vpc-id, its defined below
		b.set(&b.p.Network.VpcId, flag(c.args, "aws-vpc-id"), "VPC", src)
	case "kube-dns":
		// kube-dns is told the cluster domain in a flag, cluster.local. with its trailing dot
		b.set(&b.p.Dns.ClusterDomain, strings.TrimSuffix(flag(c.args, "domain"), "."), "cluster domain", src)
	case "external-dns":
		// going through the domains external-dns may write records in, one flag each
		for _, d := range flags(c.args, "domain-filter") {
			// going through each domain the flag lists, comma-separated in some versions
			for _, one := range splitList(d) {
				b.add(&b.p.Dns.ManagedDomains, one, "managed DNS domain", src)
			}
		}
	}
}

// networkPolicyAgent takes a container and, when its the EKS VPC CNI's network policy agent with enforcing switched on, notes network policy as a CNI setting
// the agent runs in aws-node beside the CNI on every EKS cluster, it enforces NetworkPolicies only with --enable-network-policy=true
// https://docs.aws.amazon.com/eks/latest/userguide/cni-network-policy-configure.html
func (b *builder) networkPolicyAgent(c container, src string) {
	path, _ := imageref.Split(c.image)
	// checking if its the agent and its switched on
	if path[strings.LastIndex(path, "/")+1:] == "aws-network-policy-agent" && strings.EqualFold(flag(c.args, "enable-network-policy"), "true") {
		b.add(&b.p.Network.CniSettings, "network policy", "CNI setting", src)
	}
}

// recognize takes an image and gives back the component it is and its version, the image tag, and whether its one the profile knows
func recognize(image string) (known, string, bool) {
	// invoking imageref.Split for the path without its registry and the tag, its defined in internal/imageref/imageref.go
	// netpolicy reads engine versions with it too, so the two never disagree
	path, version := imageref.Split(image)
	last := path[strings.LastIndex(path, "/")+1:]
	// going through the known components in order, the first that matches wins
	for _, k := range components {
		// checking if the pattern has a slash, if so it can be anywhere in the path, if not it must be the last part
		if strings.Contains(k.image, "/") && strings.Contains(path, k.image) || !strings.Contains(k.image, "/") && last == k.image {
			return k, version, true
		}
	}
	return known{}, "", false
}

// WorkloadKinds are the kinds whose pod templates ImageVersions reads, as group/kind, like the profile's own workloads in network.go, so another group's kind of the same name isnt one
var WorkloadKinds = []string{"apps/Deployment", "apps/DaemonSet", "apps/StatefulSet"}

// ImageVersions takes objects and gives back, by component name, the version each Deployment, DaemonSet or StatefulSet container running a component the profile knows has, one per container
// a tag that isnt a version, like latest, or an image with only a digest, gives an empty one, so a reader can tell a component its workloads run at more than one version, or at one it cant read, from one at a single version
// its the same recognizing as the profile's, components the cloud runs from another's image are named as the profile names them
func ImageVersions(objs []*resource.Object) map[string][]string {
	out := map[string][]string{}
	for _, o := range objs {
		// checking if its a workload, only those run containers the profile reads
		if gvk := o.GroupVersionKind(); !slices.Contains(WorkloadKinds, gvk.Group+"/"+gvk.Kind) {
			continue
		}
		for _, c := range templateContainers(o) {
			// invoking recognize and cloudsOwn for the component the image is, theyre defined above
			k, version, ok := recognize(c.image)
			if !ok {
				continue
			}
			k = cloudsOwn(k, o)
			// invoking imageref.ParseVersion to check the tag reads as a version, its defined in internal/imageref/imageref.go
			if _, ok := imageref.ParseVersion(version); !ok {
				version = ""
			}
			out[k.name] = append(out[k.name], version)
		}
	}
	return out
}

// templateContainers gives back the containers and init containers of a workload's pod template, with their image, args and env values
// env values that come from a ConfigMap or Secret reference have no inline value, so they read as empty
func templateContainers(o *resource.Object) []container {
	var out []container
	// going through both lists of containers
	for _, list := range []string{"initContainers", "containers"} {
		// going through each container in the list
		for _, c := range maps(o.Object, "spec", "template", "spec", list) {
			ct := container{env: map[string]string{}}
			ct.image, _, _ = unstructured.NestedString(c, "image")
			ct.args = append(stringList(c, "command"), stringList(c, "args")...)
			// going through the container's env for the values given inline
			for _, e := range maps(c, "env") {
				name, _, _ := unstructured.NestedString(e, "name")
				value, _, _ := unstructured.NestedString(e, "value")
				ct.env[name] = value
			}
			out = append(out, ct)
		}
	}
	return out
}

// flag takes a container's args and gives back the value of the flag named, the first one, written --name=value or --name value
func flag(args []string, name string) string {
	// invoking flags for every value and keeping the first, its defined below
	if v := flags(args, name); len(v) > 0 {
		return v[0]
	}
	return ""
}

// flags takes a container's args and gives back every value of the flag named, in order
func flags(args []string, name string) []string {
	var out []string
	// going through the args for the flag, with one or two dashes
	for i, a := range args {
		a = strings.TrimLeft(a, "-")
		// checking if its the flag with its value after an equals sign
		if v, ok := strings.CutPrefix(a, name+"="); ok {
			out = append(out, v)
			continue
		}
		// checking if its the flag with its value as the next arg
		if a == name && strings.HasPrefix(args[i], "-") && i+1 < len(args) {
			out = append(out, args[i+1])
		}
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

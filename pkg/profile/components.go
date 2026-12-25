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
	{"secrets", "vault", "hashicorp/vault"},
	{"storage", "aws-ebs-csi-driver", "aws-ebs-csi-driver"},
	{"storage", "aws-efs-csi-driver", "aws-efs-csi-driver"},
	{"storage", "gcp-pd-csi-driver", "gcp-compute-persistent-disk-csi-driver"},
	{"storage", "azuredisk-csi-driver", "azuredisk-csi"},
	{"storage", "longhorn", "longhorn-manager"},
	{"storage", "rook-ceph", "rook/ceph"},
	{"storage", "local-path-provisioner", "local-path-provisioner"},
	{"gitops", "argo-cd", "argoproj/argocd"},
	{"gitops", "flux", "fluxcd/source-controller"},
	{"observability", "prometheus-operator", "prometheus-operator"},
	{"observability", "datadog", "datadog/agent"},
	{"observability", "opentelemetry-collector", "opentelemetry-collector"},
	{"observability", "fluent-bit", "fluent-bit"},
	{"observability", "grafana-alloy", "grafana/alloy"},
	{"policy", "kyverno", "kyverno/kyverno"},
	{"policy", "gatekeeper", "openpolicyagent/gatekeeper"},
	{"backup", "velero", "velero/velero"},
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
// a namespace with it has joined the add-on's mesh, a revision tag like prod-stable in its place points at a revision only istioctl's webhook knows, so it isnt read
func AKSIstioRevisionOf(labels map[string]string) string {
	// checking if the revision label names one of the add-on's revisions
	if rev := labels[istioRevisionLabel]; IsAKSIstioRevision(rev) {
		return rev
	}
	return ""
}

// aksIstiod tells if a workload running Istio's pilot is the AKS Istio add-on's istiod, in aks-istio-system with one of the add-on's revisions in its label or name
// the application routing add-on's Gateway API implementation runs an istiod there too, named istiod without a revision, so it isnt taken for the mesh add-on
// https://learn.microsoft.com/troubleshoot/azure/azure-kubernetes/extensions/application-routing-gateway-api
func aksIstiod(o *resource.Object) bool {
	if o.GetNamespace() != AKSIstioNamespace {
		return false
	}
	rev, ok := strings.CutPrefix(o.GetName(), "istiod-")
	return AKSIstioRevisionOf(o.GetLabels()) != "" || ok && IsAKSIstioRevision(rev)
}

// namespace takes a Namespace and lists the AKS Istio add-on when the namespace is labeled with one of its revisions, so the add-on shows even when its control plane wasnt collected
func (b *builder) namespace(o *resource.Object, src string) {
	// invoking AKSIstioRevisionOf to read the add-on's revision from the namespace's labels, its defined above
	if AKSIstioRevisionOf(o.GetLabels()) != "" {
		b.addComponent(aksIstioAddon, "", src)
	}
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

// workload takes a Deployment, DaemonSet or StatefulSet and lists the components its containers run, then reads the settings of the ones that keep them in args or env
func (b *builder) workload(o *resource.Object, src string) {
	// going through each container of the pod template, init containers too since some CNIs run their setup in one
	for _, c := range templateContainers(o) {
		// invoking recognize to find which component the image is, its defined below
		k, version, ok := recognize(c.image)
		// checking if the image is one the profile knows
		if !ok {
			continue
		}
		// checking if its Istio's pilot run by the AKS Istio add-on, if so its the add-on, not Istio run yourself, invoking aksIstiod, its defined above
		if k.name == "istio" && aksIstiod(o) {
			k = aksIstioAddon
		}
		// invoking addComponent to list it once, its defined below
		b.addComponent(k, version, src)
		// invoking settings to read what the component says about the cluster, its defined below
		b.settings(k.name, c, src)
	}
}

// addComponent takes a recognized component, its version and the workload running it and lists the component once, the first workload found is the one named
// a component first found without a version, like the AKS Istio add-on from a namespace's label, takes the version of a workload found later
func (b *builder) addComponent(k known, version, src string) {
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

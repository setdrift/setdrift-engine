// tests that the profile reads the networks, DNS, storage, components and cloud account from the objects and nodes a kind cluster and an EKS cluster have

package profile

import (
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// objects takes YAML documents and gives back each as a collected object, failing the test on one that doesnt parse
func objects(t *testing.T, docs ...string) []*resource.Object {
	t.Helper()
	var out []*resource.Object
	// going over each document
	for _, d := range docs {
		m := map[string]any{}
		if err := yaml.Unmarshal([]byte(d), &m); err != nil {
			t.Fatalf("%v\n%s", err, d)
		}
		out = append(out, resource.New(&unstructured.Unstructured{Object: m}))
	}
	return out
}

// evidence takes a profile and gives back its evidence as value <- source lines, for comparing and printing
func evidence(p *snapshotv1alpha1.Profile) []string {
	var out []string
	// going over each piece of evidence
	for _, e := range p.Evidence {
		out = append(out, e.Value+" <- "+e.Source)
	}
	return out
}

// kindObjects are the objects a kind cluster has that say something about its network, DNS and storage, with two claims, one naming the class and one naming none
var kindObjects = []string{`
apiVersion: v1
kind: ConfigMap
metadata: {name: kubeadm-config, namespace: kube-system}
data:
  ClusterConfiguration: |
    apiVersion: kubeadm.k8s.io/v1beta4
    kind: ClusterConfiguration
    networking:
      dnsDomain: cluster.local
      podSubnet: 10.244.0.0/16
      serviceSubnet: 10.96.0.0/16
`, `
apiVersion: v1
kind: ConfigMap
metadata: {name: kube-proxy, namespace: kube-system}
data:
  config.conf: |
    apiVersion: kubeproxy.config.k8s.io/v1alpha1
    kind: KubeProxyConfiguration
    clusterCIDR: 10.244.0.0/16
    mode: iptables
`, `
apiVersion: v1
kind: ConfigMap
metadata: {name: coredns, namespace: kube-system}
data:
  Corefile: |
    .:53 {
        errors
        kubernetes cluster.local in-addr.arpa ip6.arpa {
           pods insecure
        }
        forward . /etc/resolv.conf {
           max_concurrent 1000
        }
        cache 30
    }
`, `
apiVersion: v1
kind: Service
metadata: {name: kube-dns, namespace: kube-system}
spec: {clusterIP: 10.96.0.10}
`, `
apiVersion: v1
kind: Service
metadata: {name: kubernetes, namespace: default}
spec: {clusterIP: 10.96.0.1, ipFamilies: [IPv4]}
`, `
apiVersion: networking.k8s.io/v1
kind: ServiceCIDR
metadata: {name: kubernetes}
spec: {cidrs: [10.96.0.0/16]}
`, `
apiVersion: apps/v1
kind: DaemonSet
metadata: {name: kindnet, namespace: kube-system}
spec:
  template:
    spec:
      containers:
      - name: kindnet-cni
        image: docker.io/kindest/kindnetd:v20250512-df8de77b
        env:
        - {name: POD_SUBNET, value: 10.244.0.0/16}
        - {name: HOST_IP, valueFrom: {fieldRef: {fieldPath: status.hostIP}}}
`, `
apiVersion: apps/v1
kind: Deployment
metadata: {name: coredns, namespace: kube-system}
spec:
  template:
    spec:
      containers:
      - {name: coredns, image: registry.k8s.io/coredns/coredns:v1.12.1}
`, `
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: standard
  annotations: {storageclass.kubernetes.io/is-default-class: "true"}
provisioner: rancher.io/local-path
reclaimPolicy: Delete
volumeBindingMode: WaitForFirstConsumer
`, `
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: data, namespace: shop}
spec: {storageClassName: standard}
`, `
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: cache, namespace: shop}
spec: {}
`}

// check that a kind cluster's networks, DNS, plugin, proxy mode and storage come from kubeadm's, kube-proxy's and CoreDNS's settings
func TestBuildKind(t *testing.T) {
	p := Build(objects(t, kindObjects...))
	n, d := p.Network, p.Dns
	// checking if the pod and service networks come from kubeadm's configuration
	if !reflect.DeepEqual(n.PodCidrs, []string{"10.244.0.0/16"}) || !reflect.DeepEqual(n.ServiceCidrs, []string{"10.96.0.0/16"}) {
		t.Errorf("pod %v, service %v", n.PodCidrs, n.ServiceCidrs)
	}
	// checking if the plugin, proxy mode and IP family are read
	if n.Cni != "kindnet" || n.KubeProxyMode != "iptables" || !reflect.DeepEqual(n.IpFamilies, []string{"ipv4"}) {
		t.Errorf("cni %q, proxy %q, families %v", n.Cni, n.KubeProxyMode, n.IpFamilies)
	}
	// checking if the cluster domain, DNS address and upstream come from CoreDNS and the kube-dns Service
	if d.ClusterDomain != "cluster.local" || d.ClusterDnsIp != "10.96.0.10" || !reflect.DeepEqual(d.Upstreams, []string{"/etc/resolv.conf"}) {
		t.Errorf("dns %+v", d)
	}
	// checking if the default class gets both claims, the one that named it and the one that named none
	if len(p.StorageClasses) != 1 || !p.StorageClasses[0].Default || p.StorageClasses[0].Claims != 2 {
		t.Errorf("storage classes %+v, want standard as default with both claims", p.StorageClasses)
	}
	var names []string
	// collecting each component's name and version
	for _, c := range p.Components {
		names = append(names, c.Name+" "+c.Version)
	}
	// checking if kindnet and CoreDNS are found with their versions
	if want := []string{"kindnet v20250512-df8de77b", "coredns v1.12.1"}; !reflect.DeepEqual(names, want) {
		t.Errorf("components %v, want %v", names, want)
	}
	ev := evidence(p)
	// going over the evidence each source should give
	for _, want := range []string{
		"pod network 10.244.0.0/16 <- ConfigMap kube-system/kubeadm-config",
		"pod network 10.244.0.0/16 <- ConfigMap kube-system/kube-proxy",
		"pod network 10.244.0.0/16 <- apps/DaemonSet kube-system/kindnet",
		"service network 10.96.0.0/16 <- networking.k8s.io/ServiceCIDR kubernetes",
		"service network includes 10.96.0.1 <- Service default/kubernetes",
	} {
		// checking if the evidence holds it
		if !slices.Contains(ev, want) {
			t.Errorf("evidence lacks %q:\n%v", want, ev)
		}
	}
}

// check that the profile is the same whatever order the objects come in
func TestBuildOrder(t *testing.T) {
	objs := objects(t, kindObjects...)
	a := Build(objs)
	slices.Reverse(objs)
	// checking if the reversed objects give the same evidence and pod network
	if b := Build(objs); !reflect.DeepEqual(evidence(a), evidence(b)) || !reflect.DeepEqual(a.Network.PodCidrs, b.Network.PodCidrs) {
		t.Errorf("order changed the profile:\n%v\n%v", evidence(a), evidence(b))
	}
}

// check that an EKS cluster's VPC CNI settings, node subnets, security groups, VPC, host names and managed domains come from its components and custom resources
func TestBuildEKS(t *testing.T) {
	p := Build(objects(t, `
apiVersion: apps/v1
kind: DaemonSet
metadata: {name: aws-node, namespace: kube-system}
spec:
  template:
    spec:
      initContainers:
      - {name: aws-vpc-cni-init, image: 602401143452.dkr.ecr.us-east-1.amazonaws.com/amazon-k8s-cni-init:v1.20.4}
      containers:
      - name: aws-node
        image: 602401143452.dkr.ecr.us-east-1.amazonaws.com/amazon-k8s-cni:v1.20.4-eksbuild.1
        env:
        - {name: ENABLE_PREFIX_DELEGATION, value: "true"}
        - {name: AWS_VPC_K8S_CNI_EXTERNALSNAT, value: "false"}
`, `
apiVersion: eks.amazonaws.com/v1
kind: NodeClass
metadata: {name: default}
status:
  subnets:
  - {id: subnet-0aaa, zone: us-east-1a, zoneID: use1-az1}
  - {id: subnet-0bbb, zone: us-east-1b, zoneID: use1-az2}
  securityGroups:
  - {id: sg-0node, name: eks-cluster-sg}
`, `
apiVersion: apps/v1
kind: Deployment
metadata: {name: aws-load-balancer-controller, namespace: kube-system}
spec:
  template:
    spec:
      containers:
      - name: controller
        image: public.ecr.aws/eks/aws-load-balancer-controller:v2.14.1
        args: [--cluster-name=prod, --aws-vpc-id=vpc-0abc, --aws-region=us-east-1]
`, `
apiVersion: apps/v1
kind: Deployment
metadata: {name: external-dns, namespace: external-dns}
spec:
  template:
    spec:
      containers:
      - name: external-dns
        image: registry.k8s.io/external-dns/external-dns:v0.19.0
        args: [--provider=aws, --domain-filter=example.com, --domain-filter, internal.example.com]
`, `
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: web
  namespace: shop
  annotations: {alb.ingress.kubernetes.io/subnets: "subnet-0pub1, subnet-0pub2"}
spec:
  rules: [{host: shop.example.com}]
  tls: [{hosts: [shop.example.com, www.example.com]}]
`))
	n := p.Network
	// checking if the VPC CNI is found with only the switch thats on
	if n.Cni != "aws-vpc-cni" || !reflect.DeepEqual(n.CniSettings, []string{"prefix delegation"}) {
		t.Errorf("cni %q settings %v", n.Cni, n.CniSettings)
	}
	// checking if the VPC comes from the load balancer controller and the security group from the NodeClass
	if n.VpcId != "vpc-0abc" || !reflect.DeepEqual(n.SecurityGroups, []string{"sg-0node"}) {
		t.Errorf("vpc %q sgs %v", n.VpcId, n.SecurityGroups)
	}
	var subnets []string
	// collecting each subnet's use, id and zone
	for _, s := range n.Subnets {
		subnets = append(subnets, s.Use+" "+s.Id+" "+s.Zone)
	}
	// checking if the ingress's load balancer subnets and the NodeClass's node subnets are listed
	if want := []string{"load-balancers subnet-0pub1 ", "load-balancers subnet-0pub2 ", "nodes subnet-0aaa us-east-1a", "nodes subnet-0bbb us-east-1b"}; !reflect.DeepEqual(subnets, want) {
		t.Errorf("subnets %v, want %v", subnets, want)
	}
	// checking if the ingress's rule and tls host names are listed once each
	if !reflect.DeepEqual(p.Dns.Hostnames, []string{"shop.example.com", "www.example.com"}) {
		t.Errorf("host names %v", p.Dns.Hostnames)
	}
	// checking if both of external-dns's domain filters are read, in either flag form
	if !reflect.DeepEqual(p.Dns.ManagedDomains, []string{"example.com", "internal.example.com"}) {
		t.Errorf("managed domains %v", p.Dns.ManagedDomains)
	}
}

// check that the nodes give the zones, the range their addresses are in, the pod network when no component named it, the most pods and the cloud account
func TestAddNodes(t *testing.T) {
	// node builds a node with a zone, an internal address, a pod range, a provider id and an allocatable pod count
	node := func(zone, ip, podCIDR, providerID, pods string) unstructured.Unstructured {
		return unstructured.Unstructured{Object: map[string]any{
			"metadata": map[string]any{"name": "n", "labels": map[string]any{"topology.kubernetes.io/zone": zone}},
			"spec":     map[string]any{"podCIDR": podCIDR, "providerID": providerID},
			"status": map[string]any{
				"addresses":   []any{map[string]any{"type": "InternalIP", "address": ip}, map[string]any{"type": "Hostname", "address": "n"}},
				"allocatable": map[string]any{"pods": pods},
			},
		}}
	}
	p := AddNodes(nil, []unstructured.Unstructured{
		node("us-central1-a", "10.128.0.5", "10.4.0.0/24", "gce://my-project/us-central1-a/gke-a", "110"),
		node("us-central1-a", "10.128.0.9", "10.4.1.0/24", "gce://my-project/us-central1-a/gke-b", "110"),
		node("us-central1-b", "10.128.1.20", "10.4.2.0/24", "gce://my-project/us-central1-b/gke-c", "64"),
	})
	// checking if the GCP project and both zones are read
	if p.Cloud.Account != "my-project" || !reflect.DeepEqual(p.Cloud.Zones, []string{"us-central1-a", "us-central1-b"}) {
		t.Errorf("cloud %+v", p.Cloud)
	}
	// checking if the pod network covers the node ranges, marked as from the nodes, with the node range size and the most pods
	if !reflect.DeepEqual(p.Network.PodCidrs, []string{"10.4.0.0/22"}) || !p.Network.PodCidrsFromNodes || p.Network.NodePodPrefix != 24 || p.Network.MaxPodsPerNode != 110 {
		t.Errorf("pods %v /%d max %d", p.Network.PodCidrs, p.Network.NodePodPrefix, p.Network.MaxPodsPerNode)
	}
	var nodes []string
	// collecting each zone's node range
	for _, r := range p.Network.NodeRanges {
		nodes = append(nodes, r.Zone+" "+r.Cidr)
	}
	// checking if each zone gets the smallest range holding the addresses of its nodes
	if want := []string{"us-central1-a 10.128.0.0/28", "us-central1-b 10.128.1.20/32"}; !reflect.DeepEqual(nodes, want) {
		t.Errorf("node ranges %v, want %v", nodes, want)
	}

	// checking if a pod network a component named is kept
	named := &snapshotv1alpha1.Profile{Network: &snapshotv1alpha1.ProfileNetwork{PodCidrs: []string{"10.4.0.0/14"}}}
	if p := AddNodes(named, []unstructured.Unstructured{node("a", "10.0.0.1", "10.4.0.0/24", "", "")}); !reflect.DeepEqual(p.Network.PodCidrs, []string{"10.4.0.0/14"}) {
		t.Errorf("named pod network replaced: %v", p.Network.PodCidrs)
	}

	// checking if an Azure provider id gives the subscription and resource group
	az := AddNodes(nil, []unstructured.Unstructured{node("eastus-1", "10.224.0.4", "", "azure:///subscriptions/0000-1111/resourceGroups/MC_rg_aks_eastus/providers/Microsoft.Compute/virtualMachineScaleSets/aks-pool/virtualMachines/0", "250")})
	if az.Cloud.Account != "0000-1111" || az.Cloud.ResourceGroup != "MC_rg_aks_eastus" {
		t.Errorf("azure cloud %+v", az.Cloud)
	}

	// checking if GKE nodes with no network plugin found run GKE's built-in networking, and nodes without the node pool label dont
	gke := AddNodes(nil, []unstructured.Unstructured{node("us-central1-a", "10.128.0.5", "10.88.0.0/24", "gce://p/us-central1-a/n", "110")})
	if gke.Network.Cni != "" {
		t.Errorf("not labelled as GKE nodes, cni %q", gke.Network.Cni)
	}
	gn := node("us-central1-a", "10.128.0.5", "10.88.0.0/24", "gce://p/us-central1-a/n", "110")
	gn.SetLabels(map[string]string{"topology.kubernetes.io/zone": "us-central1-a", "cloud.google.com/gke-nodepool": "default-pool"})
	// checking if labelled GKE nodes get gke-default
	if p := AddNodes(nil, []unstructured.Unstructured{gn}); p.Network.Cni != "gke-default" {
		t.Errorf("GKE nodes, cni %q", p.Network.Cni)
	}
	// checking if a network plugin already found is kept
	if p := AddNodes(&snapshotv1alpha1.Profile{Network: &snapshotv1alpha1.ProfileNetwork{Cni: "gke-netd"}}, []unstructured.Unstructured{gn}); p.Network.Cni != "gke-netd" {
		t.Errorf("netd found, cni %q", p.Network.Cni)
	}

	// checking if aks's fault domain label, like 0, isnt taken for a zone
	fd := AddNodes(nil, []unstructured.Unstructured{node("0", "10.224.0.4", "", "", "250")})
	if len(fd.Cloud.Zones) != 0 || fd.Network.NodeRanges[0].Zone != "" {
		t.Errorf("fault domain taken for a zone: zones %v, node ranges %+v", fd.Cloud.Zones, fd.Network.NodeRanges)
	}
}

// check that AKS's pod network is read from azure cni, the NodeNetworkConfig first, and under overlay the ip-masq-agent's ranges when theres no NodeNetworkConfig, but not under its other modes, where theyre the vnet
func TestBuildAKS(t *testing.T) {
	// cns builds the cns-config ConfigMap for an azure cni scenario
	cns := func(scenario string) string {
		return `
apiVersion: v1
kind: ConfigMap
metadata: {name: cns-config, namespace: kube-system}
data:
  cns_config.json: '{"CNIConflistScenario": "` + scenario + `", "ChannelMode": "CRD"}'
`
	}
	// the ip-masq-agent's ranges, the pod network under overlay
	const masq = `
apiVersion: v1
kind: ConfigMap
metadata: {name: azure-ip-masq-agent-config-reconciled, namespace: kube-system}
data:
  ip-masq-agent-reconciled: |
    MasqLinkLocal: true
    NonMasqueradeCIDRs:
    - 10.244.0.0/16
`
	// a NodeNetworkConfig with the overlay's pod network
	const nnc = `
apiVersion: acn.azure.com/v1alpha
kind: NodeNetworkConfig
metadata: {name: aks-nodepool1-0, namespace: kube-system}
status:
  networkContainers:
  - {type: Overlay, subnetAddressSpace: 10.248.0.0/16, primaryIP: 10.248.0.0/24}
`
	// checking if overlay takes the pod network from the ip-masq-agent
	if p := Build(objects(t, cns("v4overlay"), masq)); !reflect.DeepEqual(p.Network.PodCidrs, []string{"10.244.0.0/16"}) || !slices.Contains(p.Network.CniSettings, "overlay") {
		t.Errorf("overlay from ip-masq-agent: pods %v settings %v", p.Network.PodCidrs, p.Network.CniSettings)
	}
	// checking if a NodeNetworkConfig gives the pod network first
	if p := Build(objects(t, cns("v4overlay"), masq, nnc)); !reflect.DeepEqual(p.Network.PodCidrs, []string{"10.248.0.0/16"}) {
		t.Errorf("overlay with a NodeNetworkConfig: pods %v", p.Network.PodCidrs)
	}
	// checking if the ip-masq-agent's ranges are left out when its not overlay
	if p := Build(objects(t, cns("v4swift"), masq)); len(p.Network.PodCidrs) != 0 {
		t.Errorf("not overlay, the vnet taken for the pod network: %v", p.Network.PodCidrs)
	}
	// checking if the ranges pods reach without SNAT are listed as CNI settings
	if p := Build(objects(t, cns("v4overlay"), masq)); !slices.Contains(p.Network.CniSettings, "no SNAT to 10.244.0.0/16") {
		t.Errorf("no SNAT range missing: %v", p.Network.CniSettings)
	}

	// cns-config of a mode that isnt overlay, with the conflist every such mode uses
	const flat = `
apiVersion: v1
kind: ConfigMap
metadata: {name: cns-config, namespace: kube-system}
data:
  cns_config.json: '{"CNIConflistFilepath": "/etc/cni/net.d/10-azure.conflist", "CNIConflistScenario": "swift"}'
`
	// checking if its read as the flat model, not overlay
	if p := Build(objects(t, flat)); !reflect.DeepEqual(p.Network.CniSettings, []string{"flat"}) {
		t.Errorf("flat cns-config: settings %v", p.Network.CniSettings)
	}
	// checking if cns-config naming no conflist says nothing about the model
	if p := Build(objects(t, cns("swift"))); len(p.Network.CniSettings) != 0 {
		t.Errorf("no conflist named: settings %v", p.Network.CniSettings)
	}

	// the user's own ip-masq-agent configuration, an entry thats not a range and another key that holds no ranges
	const custom = `
apiVersion: v1
kind: ConfigMap
metadata: {name: azure-ip-masq-agent-config, namespace: kube-system}
data:
  ip-masq-agent: |
    nonMasqueradeCIDRs:
    - 10.0.0.0/8
    - 192.168.10.0/24
    - not-a-range
    masqLinkLocal: false
  notes: hunter2
`
	p := Build(objects(t, custom))
	// checking if only the ranges are listed, nothing else of the ConfigMap
	if want := []string{"no SNAT to 10.0.0.0/8", "no SNAT to 192.168.10.0/24"}; !reflect.DeepEqual(p.Network.CniSettings, want) {
		t.Errorf("custom ip-masq-agent: settings %v, want %v", p.Network.CniSettings, want)
	}
	// checking if the custom ranges arent taken for the pod network
	if len(p.Network.PodCidrs) != 0 {
		t.Errorf("custom ranges taken for the pod network: %v", p.Network.PodCidrs)
	}
	// checking if no other value of the ConfigMap reached the evidence
	for _, e := range p.Evidence {
		if strings.Contains(e.Value, "hunter2") || strings.Contains(e.Value, "not-a-range") {
			t.Errorf("ConfigMap value copied: %q", e.Value)
		}
	}
}

// check that AKS's network model is read from the nodes, overlay by its label, flat under Azure CNI without it, and kubenet from pod ranges with no network plugin found
func TestAKSNetworkNodes(t *testing.T) {
	// node builds an AKS node, labelled overlay or not, with a pod range or not
	node := func(overlay bool, podCIDR string) unstructured.Unstructured {
		labels := map[string]any{"kubernetes.azure.com/agentpool": "nodepool1"}
		// checking if the node is labelled overlay
		if overlay {
			labels["kubernetes.azure.com/azure-cni-overlay"] = "true"
		}
		return unstructured.Unstructured{Object: map[string]any{
			"metadata": map[string]any{"name": "n", "labels": labels},
			"spec":     map[string]any{"podCIDR": podCIDR, "providerID": "azure:///subscriptions/0000-1111/resourceGroups/MC_rg/providers/Microsoft.Compute/virtualMachineScaleSets/aks-nodepool1/virtualMachines/0"},
		}}
	}
	azureCNI := func() *snapshotv1alpha1.Profile {
		return &snapshotv1alpha1.Profile{Network: &snapshotv1alpha1.ProfileNetwork{Cni: "azure-cni"}}
	}
	// checking if the overlay label gives overlay
	if p := AddNodes(azureCNI(), []unstructured.Unstructured{node(true, "")}); !reflect.DeepEqual(p.Network.CniSettings, []string{"overlay"}) {
		t.Errorf("overlay label: settings %v", p.Network.CniSettings)
	}
	// checking if Azure CNI without the label gives flat
	if p := AddNodes(azureCNI(), []unstructured.Unstructured{node(false, "")}); !reflect.DeepEqual(p.Network.CniSettings, []string{"flat"}) {
		t.Errorf("Azure CNI without the label: settings %v", p.Network.CniSettings)
	}
	// checking if Azure CNI powered by Cilium without the label gives flat too
	cilium := &snapshotv1alpha1.Profile{Network: &snapshotv1alpha1.ProfileNetwork{Cni: "azure-cni, azure-cni-cilium"}}
	if p := AddNodes(cilium, []unstructured.Unstructured{node(false, "")}); !reflect.DeepEqual(p.Network.CniSettings, []string{"flat"}) {
		t.Errorf("Cilium without the label: settings %v", p.Network.CniSettings)
	}
	// checking if nodes with pod ranges and no network plugin found are kubenet
	if p := AddNodes(nil, []unstructured.Unstructured{node(false, "10.244.0.0/24"), node(false, "10.244.1.0/24")}); p.Network.Cni != "kubenet" || len(p.Network.CniSettings) != 0 {
		t.Errorf("kubenet: cni %q settings %v", p.Network.Cni, p.Network.CniSettings)
	}
	// checking if a node without a pod range keeps it from being kubenet
	if p := AddNodes(nil, []unstructured.Unstructured{node(false, "10.244.0.0/24"), node(false, "")}); p.Network.Cni != "" {
		t.Errorf("a node without a pod range: cni %q", p.Network.Cni)
	}
	// checking if another network plugin found is kept, a cluster bringing its own CNI isnt kubenet
	byo := &snapshotv1alpha1.Profile{Network: &snapshotv1alpha1.ProfileNetwork{Cni: "calico"}}
	if p := AddNodes(byo, []unstructured.Unstructured{node(false, "10.244.0.0/24")}); p.Network.Cni != "calico" || len(p.Network.CniSettings) != 0 {
		t.Errorf("own CNI: cni %q settings %v", p.Network.Cni, p.Network.CniSettings)
	}
	// checking if nodes that arent AKS's say nothing about it
	gke := node(false, "10.4.0.0/24")
	gke.Object["spec"].(map[string]any)["providerID"] = "gce://p/us-central1-a/n"
	if p := AddNodes(nil, []unstructured.Unstructured{gke}); p.Network.Cni != "" || len(p.Network.CniSettings) != 0 {
		t.Errorf("not AKS: cni %q settings %v", p.Network.Cni, p.Network.CniSettings)
	}
}

// check that the upstream ip-masq-agent ConfigMap gives its ranges as no SNAT settings, in yaml or json, and nothing else of it
func TestIPMasqAgent(t *testing.T) {
	// the yaml form GKE's docs use, with an entry thats not a range and keys other than config
	const yamlCfg = `
apiVersion: v1
kind: ConfigMap
metadata: {name: ip-masq-agent, namespace: kube-system}
data:
  config: |
    nonMasqueradeCIDRs:
    - 10.4.0.0/14
    - " 172.16.0.0/12 "
    - hunter2
    masqLinkLocal: true
    resyncInterval: 60s
  other: |
    nonMasqueradeCIDRs:
    - 192.168.0.0/16
`
	p := Build(objects(t, yamlCfg))
	// checking if only the config key's ranges are listed
	if want := []string{"no SNAT to 10.4.0.0/14", "no SNAT to 172.16.0.0/12"}; !reflect.DeepEqual(p.Network.CniSettings, want) {
		t.Errorf("yaml config: settings %v, want %v", p.Network.CniSettings, want)
	}
	// checking if no other value of the ConfigMap reached the evidence
	for _, e := range p.Evidence {
		if strings.Contains(e.Value, "hunter2") || strings.Contains(e.Value, "60s") || strings.Contains(e.Value, "192.168") {
			t.Errorf("ConfigMap value copied: %q", e.Value)
		}
	}

	// the json form the upstream README allows
	const jsonCfg = `
apiVersion: v1
kind: ConfigMap
metadata: {name: ip-masq-agent, namespace: kube-system}
data:
  config: '{"nonMasqueradeCIDRs": ["10.0.0.0/8", "fd00::/8"], "masqLinkLocal": false}'
`
	// checking if json reads the same, IPv6 ranges included
	if p := Build(objects(t, jsonCfg)); !reflect.DeepEqual(p.Network.CniSettings, []string{"no SNAT to 10.0.0.0/8", "no SNAT to fd00::/8"}) {
		t.Errorf("json config: settings %v", p.Network.CniSettings)
	}

	// a config that doesnt parse
	const broken = `
apiVersion: v1
kind: ConfigMap
metadata: {name: ip-masq-agent, namespace: kube-system}
data:
  config: 'nonMasqueradeCIDRs: [10.0.0.0/8'
`
	// the same ConfigMap in another namespace, which isnt the agent's
	const elsewhere = `
apiVersion: v1
kind: ConfigMap
metadata: {name: ip-masq-agent, namespace: shop}
data:
  config: 'nonMasqueradeCIDRs: [10.0.0.0/8]'
`
	// checking if neither gives a setting, and no GKE default ranges are assumed without the ConfigMap
	if p := Build(objects(t, broken, elsewhere)); len(p.Network.CniSettings) != 0 {
		t.Errorf("broken or other namespace: settings %v", p.Network.CniSettings)
	}
}

// check that GKE's own networking and kube-dns are recognized, and the cluster domain is read from kube-dns's flag
func TestBuildGKE(t *testing.T) {
	p := Build(objects(t, `
apiVersion: apps/v1
kind: DaemonSet
metadata: {name: netd, namespace: kube-system}
spec:
  template:
    spec:
      containers:
      - {name: netd, image: gke.gcr.io/netd:v0.8.4-gke.7}
`, `
apiVersion: apps/v1
kind: Deployment
metadata: {name: kube-dns, namespace: kube-system}
spec:
  template:
    spec:
      containers:
      - name: kubedns
        image: gke.gcr.io/k8s-dns-kube-dns:1.26.4-gke.1
        args: [--domain=cluster.local., --dns-port=10053]
`))
	// checking if netd is recognized and the cluster domain is read without its trailing dot
	if p.Network.Cni != "gke-netd" || p.Dns.ClusterDomain != "cluster.local" {
		t.Errorf("cni %q, cluster domain %q", p.Network.Cni, p.Dns.ClusterDomain)
	}
}

// check that the EKS API's VPC, subnets, security groups, service network and endpoint access go into the profile
func TestAddEKS(t *testing.T) {
	p := AddEKS(nil, EKS{
		Account: "111111111111", Region: "us-east-1", VpcID: "vpc-0abc",
		SubnetIDs: []string{"subnet-0b", "subnet-0a"}, SecurityGroupIDs: []string{"sg-0extra"}, ClusterSecurityGroupID: "sg-0cluster",
		ServiceIPv4CIDR: "172.20.0.0/16", IPFamily: "ipv4",
		EndpointPublicAccess: true, EndpointPrivateAccess: true, PublicAccessCIDRs: []string{"0.0.0.0/0"},
	})
	n := p.Network
	// checking if the cloud, account and VPC are set
	if p.Cloud.Provider != "aws" || p.Cloud.Account != "111111111111" || n.VpcId != "vpc-0abc" {
		t.Errorf("cloud %+v vpc %q", p.Cloud, n.VpcId)
	}
	// checking if both subnets are listed for the control plane, sorted
	if len(n.Subnets) != 2 || n.Subnets[0].Id != "subnet-0a" || n.Subnets[0].Use != "control-plane" {
		t.Errorf("subnets %+v", n.Subnets)
	}
	// checking if both security groups and the service network are listed
	if !reflect.DeepEqual(n.SecurityGroups, []string{"sg-0cluster", "sg-0extra"}) || !reflect.DeepEqual(n.ServiceCidrs, []string{"172.20.0.0/16"}) {
		t.Errorf("sgs %v service %v", n.SecurityGroups, n.ServiceCidrs)
	}
	// checking if both endpoints are named with the ranges allowed to reach the public one
	if n.ApiEndpointAccess != "public and private" || !reflect.DeepEqual(n.ApiPublicAccessCidrs, []string{"0.0.0.0/0"}) {
		t.Errorf("endpoint %q from %v", n.ApiEndpointAccess, n.ApiPublicAccessCidrs)
	}
}

// check that the ServiceCIDRs read outside the pipeline give the Service range of a namespace export of an EKS Auto Mode cluster, whose profile had none, and dont add to one the profile already has
func TestAddServiceCIDRs(t *testing.T) {
	cidr := unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "networking.k8s.io/v1", "kind": "ServiceCIDR",
		"metadata": map[string]any{"name": "kubernetes"},
		"spec":     map[string]any{"cidrs": []any{"172.20.0.0/16"}},
	}}
	// the profile of a namespace export of EKS Auto Mode, its nodes addresses and pods per node only
	auto := &snapshotv1alpha1.Profile{Network: &snapshotv1alpha1.ProfileNetwork{
		NodeRanges:     []*snapshotv1alpha1.ProfileSubnet{{Cidr: "10.0.1.10/32", Zone: "us-east-2a", Use: "nodes"}, {Cidr: "10.0.2.20/32", Zone: "us-east-2b", Use: "nodes"}},
		MaxPodsPerNode: 27,
	}}
	p := AddServiceCIDRs(auto, []unstructured.Unstructured{cidr})
	if !reflect.DeepEqual(p.Network.ServiceCidrs, []string{"172.20.0.0/16"}) || !slices.ContainsFunc(p.Evidence, func(e *snapshotv1alpha1.ProfileEvidence) bool { return e.Source == "the ServiceCIDRs" }) {
		t.Errorf("service %v evidence %v", p.Network.ServiceCidrs, p.Evidence)
	}
	// checking that a profile with a Service range keeps only its own
	known := &snapshotv1alpha1.Profile{Network: &snapshotv1alpha1.ProfileNetwork{ServiceCidrs: []string{"10.96.0.0/12"}}}
	if p := AddServiceCIDRs(known, []unstructured.Unstructured{cidr}); !reflect.DeepEqual(p.Network.ServiceCidrs, []string{"10.96.0.0/12"}) {
		t.Errorf("known %v", p.Network.ServiceCidrs)
	}
}

// check that the classification gives the cloud and region and an EKS ARN gives the account, without replacing what was already found
func TestSetPlatform(t *testing.T) {
	p := SetPlatform(nil, &snapshotv1alpha1.Cluster{
		ProviderId:     "arn:aws:eks:us-west-2:222222222222:cluster/west",
		Classification: &snapshotv1alpha1.Platform{Infrastructure: "aws", Region: "us-west-2"},
	})
	// checking if the cloud, region and account come from the classification and the ARN
	if p.Cloud.Provider != "aws" || p.Cloud.Region != "us-west-2" || p.Cloud.Account != "222222222222" {
		t.Errorf("cloud %+v", p.Cloud)
	}
	kept := &snapshotv1alpha1.Profile{Cloud: &snapshotv1alpha1.ProfileCloud{Account: "my-project"}}
	// checking if an account already found is kept while the cloud is filled in
	if p := SetPlatform(kept, &snapshotv1alpha1.Cluster{Classification: &snapshotv1alpha1.Platform{Infrastructure: "gcp"}}); p.Cloud.Account != "my-project" || p.Cloud.Provider != "gcp" {
		t.Errorf("cloud %+v", p.Cloud)
	}
}

// check that the covering range is the smallest holding every address or range, one per family
func TestCovering(t *testing.T) {
	// going over sets of addresses and ranges and their covering ranges
	for _, c := range []struct {
		in   []string
		want []string
	}{
		{[]string{"10.0.0.0/24", "10.0.1.0/24"}, []string{"10.0.0.0/23"}},
		{[]string{"10.0.0.0/24", "10.0.3.0/24"}, []string{"10.0.0.0/22"}},
		{[]string{"192.168.1.7/32"}, []string{"192.168.1.7/32"}},
		{[]string{"10.0.0.1/32", "10.255.0.1/32"}, []string{"10.0.0.0/8"}},
		{[]string{"10.0.0.0/16", "10.0.4.0/24"}, []string{"10.0.0.0/16"}},
		{[]string{"10.0.0.1/32", "fd00::1/128", "fd00::ff/128"}, []string{"10.0.0.1/32", "fd00::/120"}},
	} {
		var in []netip.Prefix
		// parsing each range
		for _, s := range c.in {
			in = append(in, netip.MustParsePrefix(s))
		}
		var got []string
		// invoking covering, its defined in cidr.go, and collecting the ranges as strings
		for _, p := range covering(in) {
			got = append(got, p.String())
		}
		// checking if the covering ranges are as expected
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("covering(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}

// check that images are recognized whatever their registry, tag or digest, and that a lookalike name is not
func TestRecognize(t *testing.T) {
	// going over images and the component and version each should give
	for _, c := range []struct{ image, name, version string }{
		{"quay.io/cilium/cilium:v1.18.2@sha256:abc", "cilium", "v1.18.2"},
		{"localhost:5000/coredns/coredns:v1.12.1", "coredns", "v1.12.1"},
		{"quay.io/jetstack/cert-manager-controller:v1.19.1", "cert-manager", "v1.19.1"},
		{"docker.io/calico/node:v3.30.0", "calico", "v3.30.0"},
		{"public.ecr.aws/karpenter/controller:1.8.0", "karpenter", "1.8.0"},
		{"registry.example.com/team/my-coredns-fork:1", "", ""},
		{"nginx:1.29", "", ""},
	} {
		// invoking recognize, its defined in components.go
		k, v, ok := recognize(c.image)
		// checking if the component and version are as expected, and only known images are recognized
		if k.name != c.name || v != c.version || ok != (c.name != "") {
			t.Errorf("recognize(%q) = %q %q %v, want %q %q", c.image, k.name, v, ok, c.name, c.version)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

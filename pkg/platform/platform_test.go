// tests the platform classification, from the signals each kind of evidence gives to the decision, its summary and its export directory

package platform

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// obj builds a collected object of the given kind, namespace and name, for the object signals
func obj(apiVersion, kind, ns, name string) *resource.Object {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind,
		"metadata": map[string]any{"name": name, "namespace": ns}}}
	return resource.New(u)
}

// check that the platform, whether its managed, the confidence and the region are decided right for each mix of evidence
func TestDecide(t *testing.T) {
	kubeadmConfig := obj("v1", "ConfigMap", "kube-system", "kubeadm-config")
	// going over each mix of evidence and what it should decide
	for _, c := range []struct {
		name    string
		signals []Signal
		dist    Distribution
		infra   Infrastructure
		managed string // "managed", "self-managed" or ""
		conf    Confidence
		region  string
	}{
		{"EKS from the kubeconfig alone",
			FromKubeconfig(Kubeconfig{Context: "prod", Server: "https://ABC.gr7.us-east-2.eks.amazonaws.com", ExecCmd: "aws", ExecArgs: []string{"eks", "get-token", "--cluster-name", "prod"}}),
			EKS, AWS, "managed", HighConfidence, "us-east-2"},
		{"EKS from the server and nodes (context renamed, endpoint private)",
			append(FromServer("v1.37.1-eks-91f89a9", []string{"apps", "vpcresources.k8s.aws"}),
				FromNodes([]Node{{ProviderID: "aws:///us-east-2a/i-0abc", Labels: map[string]string{"eks.amazonaws.com/compute-type": "auto", "topology.kubernetes.io/region": "us-east-2"}}})...),
			EKS, AWS, "managed", HighConfidence, "us-east-2"},
		{"AKS from its API server address",
			FromKubeconfig(Kubeconfig{Server: "https://prod-dns-abc123.hcp.westeurope.azmk8s.io:443"}),
			AKS, Azure, "managed", HighConfidence, "westeurope"},
		{"kind: context, node provider ID and kubeadm",
			append(append(FromKubeconfig(Kubeconfig{Context: "kind-dev", Server: "https://127.0.0.1:54321"}),
				FromNodes([]Node{{ProviderID: "kind://docker/dev/dev-control-plane"}})...),
				FromObjects([]*resource.Object{kubeadmConfig, obj("apps/v1", "DaemonSet", "kube-system", "kindnet")})...),
			Kind, Local, "self-managed", HighConfidence, ""},
		{"minikube on the docker driver: its node labels, with kubeadm and kindnet",
			append(append(FromKubeconfig(Kubeconfig{Context: "minikube", Server: "https://127.0.0.1:50123"}),
				FromNodes([]Node{{Name: "minikube", Labels: map[string]string{"minikube.k8s.io/name": "minikube", "minikube.k8s.io/primary": "true", "minikube.k8s.io/version": "v1.39.0"}}})...),
				FromObjects([]*resource.Object{kubeadmConfig, obj("apps/v1", "DaemonSet", "kube-system", "kindnet")})...),
			Minikube, Local, "self-managed", HighConfidence, ""},
		{"k3s from k3d: context, server version, API group and node provider ID",
			append(append(FromKubeconfig(Kubeconfig{Context: "k3d-dev", Server: "https://0.0.0.0:50124"}),
				FromServer("v1.36.4+k3s1", []string{"apps", "helm.cattle.io", "k3s.cattle.io"})...),
				FromNodes([]Node{{Name: "k3d-dev-server-0", ProviderID: "k3s://k3d-dev-server-0", Labels: map[string]string{"node.kubernetes.io/instance-type": "k3s"}}})...),
			K3s, Local, "self-managed", HighConfidence, ""},
		{"k3s from its own kubeconfig, context named default",
			append(append(FromKubeconfig(Kubeconfig{Context: "default", Server: "https://127.0.0.1:6443"}),
				FromServer("v1.36.4+k3s1", []string{"k3s.cattle.io"})...),
				FromNodes([]Node{{ProviderID: "k3s://server"}})...),
			K3s, Local, "self-managed", HighConfidence, ""},
		{"RKE2 from its server version, k3s's API group and its node provider ID",
			append(FromServer("v1.35.2+rke2r1", []string{"apps", "helm.cattle.io", "k3s.cattle.io"}),
				FromNodes([]Node{{Name: "shop-server-0", ProviderID: "rke2://shop-server-0", Labels: map[string]string{"node.kubernetes.io/instance-type": "rke2"}}})...),
			RKE2, UnknownInfra, "self-managed", HighConfidence, ""},
		{"RKE2 from its node provider ID alone, server version unread",
			FromNodes([]Node{{ProviderID: "rke2://shop-server-0"}}),
			RKE2, UnknownInfra, "self-managed", HighConfidence, ""},
		{"RKE2 on AWS with the AWS cloud provider: AWS provider IDs, RKE2's version",
			append(FromServer("v1.35.2+rke2r1", []string{"k3s.cattle.io"}),
				FromNodes([]Node{{ProviderID: "aws:///us-east-2a/i-0abc", Labels: map[string]string{"topology.kubernetes.io/region": "us-east-2"}}})...),
			RKE2, AWS, "self-managed", HighConfidence, "us-east-2"},
		{"Docker Desktop's kubeadm cluster: context, node name and kubeadm",
			append(append(FromKubeconfig(Kubeconfig{Context: "docker-desktop", Server: "https://kubernetes.docker.internal:6443"}),
				FromNodes([]Node{{Name: "docker-desktop"}})...),
				FromObjects([]*resource.Object{kubeadmConfig})...),
			DockerDesktop, Local, "self-managed", MediumConfidence, ""},
		{"Docker Desktop's node with the context renamed",
			append(FromNodes([]Node{{Name: "docker-desktop"}}), FromObjects([]*resource.Object{kubeadmConfig})...),
			DockerDesktop, Local, "self-managed", MediumConfidence, ""},
		{"kubeadm on Azure VMs: Azure nodes and disks, no AKS labels",
			append(FromNodes([]Node{{ProviderID: "azure:///subscriptions/s/resourceGroups/rg/providers/Microsoft.Compute/virtualMachines/vm0",
				Labels: map[string]string{"topology.kubernetes.io/region": "eastus"}}}),
				FromObjects([]*resource.Object{kubeadmConfig, obj("storage.k8s.io/v1", "CSIDriver", "", "disk.csi.azure.com")})...),
			Kubeadm, Azure, "self-managed", MediumConfidence, "eastus"},
		{"only a local API server address",
			FromKubeconfig(Kubeconfig{Context: "mine", Server: "https://127.0.0.1:6443"}),
			Unknown, Local, "", NoConfidence, ""},
		{"nothing at all", nil, Unknown, UnknownInfra, "", NoConfidence, ""},
	} {
		// invoking Decide on the signals, its defined in platform.go
		got := Decide(c.signals)
		managed := ""
		// checking if Managed is set, if so its worded as managed or self-managed
		if got.Managed != nil {
			managed = map[bool]string{true: "managed", false: "self-managed"}[*got.Managed]
		}
		// checking if the distribution, infrastructure, managed, confidence and region are as expected
		if got.Distribution != c.dist || got.Infrastructure != c.infra || managed != c.managed || got.Confidence != c.conf || got.Region != c.region {
			t.Errorf("%s: %s/%s %s %q %q, want %s/%s %s %q %q\n%v", c.name, got.Distribution, got.Infrastructure, managed, got.Confidence, got.Region,
				c.dist, c.infra, c.managed, c.conf, c.region, got.Evidence)
		}
	}
}

// check that medium evidence for another distribution isnt a conflict, minikube runs kind's kindnet and both are built with kubeadm
func TestDecideMinikubeWithKindnet(t *testing.T) {
	got := Decide(append(FromNodes([]Node{{Name: "minikube", Labels: map[string]string{"minikube.k8s.io/name": "minikube"}}}),
		FromObjects([]*resource.Object{obj("v1", "ConfigMap", "kube-system", "kubeadm-config"), obj("apps/v1", "DaemonSet", "kube-system", "kindnet")})...))
	// checking if minikube is chosen with high confidence and nothing conflicts
	if !got.Is(Minikube) || got.Confidence != HighConfidence || got.InfraConfidence != HighConfidence || len(got.Conflicts) > 0 {
		t.Errorf("%+v", got)
	}
}

// check that strong evidence for two platforms is a conflict with low confidence, so no platform rule is acted on
func TestDecideConflict(t *testing.T) {
	got := Decide(append(FromKubeconfig(Kubeconfig{Context: "arn:aws:eks:us-east-2:111122223333:cluster/prod"}),
		FromNodes([]Node{{ProviderID: "azure:///subscriptions/s/vm", Labels: map[string]string{"kubernetes.azure.com/cluster": "x"}}})...))
	// checking if neither platform is chosen and the conflict is recorded with low confidence
	if got.Is(EKS) || got.Is(AKS) || len(got.Conflicts) == 0 || got.Confidence != LowConfidence {
		t.Errorf("%+v", got)
	}
}

// check that the context names, server addresses and credential plugins each tool writes are recognized
func TestFromKubeconfigPatterns(t *testing.T) {
	// going over each context name, server address and credential plugin and the distribution it points to
	for _, c := range []struct {
		k    Kubeconfig
		want Distribution
	}{
		{Kubeconfig{Context: "gke_my-project_us-central1_prod"}, GKE},
		{Kubeconfig{ExecCmd: "/usr/local/bin/gke-gcloud-auth-plugin"}, GKE},
		{Kubeconfig{ExecCmd: "kubelogin", ExecArgs: []string{"get-token", "--server-id", "6dae42f8"}}, AKS},
		// int128/kubelogin, the generic OIDC one, isnt AKS
		{Kubeconfig{ExecCmd: "kubelogin", ExecArgs: []string{"get-token", "--oidc-issuer-url", "https://idp"}}, Unknown},
		{Kubeconfig{ExecCmd: `C:\tools\aws.exe`, ExecArgs: []string{"--region", "eu-west-1", "eks", "get-token"}}, EKS},
		{Kubeconfig{Server: "https://api.prod.abcd.p1.openshiftapps.com:6443"}, OpenShift},
		{Kubeconfig{Context: "k3d-dev"}, K3s},
		{Kubeconfig{Context: "docker-desktop"}, DockerDesktop},
	} {
		got := Decide(FromKubeconfig(c.k)).Distribution
		// checking if the distribution is the expected one
		if got != c.want {
			t.Errorf("%+v: %q, want %q", c.k, got, c.want)
		}
	}
}

// check that the summary names the infrastructure, and the distribution on it when they differ
func TestSummary(t *testing.T) {
	c := Decide(FromNodes([]Node{{ProviderID: "azure:///x", Labels: map[string]string{"topology.kubernetes.io/region": "eastus"}}}))
	c2 := Decide(append(FromNodes([]Node{{ProviderID: "azure:///x"}}), FromObjects([]*resource.Object{obj("v1", "ConfigMap", "kube-system", "kubeadm-config")})...))
	// checking if both summaries name Azure
	for _, s := range []string{c.Summary(), c2.Summary()} {
		if !strings.Contains(s, "Azure") {
			t.Errorf("summary %q", s)
		}
	}
	// checking if kubeadm on Azure VMs is summarized with the distribution on the infrastructure
	if got := c2.Summary(); got != "kubeadm on Azure, medium confidence" {
		t.Errorf("summary %q", got)
	}
}

// check that each classification gets the right platform directory, and none with only weak evidence
func TestDir(t *testing.T) {
	kubeadmConfig := obj("v1", "ConfigMap", "kube-system", "kubeadm-config")
	// going over each classification and the directory it should get
	for _, c := range []struct {
		name    string
		signals []Signal
		want    string
	}{
		{"EKS", FromKubeconfig(Kubeconfig{Context: "arn:aws:eks:us-east-2:1:cluster/x"}), "platform/aws/eks"},
		{"AKS", FromKubeconfig(Kubeconfig{Server: "https://x.hcp.eastus.azmk8s.io"}), "platform/azure/aks"},
		{"kubeadm on Azure VMs", append(FromNodes([]Node{{ProviderID: "azure:///vm"}}), FromObjects([]*resource.Object{kubeadmConfig})...), "platform/azure/vm"},
		{"unknown distribution on AWS", FromNodes([]Node{{ProviderID: "aws:///us-east-2a/i-1"}}), "platform/aws/vm"},
		{"kind", FromNodes([]Node{{ProviderID: "kind://docker/x/x"}}), "platform/local/kind"},
		{"k3s, infrastructure unknown", FromServer("v1.35.1+k3s1", nil), "platform/other/k3s"},
		{"RKE2, infrastructure unknown", FromNodes([]Node{{ProviderID: "rke2://x"}}), "platform/other/rke2"},
		{"Docker Desktop", append(FromNodes([]Node{{Name: "docker-desktop"}}), FromObjects([]*resource.Object{kubeadmConfig})...), "platform/local/docker-desktop"},
		{"k3s on vSphere", append(FromServer("v1.35.1+k3s1", nil), FromNodes([]Node{{ProviderID: "vsphere://x"}})...), "platform/other/k3s"},
		{"only a local API address (weak)", FromKubeconfig(Kubeconfig{Server: "https://127.0.0.1:6443"}), ""},
		{"nothing", nil, ""},
	} {
		// checking if Dir gives back the expected directory, its defined in platform.go
		if got := Decide(c.signals).Dir(); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

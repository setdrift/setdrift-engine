// tests that the profile lists AKS's coredns-custom, an EKS Corefile changed from EKS's default, an EKS Auto Mode NodeClass's Corefile and GKE's kube-dns stub domains only when they're set, and AKS's and GKE's only on their platform

package profile

import (
	"slices"
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that each cloud's DNS configuration is listed from what its ConfigMap holds, and the ConfigMaps as the cloud creates them list nothing
func TestBuildDNSFeatures(t *testing.T) {
	// the Corefile EKS's add-on writes, from the add-on's docs
	eksDefault := `
apiVersion: v1
kind: ConfigMap
metadata:
  name: coredns
  namespace: kube-system
  labels: {eks.amazonaws.com/component: coredns, k8s-app: kube-dns}
data:
  Corefile: |
    .:53 {
        errors
        health {
            lameduck 5s
          }
        ready
        kubernetes cluster.local in-addr.arpa ip6.arpa {
          pods insecure
          fallthrough in-addr.arpa ip6.arpa
        }
        prometheus :9153
        forward . /etc/resolv.conf
        cache 30
        loop
        reload
        loadbalance
    }
`
	// the same Corefile with a conditional forwarder, as the add-on's corefile value or a kubectl edit leaves it
	eksForwarder := `
apiVersion: v1
kind: ConfigMap
metadata:
  name: coredns
  namespace: kube-system
  labels: {eks.amazonaws.com/component: coredns, k8s-app: kube-dns}
data:
  Corefile: |
    .:53 {
        errors
        health
        ready
        kubernetes cluster.local in-addr.arpa ip6.arpa {
          pods insecure
          fallthrough in-addr.arpa ip6.arpa
        }
        prometheus :9153
        forward . /etc/resolv.conf
        cache 30
        loop
        reload
        loadbalance
    }
    shop.example.com:53 {
        errors
        cache 30
        forward . 10.0.0.2
        reload
    }
`
	// kubeadm's CoreDNS with the same forwarder, no EKS label, so its not EKS's Corefile
	kubeadmForwarder := `
apiVersion: v1
kind: ConfigMap
metadata: {name: coredns, namespace: kube-system}
data:
  Corefile: |
    shop.example.com:53 {
        forward . 10.0.0.2
    }
`
	for _, tc := range []struct {
		name string
		doc  string
		want []string // the components, as role, name and where it was found
		why  string   // the evidence the feature was listed from, "" to not check it
	}{
		{"AKS's coredns-custom, as AKS creates it", `
apiVersion: v1
kind: ConfigMap
metadata:
  name: coredns-custom
  namespace: kube-system
  labels: {app.kubernetes.io/managed-by: Eno, k8s-app: kube-dns}
`, nil, ""},
		{"a .server entry", `
apiVersion: v1
kind: ConfigMap
metadata:
  name: coredns-custom
  namespace: kube-system
  labels: {app.kubernetes.io/managed-by: Eno}
data:
  shop.server: |
    shop.example.com:53 {
        forward . 10.0.0.2
    }
`, []string{"dns aks-coredns-custom <- ConfigMap kube-system/coredns-custom"}, ""},
		{"an .override entry", `
apiVersion: v1
kind: ConfigMap
metadata:
  name: coredns-custom
  namespace: kube-system
  labels: {app.kubernetes.io/managed-by: Eno}
data:
  hosts.override: |
    hosts {
        10.0.0.1 db.shop.example.com
        fallthrough
    }
`, []string{"dns aks-coredns-custom <- ConfigMap kube-system/coredns-custom"}, ""},
		{"a blank entry, or one AKS doesn't import", `
apiVersion: v1
kind: ConfigMap
metadata:
  name: coredns-custom
  namespace: kube-system
  labels: {app.kubernetes.io/managed-by: Eno}
data: {shop.server: "  ", notes.txt: "shop.example.com"}
`, nil, ""},
		{"coredns-custom in another namespace", `
apiVersion: v1
kind: ConfigMap
metadata: {name: coredns-custom, namespace: shop}
data: {shop.server: "shop.example.com:53 {}"}
`, nil, ""},
		{"EKS's default Corefile", eksDefault, nil, ""},
		{"EKS's Corefile with a forwarder", eksForwarder, []string{"dns eks-coredns-corefile <- ConfigMap kube-system/coredns"}, "Corefile line 16 (shop.example.com:53) isn't in EKS's default"},
		{"kubeadm's Corefile with a forwarder", kubeadmForwarder, nil, ""},
		{"GKE's kube-dns ConfigMap, as GKE creates it", `
apiVersion: v1
kind: ConfigMap
metadata:
  name: kube-dns
  namespace: kube-system
  labels: {addonmanager.kubernetes.io/mode: EnsureExists}
`, nil, ""},
		{"stub domains, with the comments GKE's example has", `
apiVersion: v1
kind: ConfigMap
metadata:
  name: kube-dns
  namespace: kube-system
  labels: {addonmanager.kubernetes.io/mode: EnsureExists}
data:
  stubDomains: |
    {
      "shop.example.com": ["10.0.0.2"],
      "internal": [ # the metadata server
        "169.254.169.254"
      ]
    }
`, []string{"dns gke-kube-dns-stub-domains <- ConfigMap kube-system/kube-dns"}, ""},
		{"upstream name servers only", `
apiVersion: v1
kind: ConfigMap
metadata:
  name: kube-dns
  namespace: kube-system
  labels: {addonmanager.kubernetes.io/mode: EnsureExists}
data: {upstreamNameservers: '["10.0.0.3"]'}
`, []string{"dns gke-kube-dns-stub-domains <- ConfigMap kube-system/kube-dns"}, ""},
		{"an empty map and list", `
apiVersion: v1
kind: ConfigMap
metadata:
  name: kube-dns
  namespace: kube-system
  labels: {addonmanager.kubernetes.io/mode: EnsureExists}
data: {stubDomains: "{ }", upstreamNameservers: "[]"}
`, nil, ""},
		{"a comment-only entry", `
apiVersion: v1
kind: ConfigMap
metadata:
  name: coredns-custom
  namespace: kube-system
  labels: {app.kubernetes.io/managed-by: Eno}
data:
  shop.server: |
    # shop.example.com:53 {
    #     forward . 10.0.0.2
    # }
`, nil, ""},
		{"coredns-custom on kind, with no AKS label", `
apiVersion: v1
kind: ConfigMap
metadata: {name: coredns-custom, namespace: kube-system}
data: {shop.server: "shop.example.com:53 {}"}
`, nil, ""},
		{"coredns-custom on an older AKS, with the add-on manager's label", `
apiVersion: v1
kind: ConfigMap
metadata:
  name: coredns-custom
  namespace: kube-system
  labels: {addonmanager.kubernetes.io/mode: EnsureExists}
data: {shop.server: "shop.example.com:53 {}"}
`, []string{"dns aks-coredns-custom <- ConfigMap kube-system/coredns-custom"}, "coredns-custom key shop.server"},
		{"EKS's default Corefile with inline comments", strings.Replace(strings.Replace(eksDefault, "cache 30", "cache 30 # thirty seconds", 1), "loop", "loop  #  stops forwarding loops", 1), nil, ""},
		{"EKS's Corefile with cache taken out", strings.Replace(eksDefault, "        cache 30\n", "", 1), []string{"dns eks-coredns-corefile <- ConfigMap kube-system/coredns"}, "Corefile is missing EKS's default plugin cache"},
		{"EKS's Corefile with ready commented out", strings.Replace(eksDefault, "        ready\n", "        # ready\n", 1), []string{"dns eks-coredns-corefile <- ConfigMap kube-system/coredns"}, "Corefile is missing EKS's default plugin ready"},
		{"EKS's Corefile with an import", strings.Replace(eksDefault, "        loadbalance\n", "        loadbalance\n        import custom/*.override\n", 1), []string{"dns eks-coredns-corefile <- ConfigMap kube-system/coredns"}, "Corefile line 17 (import) isn't in EKS's default"},
		{"EKS's Corefile with cache changed", strings.Replace(eksDefault, "cache 30", "cache 60", 1), []string{"dns eks-coredns-corefile <- ConfigMap kube-system/coredns"}, "Corefile line 13 (cache) isn't in EKS's default"},
		{"comment-only stub domains", `
apiVersion: v1
kind: ConfigMap
metadata:
  name: kube-dns
  namespace: kube-system
  labels: {addonmanager.kubernetes.io/mode: EnsureExists}
data:
  stubDomains: |
    {
      # "shop.example.com": ["10.0.0.2"]
    }
  upstreamNameservers: |
    [ # none yet
    ]
`, nil, ""},
		{"kube-dns on kind, with no GKE label", `
apiVersion: v1
kind: ConfigMap
metadata: {name: kube-dns, namespace: kube-system}
data: {upstreamNameservers: '["10.0.0.3"]'}
`, nil, ""},
	} {
		// invoking Build, its defined in profile.go, and AddDNS with no platform known, so the cloud's labels decide, its defined in dns.go
		objs := objects(t, tc.doc)
		p := AddDNS(Build(objs), &snapshotv1alpha1.Cluster{}, CloudDNSConfigMaps(objs))
		var got []string
		// going over the components, each as role, name and where it was found
		for _, c := range p.Components {
			got = append(got, c.Role+" "+c.Name+" <- "+c.Workload)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: components %v, want %v", tc.name, got, tc.want)
		}
		// checking the evidence names what was found, a plugin or a line number and not the line itself
		if tc.why != "" && !slices.ContainsFunc(p.Evidence, func(e *snapshotv1alpha1.ProfileEvidence) bool { return e.Value == tc.why }) {
			t.Errorf("%s: evidence %v, want %q", tc.name, p.Evidence, tc.why)
		}
	}
}

// check that a known platform decides whether coredns-custom and kube-dns are the cloud's, with or without the cloud's labels, and only with no platform known do the labels decide
func TestAddDNSPlatform(t *testing.T) {
	// coredns-custom and kube-dns as AKS's and GKE's own examples write them, with no labels, as a delete and recreate or a kubectl replace leaves them
	bareCustom := `
apiVersion: v1
kind: ConfigMap
metadata: {name: coredns-custom, namespace: kube-system}
data: {shop.server: "shop.example.com:53 {\n    forward . 10.0.0.2\n}"}
`
	bareKubeDNS := `
apiVersion: v1
kind: ConfigMap
metadata: {name: kube-dns, namespace: kube-system}
data: {stubDomains: '{"shop.example.com": ["10.0.0.2"]}'}
`
	// the same two with the cloud's labels, a look-alike on another platform
	labeledCustom := strings.Replace(bareCustom, "namespace: kube-system}", "namespace: kube-system, labels: {app.kubernetes.io/managed-by: Eno}}", 1)
	labeledKubeDNS := strings.Replace(bareKubeDNS, "namespace: kube-system}", "namespace: kube-system, labels: {addonmanager.kubernetes.io/mode: EnsureExists}}", 1)
	const aks, gke = "dns aks-coredns-custom <- ConfigMap kube-system/coredns-custom", "dns gke-kube-dns-stub-domains <- ConfigMap kube-system/kube-dns"
	// sure takes a distribution and gives back a cluster classified as it with high confidence
	sure := func(d string) *snapshotv1alpha1.Cluster {
		return &snapshotv1alpha1.Cluster{Classification: &snapshotv1alpha1.Platform{Distribution: d, Confidence: "high"}}
	}
	for _, tc := range []struct {
		name    string
		cluster *snapshotv1alpha1.Cluster
		docs    []string
		want    []string
	}{
		{"AKS, with no labels", sure("aks"), []string{bareCustom, bareKubeDNS}, []string{aks}},
		{"AKS, with labels", sure("aks"), []string{labeledCustom, labeledKubeDNS}, []string{aks}},
		{"GKE, with no labels", sure("gke"), []string{bareCustom, bareKubeDNS}, []string{gke}},
		{"GKE, with labels", sure("gke"), []string{labeledCustom, labeledKubeDNS}, []string{gke}},
		{"kind, with labels", sure("kind"), []string{labeledCustom, labeledKubeDNS}, nil},
		{"EKS, with labels", sure("eks"), []string{labeledCustom, labeledKubeDNS}, nil},
		{"kubeadm, with labels", sure("kubeadm"), []string{labeledCustom, labeledKubeDNS}, nil},
		{"kubeadm, with no labels", sure("kubeadm"), []string{bareCustom, bareKubeDNS}, nil},
		{"AKS given as the cluster's platform", &snapshotv1alpha1.Cluster{Platform: "aks"}, []string{bareCustom}, []string{aks}},
		{"AKS with low confidence, so the labels decide", &snapshotv1alpha1.Cluster{Classification: &snapshotv1alpha1.Platform{Distribution: "aks", Confidence: "low"}}, []string{bareCustom, labeledKubeDNS}, []string{gke}},
		{"no platform, with no labels", &snapshotv1alpha1.Cluster{}, []string{bareCustom, bareKubeDNS}, nil},
		{"no platform, with labels", nil, []string{labeledCustom, labeledKubeDNS}, []string{aks, gke}},
	} {
		objs := objects(t, tc.docs...)
		// invoking Build, its defined in profile.go, and AddDNS, its defined in dns.go
		p := AddDNS(Build(objs), tc.cluster, CloudDNSConfigMaps(objs))
		var got []string
		// going over the components, each as role, name and where it was found
		for _, c := range p.Components {
			got = append(got, c.Role+" "+c.Name+" <- "+c.Workload)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: components %v, want %v", tc.name, got, tc.want)
		}
	}
}

// check that an EKS Auto Mode NodeClass naming a Corefile ConfigMap lists Auto Mode's CoreDNS customization, from the NodeClass, and one naming none, or a Karpenter EC2NodeClass, lists nothing
// the NodeClass and ConfigMap are the shape of the Auto Mode docs' example, https://docs.aws.amazon.com/eks/latest/userguide/auto-coredns.html
func TestBuildAutoModeCoreDNS(t *testing.T) {
	corefile := `
apiVersion: v1
kind: ConfigMap
metadata: {name: shop-coredns, namespace: kube-system}
data:
  Corefile: |
    .:53 {
        bind 10.100.0.10
        errors
        health localhost:8080
        kubernetes cluster.local in-addr.arpa ip6.arpa {
            kubeconfig /etc/kubernetes/coredns/kubeconfig
            pods insecure
            fallthrough in-addr.arpa ip6.arpa
        }
        forward . /etc/resolv.conf
        cache 30
        reload 5s 2s
    }
    shop.acme.example:53 {
        forward . 10.0.0.2
    }
`
	withRef := `
apiVersion: eks.amazonaws.com/v1
kind: NodeClass
metadata: {name: shop}
spec:
  role: shop-nodes
  subnetSelectorTerms: [{tags: {Name: shop-private}}]
  advancedNetworking:
    coredns:
      configMapRef: {name: shop-coredns}
`
	const want = "dns eks-auto-mode-coredns-custom <- eks.amazonaws.com/NodeClass shop"
	for _, tc := range []struct {
		name string
		docs []string
		want []string
	}{
		{"a NodeClass naming the ConfigMap", []string{corefile, withRef}, []string{want}},
		{"a NodeClass naming it before the ConfigMap is made", []string{withRef}, []string{want}},
		{"a NodeClass with no configMapRef", []string{corefile, strings.Replace(withRef, "      configMapRef: {name: shop-coredns}\n", "", 1)}, nil},
		{"a NodeClass with an empty name", []string{strings.Replace(withRef, "{name: shop-coredns}", `{name: ""}`, 1)}, nil},
		{"a Karpenter EC2NodeClass with the same field", []string{strings.NewReplacer("eks.amazonaws.com/v1", "karpenter.k8s.aws/v1", "kind: NodeClass", "kind: EC2NodeClass").Replace(withRef)}, nil},
	} {
		objs := objects(t, tc.docs...)
		// invoking Build, its defined in profile.go, and AddDNS on an EKS cluster, its defined in dns.go
		p := AddDNS(Build(objs), &snapshotv1alpha1.Cluster{Classification: &snapshotv1alpha1.Platform{Distribution: "eks", Confidence: "high"}}, CloudDNSConfigMaps(objs))
		var got []string
		// going over the DNS components, each as role, name and where it was found
		for _, c := range p.Components {
			if c.Role == "dns" {
				got = append(got, c.Role+" "+c.Name+" <- "+c.Workload)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: components %v, want %v", tc.name, got, tc.want)
		}
		// checking the evidence names the ConfigMap the NodeClass points at
		if tc.want != nil && !slices.ContainsFunc(p.Evidence, func(e *snapshotv1alpha1.ProfileEvidence) bool {
			return e.Value == "coredns configMapRef kube-system/shop-coredns" && e.Source == "eks.amazonaws.com/NodeClass shop"
		}) {
			t.Errorf("%s: evidence %v, want the configMapRef", tc.name, p.Evidence)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests that the profile lists AKS's coredns-custom, an EKS Corefile changed from EKS's default and GKE's kube-dns stub domains only when the ConfigMap holds them

package profile

import (
	"slices"
	"testing"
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
	}{
		{"AKS's coredns-custom, as AKS creates it", `
apiVersion: v1
kind: ConfigMap
metadata:
  name: coredns-custom
  namespace: kube-system
  labels: {app.kubernetes.io/managed-by: Eno, k8s-app: kube-dns}
`, nil},
		{"a .server entry", `
apiVersion: v1
kind: ConfigMap
metadata: {name: coredns-custom, namespace: kube-system}
data:
  shop.server: |
    shop.example.com:53 {
        forward . 10.0.0.2
    }
`, []string{"dns aks-coredns-custom <- ConfigMap kube-system/coredns-custom"}},
		{"an .override entry", `
apiVersion: v1
kind: ConfigMap
metadata: {name: coredns-custom, namespace: kube-system}
data:
  hosts.override: |
    hosts {
        10.0.0.1 db.shop.example.com
        fallthrough
    }
`, []string{"dns aks-coredns-custom <- ConfigMap kube-system/coredns-custom"}},
		{"a blank entry, or one AKS doesn't import", `
apiVersion: v1
kind: ConfigMap
metadata: {name: coredns-custom, namespace: kube-system}
data: {shop.server: "  ", notes.txt: "shop.example.com"}
`, nil},
		{"coredns-custom in another namespace", `
apiVersion: v1
kind: ConfigMap
metadata: {name: coredns-custom, namespace: shop}
data: {shop.server: "shop.example.com:53 {}"}
`, nil},
		{"EKS's default Corefile", eksDefault, nil},
		{"EKS's Corefile with a forwarder", eksForwarder, []string{"dns eks-coredns-corefile <- ConfigMap kube-system/coredns"}},
		{"kubeadm's Corefile with a forwarder", kubeadmForwarder, nil},
		{"GKE's kube-dns ConfigMap, as GKE creates it", `
apiVersion: v1
kind: ConfigMap
metadata:
  name: kube-dns
  namespace: kube-system
  labels: {addonmanager.kubernetes.io/mode: EnsureExists}
`, nil},
		{"stub domains, with the comments GKE's example has", `
apiVersion: v1
kind: ConfigMap
metadata: {name: kube-dns, namespace: kube-system}
data:
  stubDomains: |
    {
      "shop.example.com": ["10.0.0.2"],
      "internal": [ # the metadata server
        "169.254.169.254"
      ]
    }
`, []string{"dns gke-kube-dns-stub-domains <- ConfigMap kube-system/kube-dns"}},
		{"upstream name servers only", `
apiVersion: v1
kind: ConfigMap
metadata: {name: kube-dns, namespace: kube-system}
data: {upstreamNameservers: '["10.0.0.3"]'}
`, []string{"dns gke-kube-dns-stub-domains <- ConfigMap kube-system/kube-dns"}},
		{"an empty map and list", `
apiVersion: v1
kind: ConfigMap
metadata: {name: kube-dns, namespace: kube-system}
data: {stubDomains: "{ }", upstreamNameservers: "[]"}
`, nil},
	} {
		// invoking Build, its defined in profile.go
		p := Build(objects(t, tc.doc))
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

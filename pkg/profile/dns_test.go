// tests that the profile lists AKS's coredns-custom, an EKS Corefile changed from EKS's default and GKE's kube-dns stub domains only when the ConfigMap holds them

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
		// checking the evidence names what was found, a plugin or a line number and not the line itself
		if tc.why != "" && !slices.ContainsFunc(p.Evidence, func(e *snapshotv1alpha1.ProfileEvidence) bool { return e.Value == tc.why }) {
			t.Errorf("%s: evidence %v, want %q", tc.name, p.Evidence, tc.why)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

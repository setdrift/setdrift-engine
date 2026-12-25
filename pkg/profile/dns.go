// lists the cluster DNS configuration each cloud lets you add to its own, AKS's coredns-custom, an EKS Corefile changed from EKS's default and GKE's kube-dns stub domains, from the ConfigMaps that hold it

package profile

import (
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// the DNS features the profile lists from ConfigMaps, named as the feature table names them
var (
	aksCoreDNSCustom      = known{role: "dns", name: "aks-coredns-custom"}
	eksCoreDNSCorefile    = known{role: "dns", name: "eks-coredns-corefile"}
	gkeKubeDNSStubDomains = known{role: "dns", name: "gke-kube-dns-stub-domains"}
)

// aksCoreDNSCustomKey takes kube-system/coredns-custom's data and gives back its first key, in the order of their names, that AKS's CoreDNS imports and that holds something, or ""
// AKS creates coredns-custom empty and its Corefile imports custom/*.server as server blocks and custom/*.override into its default block, a key named otherwise is never read
// https://learn.microsoft.com/azure/aks/coredns-custom
func aksCoreDNSCustomKey(data map[string]string) string {
	keys := make([]string, 0, len(data))
	// collecting the keys, so theyre read in the order of their names and the same ConfigMap always names the same one
	for k := range data {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	// going through the keys
	for _, k := range keys {
		// checking if its a key AKS imports and it isnt blank
		if (strings.HasSuffix(k, ".server") || strings.HasSuffix(k, ".override")) && strings.TrimSpace(data[k]) != "" {
			return k
		}
	}
	return ""
}

// eksCoreDNSComponent is the label EKS puts on the CoreDNS objects it creates, coredns on kube-system/coredns, the managed add-on's and the self-managed one's alike
// https://aws.amazon.com/blogs/containers/recent-changes-to-the-coredns-add-on/
const eksCoreDNSComponent = "eks.amazonaws.com/component"

// eksDefaultCorefile are the lines of EKS's default Corefile, the ones every add-on version has written, each trimmed with its spaces made single
// health got lameduck 5s in v1.9.3-eksbuild.6 and v1.10.1-eksbuild.3, and Kubernetes' own default adds ttl 30 to the kubernetes block, so both shapes count as the default
// https://aws.amazon.com/blogs/containers/recent-changes-to-the-coredns-add-on/
// https://kubernetes.io/docs/tasks/administer-cluster/dns-custom-nameservers/
var eksDefaultCorefile = map[string]bool{
	".:53 {": true, "errors": true, "health": true, "health {": true, "lameduck 5s": true, "ready": true,
	"kubernetes cluster.local in-addr.arpa ip6.arpa {": true, "pods insecure": true, "fallthrough in-addr.arpa ip6.arpa": true, "ttl 30": true,
	"prometheus :9153": true, "forward . /etc/resolv.conf": true, "cache 30": true, "loop": true, "reload": true, "loadbalance": true, "}": true,
}

// eksCorefileChange takes EKS's CoreDNS ConfigMap and gives back the first line of its Corefile that EKS's default doesnt have, or ""
// the add-on's corefile configuration value and a kubectl edit kept with PRESERVE both end up in this ConfigMap, the configuration value itself is only in the EKS API
// a ConfigMap without EKS's label is another platform's CoreDNS, like kubeadm's or AKS's, whose Corefile isnt EKS's to compare
// https://docs.aws.amazon.com/eks/latest/userguide/managing-coredns.html
func eksCorefileChange(o *resource.Object, corefile string) string {
	// checking if EKS created the ConfigMap, if not its Corefile isnt compared with EKS's
	if o.GetLabels()[eksCoreDNSComponent] != "coredns" {
		return ""
	}
	// going through the Corefile's lines, leaving out blank lines and comments
	for _, line := range strings.Split(corefile, "\n") {
		line = strings.Join(strings.Fields(line), " ")
		// checking if its a line EKS's default doesnt have, if so the Corefile was changed
		if line != "" && !strings.HasPrefix(line, "#") && !eksDefaultCorefile[line] {
			return line
		}
	}
	return ""
}

// kubeDNSStubKey takes kube-system/kube-dns's data and gives back stubDomains or upstreamNameservers, whichever holds something first, or ""
// GKE creates the kube-dns ConfigMap empty, stubDomains is a JSON map of domains to name servers and upstreamNameservers a JSON list, and Cloud DNS in cluster scope reads them too
// GKE's own example writes comments in them, so theyre not parsed, an empty map or list counts as nothing
// https://cloud.google.com/kubernetes-engine/docs/concepts/kube-dns
// https://cloud.google.com/kubernetes-engine/docs/how-to/cloud-dns
func kubeDNSStubKey(data map[string]string) string {
	// going through the two keys kube-dns reads
	for _, k := range []string{"stubDomains", "upstreamNameservers"} {
		// checking if it holds more than an empty map or list
		if v := strings.Join(strings.Fields(data[k]), ""); v != "" && v != "{}" && v != "[]" {
			return k
		}
	}
	return ""
}

// dnsConfig takes a kube-system ConfigMap and lists the cloud's DNS feature it holds, if it holds one
func (b *builder) dnsConfig(o *resource.Object, data map[string]string, src string) {
	switch o.GetName() {
	case "coredns-custom":
		// invoking aksCoreDNSCustomKey for a key AKS's CoreDNS reads, its defined above
		if k := aksCoreDNSCustomKey(data); k != "" {
			// invoking addComponent to list it once, its defined in components.go
			b.addComponent(aksCoreDNSCustom, "", src)
			b.found("coredns-custom key "+k, src)
		}
	case "coredns":
		// invoking eksCorefileChange for a line EKS's default Corefile doesnt have, its defined above
		if line := eksCorefileChange(o, data["Corefile"]); line != "" {
			b.addComponent(eksCoreDNSCorefile, "", src)
			b.found("Corefile line "+line+" isn't in EKS's default", src)
		}
	case "kube-dns":
		// invoking kubeDNSStubKey for stub domains or upstream name servers, its defined above
		if k := kubeDNSStubKey(data); k != "" {
			b.addComponent(gkeKubeDNSStubDomains, "", src)
			b.found("kube-dns "+k, src)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

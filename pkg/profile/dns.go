// lists the cluster DNS configuration each cloud lets you add to its own, AKS's coredns-custom, an EKS Corefile changed from EKS's default, an EKS Auto Mode NodeClass's own Corefile and GKE's kube-dns stub domains, from the ConfigMaps and NodeClasses that hold it

package profile

import (
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the DNS features the profile lists from ConfigMaps, named as the feature table names them
var (
	aksCoreDNSCustom      = known{role: "dns", name: "aks-coredns-custom"}
	eksCoreDNSCorefile    = known{role: "dns", name: "eks-coredns-corefile"}
	eksAutoModeCoreDNS    = known{role: "dns", name: "eks-auto-mode-coredns-custom"}
	gkeKubeDNSStubDomains = known{role: "dns", name: "gke-kube-dns-stub-domains"}
)

// uncomment takes a Corefile or a kube-dns value and gives back each of its lines with the comment cut off, a # at the line's start or after a space starts one
// https://coredns.io/manual/configuration/
func uncomment(text string) []string {
	lines := strings.Split(text, "\n")
	// going through the lines, cutting each at its comment
	for i, line := range lines {
		// checking each # in the line, the first at the start or after a space starts the comment
		for j := 0; j < len(line); j++ {
			if line[j] == '#' && (j == 0 || line[j-1] == ' ' || line[j-1] == '\t') {
				line = line[:j]
				break
			}
		}
		lines[i] = line
	}
	return lines
}

// the labels that mark the ConfigMaps as the cloud's own, Eno's on AKS's coredns-custom, the add-on manager's on the older AKS one and on GKE's kube-dns
// theyre used only when the platform isnt known, a delete and recreate or a kubectl replace from AKS's or GKE's own examples leaves them off
const (
	managedByLabel = "app.kubernetes.io/managed-by"
	addonModeLabel = "addonmanager.kubernetes.io/mode"
)

// distribution takes the snapshot's cluster and gives back the distribution its classification is sure enough of to act on, or the Platform it was given, or Unknown
func distribution(c *snapshotv1alpha1.Cluster) platform.Distribution {
	// invoking FromProto and Is for a distribution with at least medium confidence, theyre defined in pkg/platform
	if cls := platform.FromProto(c.GetClassification()); cls.Distribution != platform.Unknown && cls.Is(cls.Distribution) {
		return cls.Distribution
	}
	return platform.Distribution(c.GetPlatform())
}

// cloudOwns takes a ConfigMap, the cluster's distribution, the cloud's distribution and whether the ConfigMap has the cloud's labels, and tells if its the cloud's feature
// a known distribution decides, so an AKS cluster's coredns-custom counts with or without labels and one on kind, EKS or kubeadm never does
// with no distribution known, like a directory of manifests with no nodes, the cloud's labels decide
func cloudOwns(have, cloud platform.Distribution, labeled bool) bool {
	// checking if the distribution is known, if so it decides
	if have != platform.Unknown {
		return have == cloud
	}
	return labeled
}

// aksCoreDNSCustomKey takes kube-system/coredns-custom and its data and gives back its first key, in the order of their names, that AKS's CoreDNS imports and that holds more than comments, or ""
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
		// checking if its a key AKS imports and it holds more than comments
		if (strings.HasSuffix(k, ".server") || strings.HasSuffix(k, ".override")) && strings.TrimSpace(strings.Join(uncomment(data[k]), "")) != "" {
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

// eksDefaultPlugins are the plugins of EKS's default server block, .:53, that every supported add-on version writes, one missing means the Corefile was changed
var eksDefaultPlugins = []string{"errors", "health", "ready", "kubernetes", "prometheus", "forward", "cache", "loop", "reload", "loadbalance"}

// eksCorefileChange takes EKS's CoreDNS ConfigMap and gives back what in its Corefile EKS's default doesnt have, a line by its number and first word or a default plugin thats missing, or ""
// it gives back the line's number and first word and not the line, a changed line can hold your hosts and name servers
// the add-on's corefile configuration value and a kubectl edit kept with PRESERVE both end up in this ConfigMap, the configuration value itself is only in the EKS API
// a ConfigMap without EKS's label is another platform's CoreDNS, like kubeadm's or AKS's, whose Corefile isnt EKS's to compare
// https://docs.aws.amazon.com/eks/latest/userguide/managing-coredns.html
func eksCorefileChange(o *resource.Object, corefile string) string {
	// checking if EKS created the ConfigMap and it has a Corefile, if not its not compared with EKS's
	if o.GetLabels()[eksCoreDNSComponent] != "coredns" || strings.TrimSpace(corefile) == "" {
		return ""
	}
	// the plugins found directly in the .:53 block, and how deep in braces each line is
	plugins := map[string]bool{}
	depth, inRoot := 0, false
	// going through the Corefile's lines with comments cut off, leaving out blank lines
	for i, line := range uncomment(corefile) {
		line = strings.Join(strings.Fields(line), " ")
		if line == "" {
			continue
		}
		// checking if its a line EKS's default doesnt have, if so the Corefile was changed
		if !eksDefaultCorefile[line] {
			return fmt.Sprintf("Corefile line %d (%s) isn't in EKS's default", i+1, strings.Fields(line)[0])
		}
		// keeping track of the block the line is in, the plugins of the .:53 block are checked below
		if depth == 0 && line == ".:53 {" {
			inRoot = true
		} else if depth == 1 && inRoot {
			plugins[strings.Fields(line)[0]] = true
		}
		depth += strings.Count(line, "{") - strings.Count(line, "}")
		if depth == 0 {
			inRoot = false
		}
	}
	// going through EKS's default plugins, one thats missing means it was taken out
	for _, p := range eksDefaultPlugins {
		if !plugins[p] {
			return "Corefile is missing EKS's default plugin " + p
		}
	}
	return ""
}

// kubeDNSStubKey takes kube-system/kube-dns and its data and gives back stubDomains or upstreamNameservers, whichever holds something first, or ""
// GKE creates the kube-dns ConfigMap empty, stubDomains is a JSON map of domains to name servers and upstreamNameservers a JSON list, and Cloud DNS in cluster scope reads them too
// GKE's own example writes comments in them, so theyre not parsed, an empty map or list once comments are cut off counts as nothing
// https://cloud.google.com/kubernetes-engine/docs/concepts/kube-dns
// https://cloud.google.com/kubernetes-engine/docs/how-to/cloud-dns
func kubeDNSStubKey(data map[string]string) string {
	// going through the two keys kube-dns reads
	for _, k := range []string{"stubDomains", "upstreamNameservers"} {
		// checking if it holds more than an empty map or list, with comments cut off
		if v := strings.Join(strings.Fields(strings.Join(uncomment(data[k]), " ")), ""); v != "" && v != "{}" && v != "[]" {
			return k
		}
	}
	return ""
}

// dnsConfig takes a kube-system ConfigMap and lists the EKS Corefile change it holds, if it holds one
// AKS's coredns-custom and GKE's kube-dns wait for AddDNS, which knows the platform
func (b *builder) dnsConfig(o *resource.Object, data map[string]string, src string) {
	// checking if its EKS's CoreDNS ConfigMap
	if o.GetName() != "coredns" {
		return
	}
	// invoking eksCorefileChange for what EKS's default Corefile doesnt have, its defined above
	if change := eksCorefileChange(o, data["Corefile"]); change != "" {
		// invoking addComponent to list it once, its defined in components.go
		b.addComponent(eksCoreDNSCorefile, "", src)
		b.found(change, src)
	}
}

// autoModeCoreDNS takes an EKS Auto Mode NodeClass and lists the Corefile its nodes run in place of Auto Mode's default, when it names a ConfigMap for one
// Auto Mode runs CoreDNS on each node with its own default Corefile and has no coredns ConfigMap, a NodeClass's spec.advancedNetworking.coredns.configMapRef.name names one of yours in kube-system
// its only EKS Auto Mode's group, so no platform needs knowing, and the ConfigMap is one you wrote, nothing of EKS's marks it
// https://docs.aws.amazon.com/eks/latest/userguide/auto-coredns.html
func (b *builder) autoModeCoreDNS(o *resource.Object, src string) {
	name, _, _ := unstructured.NestedString(o.Object, "spec", "advancedNetworking", "coredns", "configMapRef", "name")
	// checking if the NodeClass names a ConfigMap, if not its nodes run Auto Mode's default Corefile
	if name = strings.TrimSpace(name); name == "" {
		return
	}
	// invoking addComponent to list it once, its defined in components.go
	b.addComponent(eksAutoModeCoreDNS, "", src)
	b.found("coredns configMapRef kube-system/"+name, src)
}

// CloudDNSConfigMaps takes the objects as the redactor gave them and gives back a copy of kube-system's coredns-custom and kube-dns ConfigMaps, for AddDNS
// theyre copied so the stages between profile.Build and AddDNS cant change or drop them
func CloudDNSConfigMaps(objs []*resource.Object) []*resource.Object {
	var out []*resource.Object
	// going through the objects for the two ConfigMaps
	for _, o := range objs {
		gvk := o.GroupVersionKind()
		// checking if its kube-system's coredns-custom or kube-dns
		if gvk.Group == "" && gvk.Kind == "ConfigMap" && o.GetNamespace() == "kube-system" && (o.GetName() == "coredns-custom" || o.GetName() == "kube-dns") {
			out = append(out, resource.New(o.DeepCopy()))
		}
	}
	return out
}

// AddDNS takes a profile, the snapshot's cluster and the ConfigMaps CloudDNSConfigMaps gave and lists AKS's coredns-custom and GKE's kube-dns stub domains they hold
// on an AKS cluster coredns-custom counts with or without AKS's labels, on a GKE cluster kube-dns does with or without GKE's, on any other its not the cloud's
// it gives back the profile, a new one when p is nil
func AddDNS(p *snapshotv1alpha1.Profile, c *snapshotv1alpha1.Cluster, cms []*resource.Object) *snapshotv1alpha1.Profile {
	b := newBuilder(p)
	have := distribution(c)
	// going through the ConfigMaps
	for _, o := range cms {
		data, _, _ := unstructured.NestedStringMap(o.Object, "data")
		l, src := o.GetLabels(), o.Ref()
		// checking which ConfigMap it is
		switch o.GetName() {
		case "coredns-custom":
			// invoking cloudOwns and aksCoreDNSCustomKey for a key AKS's CoreDNS reads, theyre defined above
			if k := aksCoreDNSCustomKey(data); k != "" && cloudOwns(have, platform.AKS, l[managedByLabel] == "Eno" || l[addonModeLabel] != "") {
				// invoking addComponent to list it once, its defined in components.go
				b.addComponent(aksCoreDNSCustom, "", src)
				b.found("coredns-custom key "+k, src)
			}
		case "kube-dns":
			// invoking cloudOwns and kubeDNSStubKey for stub domains or upstream name servers, theyre defined above
			if k := kubeDNSStubKey(data); k != "" && cloudOwns(have, platform.GKE, l[addonModeLabel] != "") {
				b.addComponent(gkeKubeDNSStubDomains, "", src)
				b.found("kube-dns "+k, src)
			}
		}
	}
	b.sort()
	return b.p
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

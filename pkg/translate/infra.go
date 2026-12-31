// writes the target cluster's create command from the source cluster's shape, for RESTORE.md's first step
// SetDrift only writes the command, the user runs it with their own credentials

package translate

import (
	"errors"
	"fmt"
	"math"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/internal/shellmd"
	"setdrift.io/setdrift-engine/pkg/capability"
)

// Shape is what the source cluster was built as, read from its profile and nodes, what the target's create command starts from
type Shape struct {
	// PodCIDRs and ServiceCIDRs are the source's pod and Service ranges, pod ranges empty when pods took addresses from the node network (the AWS VPC CNI)
	PodCIDRs, ServiceCIDRs []string
	// NodeCIDRs are the smallest ranges holding the nodes' addresses, per zone
	NodeCIDRs []string
	// Nodes is how many nodes ran, Zones how many zones they ran in
	Nodes, Zones int
	// AvailabilityZones is how many of those zones are availability zones, not a fault domain's number like AKS's 0 on a node pool without zones
	AvailabilityZones int
	// Platforms are the node counts by OS and architecture, like windows/amd64, Marked by a mark label and the node's OS, as inventory.MarkLabels lists, MarkedRead tells if the snapshot read the marks
	Platforms, Marked map[string]int
	MarkedRead        bool
	// IngressesKnown tells if the capture read every Ingress the source ran, a capture of the whole cluster that listed Ingresses everywhere and left none out by its owner, false for any other and for a snapshot from before listed types or owned drops were recorded
	// the export may still not have written them all, so exportSource checks Ingresses against the objects it built
	IngressesKnown bool
	// LBCScheme is the AWS Load Balancer Controller's default scheme, as capability.LBCScheme reads it
	LBCScheme string
	// Ingresses are the snapshot's Ingresses, as namespace/name
	Ingresses []string
	// MilliCPU and MemoryBytes are the nodes' allocatable totals, Kubernetes quantities read into millicores and bytes
	MilliCPU, MemoryBytes int64
	// Arm tells if the nodes were arm64
	Arm bool
	// Components are the names of the components the source cluster's profile lists
	Components []string
	// ComponentsKnown tells if Components are all of what the source ran, a capture of the whole cluster that read kube-system, where the Load Balancer Controller runs
	ComponentsKnown bool
	// WorkloadIdentity are the workload identities the source cluster's profile lists, like IRSA
	WorkloadIdentity []string
	// ComponentVersions are the versions the source's components run at, by name, read from the snapshot's workloads, a component without exactly one isnt in it
	ComponentVersions map[string]string
	// Addons are the cloud add-ons the source's cloud inventory lists as on, AddonsRead tells if the export read them, export --cloud
	Addons     []string
	AddonsRead bool
	// PodIdentity are the EKS Pod Identity associations the snapshot's --cloud read, the role ARN by namespace/ServiceAccount, empty when its role couldn't be read
	PodIdentity map[string]string
	// StorageClasses are the StorageClasses the snapshot's profile records, their driver and parameters by name, empty when it records none
	StorageClasses map[string]capability.StorageClass
}

// minorVersion takes a Kubernetes version and gives back its major.minor, like 1.37 from v1.37.1-eks-91f89a9
func minorVersion(v string) string {
	parts := strings.SplitN(strings.TrimPrefix(v, "v"), ".", 3)
	// checking if theres a major and a minor, if not theres no version to give
	if len(parts) < 2 {
		return ""
	}
	return parts[0] + "." + parts[1]
}

// perNode gives back each node's size as whole vCPUs and GiB, rounded up from the allocatable totals to the size a machine is sold in
// allocatable is a little less than the machine, so rounding up finds it again, 1780m is a 2 vCPU machine, 3.0 GiB a 4 GiB one
func (s Shape) perNode() (vcpus, gib int) {
	// checking if the nodes werent read, if so theres no size to give
	if s.Nodes == 0 || s.MilliCPU == 0 || s.MemoryBytes == 0 {
		return 0, 0
	}
	vcpus = int(math.Ceil(float64(s.MilliCPU) / float64(s.Nodes) / 1000))
	g := float64(s.MemoryBytes) / float64(s.Nodes) / (1 << 30)
	gib = 1
	// doubling to the next size machines come in
	for float64(gib) < g {
		gib *= 2
	}
	return vcpus, gib
}

// minorDigits matches a major.minor version, digits only
var minorDigits = regexp.MustCompile(`^\d+\.\d+$`)

// nonEmpty takes a range and gives it back as a list, empty for none
func nonEmpty(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}

// firstPrefix takes a list of ranges and gives back the first as netip parses and writes it, an error when theres none or it isnt a range
func firstPrefix(cidrs []string) (string, error) {
	// checking if theres a range at all, if not thats an error
	if len(cidrs) == 0 {
		return "", errors.New("no range")
	}
	p, err := netip.ParsePrefix(cidrs[0])
	if err != nil {
		return "", err
	}
	return p.String(), nil
}

// dnsServiceIP takes a Service range and gives back the cluster DNS address AKS takes in it, the tenth address, as EKS's and kubeadm's DNS use
func dnsServiceIP(cidr string) string {
	p, err := netip.ParsePrefix(cidr)
	// checking if its a range, if not theres no address to give
	if err != nil {
		return ""
	}
	a := p.Addr()
	// stepping ten addresses on
	for range 10 {
		a = a.Next()
	}
	return a.String()
}

// createStep takes the result and the restore info and writes RESTORE.md's step that creates the target cluster, by the target's create command strategy
// it gives back false for a target with no strategy, which creates its cluster as its docs say
func createStep(b *strings.Builder, r *Result, ri RestoreInfo) bool {
	// invoking capMap and looking up the target's create command strategy, createCommands is in strategies.go and capMap in translate.go
	write := createCommands[r.capMap().For(r.To).Translate.CreateCommand]
	// checking if the target has no strategy, if so RESTORE.md gets no create step
	if write == nil {
		return false
	}
	write(b, r, ri)
	return true
}

// azAKSCreate takes the result and the restore info and writes the az aks create command, from the source cluster's shape
func azAKSCreate(b *strings.Builder, r *Result, ri RestoreInfo) {
	s := ri.Shape
	// invoking profileRegion for the target profile's region, or the placeholder, its defined in profile.go
	location := "--location " + profileRegion(r, "'<location>'")
	lines := []string{"az aks create --resource-group '<resource group>' --name '<new cluster>' " + location + " --tier standard"}
	// checking if the source's version is known, and only digits, if so the same minor version is asked for
	if v := minorVersion(ri.SourceVersion); minorDigits.MatchString(v) {
		lines = append(lines, "--kubernetes-version "+v)
	}
	count := max(s.Nodes, 1)
	size := "'<a VM size>'"
	// invoking perNode for each node's size, its defined above
	if vcpus, gib := s.perNode(); vcpus > 0 {
		size = fmt.Sprintf("'<a size with %d vCPUs and %d GiB>'", vcpus, gib)
	}
	lines = append(lines, fmt.Sprintf("--node-count %d --node-vm-size %s", count, size))
	// checking if the nodes ran in more than one zone, if so the new ones are spread over three
	if s.Zones > 1 {
		lines = append(lines, "--zones 1 2 3")
	}
	net := "--network-plugin azure --network-plugin-mode overlay"
	// checking if the target's variant has its own network flags, the profile's network mode, if so theyre used
	if r.Variant != nil && r.Variant.Network != "" {
		net = r.Variant.Network
	}
	pods, services := s.PodCIDRs, s.ServiceCIDRs
	// checking if the translation planned the ranges, keep, assign or the profile's own, if so the plan's are written, an empty one left for AKS to assign, its in ranges.go
	if r.Ranges != nil {
		pods, services = nonEmpty(r.Ranges.Pods), nonEmpty(r.Ranges.Services)
	}
	// checking if the pods had their own range, if so its kept, written as parsed so only a valid range from the cluster reaches the command
	if p, err := firstPrefix(pods); err == nil {
		net += " --pod-cidr " + p
	}
	// checking if the Service range is known, if so its kept, with DNS at the same address, so every Service address the workloads name stays the same
	if p, err := firstPrefix(services); err == nil {
		net += " --service-cidr " + p + " --dns-service-ip " + dnsServiceIP(p)
	}
	lines = append(lines, net)
	// checking if the source enforced its NetworkPolicies, or Cilium's own kinds are required, if so the new cluster enforces them, with Cilium
	if r.NetworkPolicyEngine != "" || r.needsCilium() {
		lines = append(lines, "--network-dataplane cilium --network-policy cilium")
	}
	// checking if identities are kept on their cloud, if so the new cluster needs an OIDC issuer for them to trust
	if len(r.Identities) > 0 {
		lines = append(lines, "--enable-oidc-issuer --enable-workload-identity")
	}
	// checking if the equivalent of Karpenter's AWS install was chosen, if so the new cluster provisions its own nodes
	if r.NodeProvisioner == Equivalent {
		lines = append(lines, "--node-provisioning-mode Auto")
	}
	// saying what the command keeps from the source
	b.WriteString("Written from the source cluster's shape: the same Kubernetes minor version, as many nodes of the same size, the same Service range and DNS address")
	// checking if policies are enforced, if so that is said too
	if r.NetworkPolicyEngine != "" || r.needsCilium() {
		b.WriteString(", network policy enforced as the source did")
	}
	// checking if identities are kept, if so the issuer is said too
	if len(r.Identities) > 0 {
		b.WriteString(", and the OIDC issuer the kept identities trust")
	}
	// checking if node auto-provisioning is turned on, if so that is said too
	if r.NodeProvisioner == Equivalent {
		b.WriteString(", with node auto-provisioning in place of Karpenter's AWS install")
	}
	b.WriteString(". Fill in the names and the VM size, and change what you want different. SetDrift creates no resources; the command is yours to run.\n\n")
	// invoking shellmd.Block for the command, its lines one command, its defined in internal/shellmd
	b.WriteString(shellmd.Block("sh", []string{strings.Join(lines, " \\\n  ")}))
	// checking if each node's size is known, if so the command that lists Azure's sizes of it follows
	if vcpus, gib := s.perNode(); vcpus > 0 {
		arch := ""
		// checking if the nodes were arm64, if so the user is told to choose an Arm size
		if s.Arm {
			arch = " The nodes were arm64, so choose an Arm size, a name with a p after the number, like Standard_D2ps_v6."
		}
		fmt.Fprintf(b, "Each node had about %d vCPUs and %d GiB. These sizes have that:%s\n\n```sh\naz vm list-sizes %s --query \"[?numberOfCores==\\`%d\\` && memoryInMB==\\`%d\\`].name\" -o tsv\n```\n\n", vcpus, gib, arch, location, vcpus, gib*1024)
	}
	fmt.Fprintf(b, "If AKS doesn't offer the version yet, take the newest it does (`az aks get-versions %s`). Then get its context, the `DST` the steps below use.\n\n", location)
	b.WriteString("```sh\naz aks get-credentials --resource-group '<resource group>' --name '<new cluster>' --context '<new cluster>'\nDST='<new cluster>'\n```\n\n")
}

// needsCilium tells if a policy kind kept and not accepted unenforced is one of Cilium's own, like CiliumNetworkPolicy, that AKS's Cilium enforces
// only cilium.io kinds count, AKS's newest Cilium is v1.19 and ClusterNetworkPolicy needs v1.20, so turning it on wouldnt enforce one
func (r *Result) needsCilium() bool {
	return slices.ContainsFunc(r.PolicyKinds, func(k PolicyKindUse) bool {
		return k.Choice == Require && slices.Contains(k.EnforcedBy, "Cilium") && strings.HasSuffix(k.Key, ".cilium.io")
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

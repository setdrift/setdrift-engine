// tests how RESTORE.md sizes and creates the new cluster from the source's shape

package translate

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that each node's size rounds up from allocatable to the machine it came from, DNS takes the range's tenth address, and the version is cut to its minor
func TestShape(t *testing.T) {
	// four c7i-flex.large nodes, 2 vCPUs and 4 GiB each, 7120m and 12.1Gi allocatable in all
	s := Shape{Nodes: 4, MilliCPU: 7120, MemoryBytes: 13_000_000_000}
	// invoking perNode and checking if it rounds up to 2 vCPUs and 4 GiB, its defined in infra.go
	if v, g := s.perNode(); v != 2 || g != 4 {
		t.Errorf("perNode: got %d vCPUs %d GiB, want 2 and 4", v, g)
	}
	// checking if a shape with no nodes read gives zero
	if v, g := (Shape{}).perNode(); v != 0 || g != 0 {
		t.Errorf("no nodes read: got %d %d, want 0 0", v, g)
	}
	// invoking dnsServiceIP and checking if it gives the range's tenth address, its defined in infra.go
	if ip := dnsServiceIP("172.20.0.0/16"); ip != "172.20.0.10" {
		t.Errorf("dnsServiceIP: got %s", ip)
	}
	// invoking minorVersion and checking if it cuts the version to major and minor, its defined in infra.go
	if v := minorVersion("v1.37.1-eks-91f89a9"); v != "1.37" {
		t.Errorf("minorVersion: got %s", v)
	}
}

// check that the AKS create command keeps the source's version, size, ranges, enforcement and the issuer for kept identities, and other targets get no command yet
func TestCreateStep(t *testing.T) {
	// an EKS result with the VPC CNI enforcing policies and one kept identity
	r := &Result{From: platform.EKS, To: platform.AKS, NetworkPolicyEngine: "the EKS VPC CNI", Identities: []Identity{{Namespace: "shop", ServiceAccount: "reports"}}}
	ri := RestoreInfo{SourceVersion: "v1.37.1-eks-91f89a9", Shape: Shape{Nodes: 4, Zones: 2, MilliCPU: 7120, MemoryBytes: 13_000_000_000, ServiceCIDRs: []string{"172.20.0.0/16"}}}
	var b strings.Builder
	// invoking createStep and checking if it wrote a step for AKS, its defined in infra.go
	if !createStep(&b, r, ri) {
		t.Fatal("want a step for AKS")
	}
	// checking that each setting is in the command
	for _, want := range []string{"--kubernetes-version 1.37", "--node-count 4 --node-vm-size '<a size with 2 vCPUs and 4 GiB>'", "--zones 1 2 3",
		"--service-cidr 172.20.0.0/16 --dns-service-ip 172.20.0.10", "--network-policy cilium", "--enable-oidc-issuer --enable-workload-identity", "memoryInMB==\\`4096\\`"} {
		// checking if this setting is missing
		if !strings.Contains(b.String(), want) {
			t.Errorf("lacks %q:\n%s", want, b.String())
		}
	}
	// checking if a pod range was given, the VPC CNI has none of its own
	if strings.Contains(b.String(), "--pod-cidr") {
		t.Error("the VPC CNI's pods have no range of their own, want no --pod-cidr")
	}
	// switching the target to GKE
	r.To = platform.GKE
	// checking if GKE got a step
	if createStep(&b, r, ri) {
		t.Error("GKE: want no step yet")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

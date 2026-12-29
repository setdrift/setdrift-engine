// tests the infrastructure side of a comparison, each side's cloud account, how two cluster profiles differ and values bound to a region

package diff

import (
	"reflect"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that a GCP project and an Azure subscription are each side's account, worded by their cloud, like the AWS account
func TestProfileAccount(t *testing.T) {
	// checking the account of each cloud
	for _, tc := range []struct {
		provider, account, kind string
	}{
		{"gcp", "acme-prod", "project"},
		{"azure", "00000000-0000-0000-0000-000000000000", "subscription"},
		{"aws", "111122223333", "account"},
	} {
		s := &snapshotv1alpha1.Snapshot{Inventory: &snapshotv1alpha1.Inventory{Profile: &snapshotv1alpha1.Profile{
			Cloud: &snapshotv1alpha1.ProfileCloud{Provider: tc.provider, Account: tc.account, Region: "west"}}}}
		sd := side(s)
		// checking if the account, its wording and the region came from the profile
		if sd.Account != tc.account || sd.AccountKind != tc.kind || sd.Region != "west" {
			t.Errorf("%s: got %q %q %q, want %q %q west", tc.provider, sd.AccountKind, sd.Account, sd.Region, tc.kind, tc.account)
		}
	}
}

// check that two profiles list only the properties that differ, components by role, and none when a side has no profile
func TestCompareProfiles(t *testing.T) {
	eks := &snapshotv1alpha1.Profile{
		Cloud:      &snapshotv1alpha1.ProfileCloud{Provider: "aws", Region: "us-east-2"},
		Network:    &snapshotv1alpha1.ProfileNetwork{Cni: "aws-vpc-cni", ServiceCidrs: []string{"172.20.0.0/16"}},
		Dns:        &snapshotv1alpha1.ProfileDns{ClusterDomain: "cluster.local"},
		Components: []*snapshotv1alpha1.ProfileComponent{{Role: "dns", Name: "coredns"}, {Role: "cni", Name: "aws-vpc-cni"}},
	}
	aks := &snapshotv1alpha1.Profile{
		Cloud:      &snapshotv1alpha1.ProfileCloud{Provider: "azure", Region: "eastus"},
		Network:    &snapshotv1alpha1.ProfileNetwork{Cni: "cilium", PodCidrs: []string{"10.244.0.0/16"}, ServiceCidrs: []string{"10.0.0.0/16"}},
		Dns:        &snapshotv1alpha1.ProfileDns{ClusterDomain: "cluster.local"},
		Components: []*snapshotv1alpha1.ProfileComponent{{Role: "cni", Name: "cilium"}, {Role: "dns", Name: "coredns"}},
	}
	want := []NodeChange{
		{What: "cloud", A: "aws", B: "azure"},
		{What: "region", A: "us-east-2", B: "eastus"},
		{What: "network plugin", A: "aws-vpc-cni", B: "cilium"},
		{What: "pod ranges", A: "-", B: "10.244.0.0/16"},
		{What: "service ranges", A: "172.20.0.0/16", B: "10.0.0.0/16"},
		{What: "components", A: "cni: aws-vpc-cni, dns: coredns", B: "cni: cilium, dns: coredns"},
	}
	// checking if only the differing properties are listed
	if got := compareProfiles(nil, eks, aks, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	// checking if the same profile twice lists none
	if got := compareProfiles(nil, eks, eks, nil); got != nil {
		t.Errorf("the same profile: got %+v, want nothing", got)
	}
	// checking if a side without a profile lists none
	if got := compareProfiles(nil, eks, nil, nil); got != nil {
		t.Errorf("a side without a profile: got %+v, want nothing", got)
	}
}

// check that ingress and gateway classes, the default ingress class, CSI drivers and workload identity are compared by name, shown in the profile and not counted
func TestCompareProfileClasses(t *testing.T) {
	eks := &snapshotv1alpha1.Profile{
		Cloud:            &snapshotv1alpha1.ProfileCloud{Provider: "aws"},
		IngressClasses:   []*snapshotv1alpha1.ProfileClass{{Name: "nginx", Controller: "k8s.io/ingress-nginx"}, {Name: "alb", Controller: "ingress.k8s.aws/alb", Default: true}},
		GatewayClasses:   []*snapshotv1alpha1.ProfileClass{{Name: "amazon-vpc-lattice", Controller: "application-networking.k8s.aws/gateway-api-controller"}},
		CsiDrivers:       []string{"efs.csi.aws.com", "ebs.csi.aws.com"},
		WorkloadIdentity: []string{"IRSA"},
	}
	aks := &snapshotv1alpha1.Profile{
		Cloud:            &snapshotv1alpha1.ProfileCloud{Provider: "azure"},
		IngressClasses:   []*snapshotv1alpha1.ProfileClass{{Name: "nginx", Controller: "k8s.io/ingress-nginx", Default: true}},
		CsiDrivers:       []string{"disk.csi.azure.com", "file.csi.azure.com"},
		WorkloadIdentity: []string{"Azure Workload Identity"},
	}
	want := []NodeChange{
		{What: "cloud", A: "aws", B: "azure"},
		{What: "ingress classes", A: "alb, nginx", B: "nginx"},
		{What: "default ingress class", A: "alb", B: "nginx"},
		{What: "gateway classes", A: "amazon-vpc-lattice", B: "-"},
		{What: "CSI drivers", A: "ebs.csi.aws.com, efs.csi.aws.com", B: "disk.csi.azure.com, file.csi.azure.com"},
		{What: "workload identity", A: "IRSA", B: "Azure Workload Identity"},
	}
	// checking if each field that differs is listed by name
	if got := compareProfiles(nil, eks, aks, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	// checking if a class added on one cluster and the default moved are listed, with the rest the same
	later := &snapshotv1alpha1.Profile{
		Cloud:            eks.Cloud,
		IngressClasses:   []*snapshotv1alpha1.ProfileClass{{Name: "alb", Controller: "ingress.k8s.aws/alb"}, {Name: "nginx", Controller: "k8s.io/ingress-nginx", Default: true}, {Name: "traefik", Controller: "traefik.io/ingress-controller"}},
		GatewayClasses:   eks.GatewayClasses,
		CsiDrivers:       []string{"ebs.csi.aws.com", "efs.csi.aws.com"},
		WorkloadIdentity: eks.WorkloadIdentity,
	}
	want = []NodeChange{
		{What: "ingress classes", A: "alb, nginx", B: "alb, nginx, traefik"},
		{What: "default ingress class", A: "alb", B: "nginx"},
	}
	// checking if only the ingress classes and their default are listed, the drivers in another order being the same
	if got := compareProfiles(nil, eks, later, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("one cluster later: got %+v\nwant %+v", got, want)
	}
	// checking if comparing leaves the profile's own lists in their order
	if eks.CsiDrivers[0] != "efs.csi.aws.com" {
		t.Errorf("the CSI drivers were reordered: %v", eks.CsiDrivers)
	}
}

// check that a snapshot from before classes, drivers and identities were read adds nothing about them to the profile
func TestCompareProfileClassesOldSnapshot(t *testing.T) {
	old := &snapshotv1alpha1.Profile{Cloud: &snapshotv1alpha1.ProfileCloud{Provider: "aws"}}
	current := &snapshotv1alpha1.Profile{
		Cloud:            &snapshotv1alpha1.ProfileCloud{Provider: "aws"},
		IngressClasses:   []*snapshotv1alpha1.ProfileClass{{Name: "alb", Default: true}},
		CsiDrivers:       []string{"ebs.csi.aws.com"},
		WorkloadIdentity: []string{"IRSA"},
	}
	// checking if an old snapshot against a current one lists nothing, either way round
	if got := compareProfiles(nil, old, current, nil); got != nil {
		t.Errorf("old then current: got %+v, want nothing", got)
	}
	if got := compareProfiles(nil, current, old, nil); got != nil {
		t.Errorf("current then old: got %+v, want nothing", got)
	}
	// checking if two old snapshots list nothing
	if got := compareProfiles(nil, old, old, nil); got != nil {
		t.Errorf("two old snapshots: got %+v, want nothing", got)
	}
}

// check that in a comparison across clouds the classes, drivers and identities show in the profile and dont count as differences
func TestProfileClassesAcrossClouds(t *testing.T) {
	a, b := cloudSnap("eks", "aws", "", "us-east-2"), cloudSnap("aks", "azure", "", "eastus")
	a.Inventory.Profile.CsiDrivers = []string{"ebs.csi.aws.com"}
	a.Inventory.Profile.WorkloadIdentity = []string{"IRSA"}
	b.Inventory.Profile.CsiDrivers = []string{"disk.csi.azure.com"}
	b.Inventory.Profile.WorkloadIdentity = []string{"Azure Workload Identity"}
	r := mustCompare(t, a, b, Options{})
	var what []string
	// collecting the properties the profile lists
	for _, p := range r.Profile {
		what = append(what, p.What)
	}
	// checking if the drivers and identities are in the profile and the comparison still matches
	if !reflect.DeepEqual(what, []string{"cloud", "region", "CSI drivers", "workload identity"}) || !r.Same() {
		t.Errorf("got profile %v, same %v, want the drivers and identities shown and not counted", what, r.Same())
	}
}

// check that values bound to each cluster's own region, like subnet IDs, differ by design between clusters in two regions, and count within one region
func TestRegionBound(t *testing.T) {
	// cm builds a ConfigMap holding the given subnet ID
	cm := func(subnet string) *snapshotv1alpha1.Resource {
		return res("v1", "ConfigMap", "shop", "net", `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"net","namespace":"shop"},"data":{"SUBNETS":"`+subnet+`"}}`, unmanaged, "")
	}
	east, west := cm("subnet-0a1b2c3d4e5f6a7b8"), cm("subnet-0b2c3d4e5f6a7b8c9")
	r := mustCompare(t, snap("east", "", "us-east-2", east), snap("west", "", "us-west-2", west), Options{})
	// checking if across two regions the subnets differ by design, with a reason
	if len(r.Changed) != 1 || !r.Changed[0].EnvOnly() || len(r.Changed[0].Reasons) == 0 {
		t.Errorf("two regions: got %+v, want one difference by design", r.Changed)
	}
	r = mustCompare(t, snap("a", "", "us-east-2", east), snap("b", "", "us-east-2", west), Options{})
	// checking if within one region the subnets are a real difference
	if len(r.Changed) != 1 || r.Changed[0].EnvOnly() {
		t.Errorf("one region: got %+v, want a real difference", r.Changed)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

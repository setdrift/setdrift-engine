// tests the cluster profile README and profile.json, what each shows and that a platform default stays out of profile.json

package kustomize

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/profile"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that a value the cluster didnt give shows its platform's default labelled as not read, a found one shows as is, and profile.json holds only what was found
func TestProfileReadmeDefaults(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{
		Cluster: &snapshotv1alpha1.Cluster{Name: "prod", Classification: &snapshotv1alpha1.Platform{Distribution: "eks", Confidence: "high"}},
		Inventory: &snapshotv1alpha1.Inventory{Profile: &snapshotv1alpha1.Profile{
			Network: &snapshotv1alpha1.ProfileNetwork{
				VpcId: "vpc-0abc", VpcCidrs: []string{"10.0.0.0/16"},
				Subnets: []*snapshotv1alpha1.ProfileSubnet{
					{Id: "subnet-0a", Cidr: "10.0.0.0/19", Zone: "us-east-1a", Use: "nodes", AvailableIps: 8000},
					{Id: "subnet-0b", Use: "nodes"},
				},
			},
			Dns:      &snapshotv1alpha1.ProfileDns{ClusterDomain: "cluster.local"},
			Evidence: []*snapshotv1alpha1.ProfileEvidence{{Value: "VPC vpc-0abc", Source: "the EKS API (DescribeCluster)"}},
		}},
	}
	readme := profileReadme(s)
	// checking the README has each row, the default labelled as not read
	for _, want := range []string{
		"| Service network | not found (the EKS default is 10.100.0.0/16 or 172.20.0.0/16, whichever does not overlap the VPC; not read from this cluster) |",
		"| Cluster domain | cluster.local |",
		"| VPC ranges | 10.0.0.0/16 |",
		"| subnet-0a | 10.0.0.0/19 | us-east-1a | nodes | 8000 |",
		"| subnet-0b | - | - | nodes | - |",
		"export\n`--cloud` reads it from EC2",
		"| VPC vpc-0abc | the EKS API (DescribeCluster) |",
		"| Platform | EKS (high confidence) |",
	} {
		// checking if the row is missing from the README
		if !strings.Contains(readme, want) {
			t.Errorf("README lacks %q:\n%s", want, readme)
		}
	}
	j, err := profileJSON(s.Inventory.Profile)
	if err != nil {
		t.Fatal(err)
	}
	// checking if profile.json holds the platform default, if so a value that wasnt read got in
	if strings.Contains(string(j), "10.100.0.0") || strings.Contains(string(j), "default") {
		t.Errorf("a platform default reached profile.json:\n%s", j)
	}
	// checking if a second run gives different bytes, if so profile.json isnt stable
	if again, _ := profileJSON(s.Inventory.Profile); string(again) != string(j) {
		t.Error("profile.json differs between two runs")
	}

	// lowering the platform's confidence, its defaults should then be left out
	s.Cluster.Classification.Confidence = "low"
	// checking if the README still shows the eks default
	if readme := profileReadme(s); strings.Contains(readme, "EKS default") {
		t.Error("a low-confidence platform's defaults are shown")
	}
}

// check that the Cloud and Platform rows show display names, Azure and AKS rather than the ids azure and aks, and an id with no display name as it is
func TestProfileReadmeDisplayNames(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{
		Cluster: &snapshotv1alpha1.Cluster{Name: "prod", Classification: &snapshotv1alpha1.Platform{Distribution: "aks", Managed: "managed", Confidence: "high"}},
		Inventory: &snapshotv1alpha1.Inventory{Profile: &snapshotv1alpha1.Profile{
			Cloud: &snapshotv1alpha1.ProfileCloud{Provider: "azure", Region: "eastus"},
		}},
	}
	readme := profileReadme(s)
	for _, want := range []string{"| Cloud | Azure |", "| Platform | AKS, managed (high confidence) |"} {
		// checking if the row is missing from the README
		if !strings.Contains(readme, want) {
			t.Errorf("README lacks %q:\n%s", want, readme)
		}
	}
	// a cloud and a distribution SetDrift has no display name for
	s.Cluster.Classification.Distribution = "acme"
	s.Inventory.Profile.Cloud.Provider = "shop-cloud"
	readme = profileReadme(s)
	for _, want := range []string{"| Cloud | shop-cloud |", "| Platform | acme, managed (high confidence) |"} {
		// checking if the id isnt shown as it is
		if !strings.Contains(readme, want) {
			t.Errorf("README lacks %q:\n%s", want, readme)
		}
	}
}

// check that the Compute section lists each node pool with its taints, labels and pod ranges, a dash for what a pool has none of
func TestProfileReadmeNodePools(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{
		Cluster: &snapshotv1alpha1.Cluster{Name: "prod"},
		Inventory: &snapshotv1alpha1.Inventory{
			Nodes: &snapshotv1alpha1.NodeSummary{Count: 3, Pools: map[string]int32{"default-pool": 2, "gpu-pool": 1}},
			Profile: &snapshotv1alpha1.Profile{NodePools: []*snapshotv1alpha1.ProfileNodePool{
				{Name: "default-pool", PodCidrs: []string{"10.4.0.0/23"}},
				{Name: "gpu-pool", Taints: []string{"dedicated=ml:NoExecute", "nvidia.com/gpu=present:NoSchedule"}, Labels: []string{"shop.acme.io/team=ml", "workload=gpu"}},
			}},
		},
	}
	readme := profileReadme(s)
	for _, want := range []string{
		"| Pool | Taints | Labels | Pod ranges |",
		"| default-pool | - | - | 10.4.0.0/23 |",
		"| gpu-pool | dedicated=ml:NoExecute, nvidia.com/gpu=present:NoSchedule | shop.acme.io/team=ml, workload=gpu | - |",
	} {
		// checking if the row is missing from the README
		if !strings.Contains(readme, want) {
			t.Errorf("README lacks %q:\n%s", want, readme)
		}
	}
}

// check that a pod range holding a pipe, as a hostile profile could, stays in its own cell of the pool row
func TestProfileReadmePoolPodRangeEscaped(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{
		Cluster: &snapshotv1alpha1.Cluster{Name: "prod"},
		Inventory: &snapshotv1alpha1.Inventory{
			Nodes:   &snapshotv1alpha1.NodeSummary{Count: 1, Pools: map[string]int32{"default-pool": 1}},
			Profile: &snapshotv1alpha1.Profile{NodePools: []*snapshotv1alpha1.ProfileNodePool{{Name: "default-pool", PodCidrs: []string{"10.4.0.0/23 | x", "10.8.0.0/23"}}}},
		},
	}
	readme := profileReadme(s)
	// checking if the row is there with its pipe escaped
	if want := "| default-pool | - | - | 10.4.0.0/23 \\| x, 10.8.0.0/23 |"; !strings.Contains(readme, want) {
		t.Errorf("README lacks %q:\n%s", want, readme)
	}
}

// check that a node's secret-looking labels and taints, by value or by key, dont reach the README through the profile
func TestProfileReadmePoolSecretLooking(t *testing.T) {
	token := "ghp_" + "0123456789abcdefghijklmnopqrstuvwxyz"
	random := "Zq8xT2vLm9Rk4Wc7Np3Hb6Yd"
	aws := "AKIAIOSFODNN7EXAMPLE"
	n := unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "n", "labels": map[string]any{"cloud.google.com/gke-nodepool": "shop", "workload": "web", "shop.acme.io/token": token, "api-key": random, aws: "true"}},
		"spec":     map[string]any{"taints": []any{map[string]any{"key": "shop.acme.io/token", "value": token, "effect": "NoSchedule"}, map[string]any{"key": aws, "effect": "NoExecute"}}},
	}}
	s := &snapshotv1alpha1.Snapshot{
		Cluster:   &snapshotv1alpha1.Cluster{Name: "prod"},
		Inventory: &snapshotv1alpha1.Inventory{Nodes: &snapshotv1alpha1.NodeSummary{Count: 1}, Profile: profile.AddNodes(nil, []unstructured.Unstructured{n})},
	}
	readme := profileReadme(s)
	// checking if the ordinary label is there and none of the secret-looking ones
	if !strings.Contains(readme, "| shop | - | workload=web |") {
		t.Errorf("README lacks the shop pool:\n%s", readme)
	}
	for _, bad := range []string{token, random, aws} {
		if strings.Contains(readme, bad) {
			t.Errorf("README holds a secret-looking value:\n%s", readme)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

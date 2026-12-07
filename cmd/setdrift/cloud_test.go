// tests that --cloud finds the cluster in its cloud from the flags, the kubeconfig context or the nodes, and says which flags it needs when it cant

package main

import (
	"context"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// ids gives back a nodes func for the provider ids given, for gkeCluster and aksCluster
func ids(v ...string) func() []string { return func() []string { return v } }

// check that a GKE cluster is read from gcloud's context name, the nodes and the flags, flags first
func TestGKECluster(t *testing.T) {
	for _, c := range []struct {
		name    string
		t       clusterTarget
		context string
		nodes   []string
		want    cloudCluster
		err     string
	}{
		{name: "gcloud's context", context: "gke_acme-prod_us-central1_prod",
			want: cloudCluster{name: "prod", location: "us-central1", project: "acme-prod"}},
		{name: "flags win over the context", t: clusterTarget{cloudCluster: "shop", cloudLocation: "us-east1-b"}, context: "gke_acme-prod_us-central1_prod",
			want: cloudCluster{name: "shop", location: "us-east1-b", project: "acme-prod"}},
		{name: "a renamed context, the project from the nodes", t: clusterTarget{cloudCluster: "prod", cloudLocation: "us-central1"}, context: "prod",
			nodes: []string{"gce://example-project/us-central1-a/gke-prod-pool-1"},
			want:  cloudCluster{name: "prod", location: "us-central1", project: "example-project"}},
		{name: "a renamed context, nothing else", context: "prod", nodes: []string{"gce://example-project/us-central1-a/gke-prod-pool-1"},
			err: "pass --cloud-cluster and --cloud-location"},
		{name: "a resource group on GKE", t: clusterTarget{cloudResourceGroup: "acme"}, context: "gke_acme-prod_us-central1_prod",
			err: "--cloud-resource-group is for AKS"},
	} {
		got, err := c.t.gkeCluster(c.context, "", ids(c.nodes...))
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: got %v, want an error with %q", c.name, err, c.err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s: got %+v, %v, want %+v", c.name, got, err, c.want)
		}
	}
}

// check that an AKS cluster is read from the nodes' subscription and MC_ resource group, with the context name or a flag deciding an ambiguous split
func TestAKSCluster(t *testing.T) {
	const sub = "00000000-0000-0000-0000-000000000000"
	node := func(group string) string {
		return "azure:///subscriptions/" + sub + "/resourceGroups/" + group + "/providers/Microsoft.Compute/virtualMachineScaleSets/aks-pool-1/virtualMachines/0"
	}
	for _, c := range []struct {
		name    string
		t       clusterTarget
		context string
		nodes   []string
		want    cloudCluster
		err     string
	}{
		{name: "the default node resource group", context: "prod", nodes: []string{node("MC_acme-prod_prod_eastus")},
			want: cloudCluster{name: "prod", location: "eastus", project: sub, resourceGroup: "acme-prod"}},
		{name: "underscores, the context decides", context: "shop_prod", nodes: []string{node("mc_acme_prod_shop_prod_eastus")},
			want: cloudCluster{name: "shop_prod", location: "eastus", project: sub, resourceGroup: "acme_prod"}},
		{name: "underscores, --cloud-resource-group decides", t: clusterTarget{cloudResourceGroup: "acme_prod"}, context: "other",
			nodes: []string{node("mc_acme_prod_shop_prod_eastus")},
			want:  cloudCluster{name: "shop_prod", location: "eastus", project: sub, resourceGroup: "acme_prod"}},
		{name: "underscores, nothing decides", context: "other", nodes: []string{node("mc_acme_prod_shop_prod_eastus")},
			err: "pass --cloud-cluster and --cloud-resource-group"},
		{name: "a custom node resource group", context: "prod", nodes: []string{node("acme-prod-nodes")},
			err: "the nodes' resource group acme-prod-nodes isn't AKS's default"},
		{name: "no nodes to read", context: "prod", err: "pass --cloud-cluster, --cloud-location, --cloud-project and --cloud-resource-group"},
	} {
		got, err := c.t.aksCluster(c.context, "", ids(c.nodes...))
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: got %v, want an error with %q", c.name, err, c.err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s: got %+v, %v, want %+v", c.name, got, err, c.want)
		}
	}
}

// check that the provider ids come from the nodes that have one
func TestProviderIDs(t *testing.T) {
	nodes := []unstructured.Unstructured{
		{Object: map[string]any{"spec": map[string]any{"providerID": "gce://example-project/us-central1-a/n1"}}},
		{Object: map[string]any{"spec": map[string]any{}}},
	}
	if got := providerIDs(nodes); len(got) != 1 || got[0] != "gce://example-project/us-central1-a/n1" {
		t.Errorf("got %v", got)
	}
}

// check that --cloud on a platform it doesnt read says what was detected, and that a setting the cloud doesnt have is refused before signing in
func TestConnectCloudPlatforms(t *testing.T) {
	kc := &kubeContext{name: "gke_acme-prod_us-central1_prod"}
	for _, c := range []struct {
		name    string
		signals []platform.Signal
		t       clusterTarget
		err     string
	}{
		{name: "kind", signals: []platform.Signal{{Distribution: platform.Kind, Infrastructure: platform.Local, Weight: platform.Strong}},
			err: "--cloud reads the cloud of an EKS, AKS or GKE cluster, and this one looks like kind"},
		{name: "unknown", err: "this one looks like unknown platform"},
		{name: "GKE", signals: []platform.Signal{{Distribution: platform.GKE, Infrastructure: platform.GCP, Weight: platform.Strong}},
			t: clusterTarget{cloudResourceGroup: "acme-prod"}, err: "--cloud-resource-group is for AKS, this cluster is GKE"},
		{name: "a project on EKS", signals: []platform.Signal{{Distribution: platform.EKS, Infrastructure: platform.AWS, Weight: platform.Strong}},
			t: clusterTarget{cloudProject: "acme-prod"}, err: "--cloud-project and --cloud-resource-group are for GKE and AKS"},
	} {
		_, err := c.t.connectCloud(context.Background(), kc, nil, platform.Decide(c.signals))
		if err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: got %v, want an error with %q", c.name, err, c.err)
		}
	}
}

// check that the old flags and their new ones cant both be given
func TestOldAndNewCloudFlags(t *testing.T) {
	for _, args := range [][]string{
		{"--aws-cluster", "prod", "--cloud-cluster", "prod"},
		{"--aws-region", "us-east-2", "--cloud-location", "us-east-2"},
	} {
		_, _, err := runCmd(t, append([]string{"export", "--kubeconfig", "/nonexistent/kubeconfig"}, args...)...)
		if err == nil || !strings.Contains(err.Error(), "so give only one of them") {
			t.Errorf("%v: got %v, want the error naming both", args, err)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

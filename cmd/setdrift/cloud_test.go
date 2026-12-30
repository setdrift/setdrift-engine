// tests that --cloud finds the cluster in its cloud from the flags, the kubeconfig context or the nodes, and says which flags it needs when it cant

package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/azureinventory"
	"setdrift.io/setdrift-engine/pkg/platform"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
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
			want: cloudCluster{Name: "prod", Location: "us-central1", Project: "acme-prod"}},
		{name: "flags win over the context", t: clusterTarget{cloudCluster: "shop", cloudLocation: "us-east1-b"}, context: "gke_acme-prod_us-central1_prod",
			want: cloudCluster{Name: "shop", Location: "us-east1-b", Project: "acme-prod"}},
		{name: "a renamed context, the project from the nodes", t: clusterTarget{cloudCluster: "prod", cloudLocation: "us-central1"}, context: "prod",
			nodes: []string{"gce://example-project/us-central1-a/gke-prod-pool-1"},
			want:  cloudCluster{Name: "prod", Location: "us-central1", Project: "example-project"}},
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

// aksSub is the subscription the AKS tests use
const aksSub = "00000000-0000-0000-0000-000000000000"

// aksNode gives back an AKS node's provider id in the resource group given
func aksNode(group string) string {
	return "azure:///subscriptions/" + aksSub + "/resourceGroups/" + group + "/providers/Microsoft.Compute/virtualMachineScaleSets/aks-pool-1/virtualMachines/0"
}

// check that aksCluster reads the subscription and the nodes' resource group from the nodes, with the flags first
func TestAKSCluster(t *testing.T) {
	for _, c := range []struct {
		name      string
		t         clusterTarget
		nodes     []string
		want      cloudCluster
		nodeGroup string
	}{
		{name: "the default node resource group", nodes: []string{aksNode("MC_acme-prod_prod_eastus")},
			want: cloudCluster{Project: aksSub}, nodeGroup: "MC_acme-prod_prod_eastus"},
		{name: "a custom node resource group", nodes: []string{aksNode("acme-prod-nodes")},
			want: cloudCluster{Project: aksSub}, nodeGroup: "acme-prod-nodes"},
		{name: "flags", t: clusterTarget{cloudCluster: "prod", cloudResourceGroup: "acme-prod", cloudLocation: "eastus"}, nodes: []string{aksNode("acme-prod-nodes")},
			want: cloudCluster{Name: "prod", Location: "eastus", Project: aksSub, ResourceGroup: "acme-prod"}, nodeGroup: "acme-prod-nodes"},
		{name: "another subscription named, the nodes' group says nothing about it", t: clusterTarget{cloudProject: "11111111-1111-1111-1111-111111111111"},
			nodes: []string{aksNode("acme-prod-nodes")}, want: cloudCluster{Project: "11111111-1111-1111-1111-111111111111"}},
		{name: "no nodes to read"},
	} {
		got, nodeGroup := c.t.aksCluster(ids(c.nodes...))
		if got != c.want || nodeGroup != c.nodeGroup {
			t.Errorf("%s: got %+v, %q, want %+v, %q", c.name, got, nodeGroup, c.want, c.nodeGroup)
		}
	}
}

// fakeARM answers Get from a map of path, without its query, to JSON, and answers any other path with ARM's 404
type fakeARM struct {
	// the JSON to answer each path with
	pages map[string]string
	// every path Get was asked for, without its query
	asked []string
}

// Get takes a path, records it, and reads its page into out
func (f *fakeARM) Get(_ context.Context, path string, out any) error {
	path, _, _ = strings.Cut(path, "?")
	f.asked = append(f.asked, path)
	body, ok := f.pages[path]
	// checking if the path isnt one the fake knows, if so it answers 404 like ARM
	if !ok {
		return &azureinventory.Error{Status: 404, Code: "NotFound", Message: path}
	}
	return json.Unmarshal([]byte(body), out)
}

// aksARM gives back a fake ARM holding two AKS clusters in the subscription, prod with a custom node resource group and shop with AKS's default
func aksARM() *fakeARM {
	const rg = "/subscriptions/" + aksSub + "/resourceGroups/"
	const mc = "/providers/Microsoft.ContainerService/managedClusters/"
	prod := `{"id":"` + rg + `acme-prod` + mc + `prod","name":"prod","location":"eastus","properties":{"nodeResourceGroup":"acme-prod-nodes"}}`
	shop := `{"id":"` + rg + `acme_shop` + mc + `shop_web","name":"shop_web","location":"westus2","properties":{"nodeResourceGroup":"MC_acme_shop_shop_web_westus2"}}`
	return &fakeARM{pages: map[string]string{
		"/subscriptions/" + aksSub + "/providers/Microsoft.ContainerService/managedClusters": `{"value":[` + prod + `,` + shop + `]}`,
		rg + "acme-prod" + mc + "prod":     prod,
		rg + "acme_shop" + mc + "shop_web": shop,
	}}
}

// check that the AKS cluster is found by the node resource group Azure says it keeps, a custom one or AKS's default, and is read only when it keeps the nodes' group
func TestNewAzureReader(t *testing.T) {
	for _, c := range []struct {
		name      string
		cl        cloudCluster
		nodeGroup string
		region    string
		want      azureinventory.Cluster
		location  string
		err       string
	}{
		{name: "a custom node resource group", cl: cloudCluster{Project: aksSub}, nodeGroup: "acme-prod-nodes",
			want:     azureinventory.Cluster{Subscription: aksSub, ResourceGroup: "acme-prod", Name: "prod", NodeResourceGroup: "acme-prod-nodes"},
			location: "eastus"},
		{name: "the default node resource group, with underscores", cl: cloudCluster{Project: aksSub}, nodeGroup: "mc_acme_shop_shop_web_westus2",
			want:     azureinventory.Cluster{Subscription: aksSub, ResourceGroup: "acme_shop", Name: "shop_web", NodeResourceGroup: "mc_acme_shop_shop_web_westus2"},
			location: "westus2"},
		{name: "flags that agree", cl: cloudCluster{Project: aksSub, Name: "prod", ResourceGroup: "acme-prod"}, nodeGroup: "acme-prod-nodes",
			want:     azureinventory.Cluster{Subscription: aksSub, ResourceGroup: "acme-prod", Name: "prod", NodeResourceGroup: "acme-prod-nodes"},
			location: "eastus"},
		{name: "flags naming another cluster than the one keeping the nodes", cl: cloudCluster{Project: aksSub, ResourceGroup: "acme_shop"}, nodeGroup: "acme-prod-nodes",
			err: "which AKS cluster prod in resource group acme-prod keeps"},
		{name: "every flag, naming a cluster that keeps its nodes elsewhere",
			cl: cloudCluster{Project: aksSub, Name: "shop_web", ResourceGroup: "acme_shop", Location: "westus2"}, nodeGroup: "acme-prod-nodes",
			err: "it keeps its nodes in resource group MC_acme_shop_shop_web_westus2, but this cluster's nodes are in acme-prod-nodes"},
		{name: "every flag, no nodes", cl: cloudCluster{Project: aksSub, Name: "prod", ResourceGroup: "acme-prod", Location: "eastus"},
			want:     azureinventory.Cluster{Subscription: aksSub, ResourceGroup: "acme-prod", Name: "prod"},
			location: "eastus"},
		{name: "no cluster keeps the nodes' group", cl: cloudCluster{Project: aksSub}, nodeGroup: "acme-other-nodes",
			err: "0 AKS clusters your credentials can read in subscription " + aksSub + " keep their nodes in resource group acme-other-nodes: pass --cloud-cluster, --cloud-location and --cloud-resource-group"},
		{name: "no nodes to read", err: "pass --cloud-cluster, --cloud-location, --cloud-project and --cloud-resource-group"},
	} {
		r, err := newAzureReader(context.Background(), aksARM(), c.cl, c.nodeGroup, c.region)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: got %v, want an error with %q", c.name, err, c.err)
			}
			continue
		}
		if err != nil || r.cluster != c.want || r.location != c.location {
			t.Errorf("%s: got %+v, %v, want %+v in %s", c.name, r, err, c.want, c.location)
		}
	}
}

// check that the subscription isnt listed when the flags name the cluster, so credentials scoped to the cluster are enough
func TestNewAzureReaderFlagsSkipList(t *testing.T) {
	arm := aksARM()
	cl := cloudCluster{Project: aksSub, Name: "prod", ResourceGroup: "acme-prod", Location: "eastus"}
	if _, err := newAzureReader(context.Background(), arm, cl, "acme-prod-nodes", ""); err != nil {
		t.Fatal(err)
	}
	if len(arm.asked) != 1 || !strings.HasSuffix(arm.asked[0], "/managedClusters/prod") {
		t.Errorf("asked %v, want only the cluster", arm.asked)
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

// check that export --cloud records each call it made by permission, in the snapshot's cloud_read
func TestReadCloudRecordsCalls(t *testing.T) {
	cl := cloudCluster{Project: aksSub, Name: "prod", ResourceGroup: "acme-prod", Location: "eastus"}
	r, err := newAzureReader(context.Background(), aksARM(), cl, "acme-prod-nodes", "")
	if err != nil {
		t.Fatal(err)
	}
	snap := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{}, CapturedAt: timestamppb.New(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))}
	if err := r.readCloud(context.Background(), snap); err != nil {
		t.Fatal(err)
	}
	cr := snap.Inventory.CloudRead
	if cr.Reader != "setdrift-cli" || cr.Cloud != "azure" || cr.State != snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_OK || !cr.ReadAt.AsTime().Equal(snap.CapturedAt.AsTime()) {
		t.Errorf("cloud_read %v", cr)
	}
	if len(cr.Calls) != 1 || cr.Calls[0].Permission != "Microsoft.ContainerService/managedClusters/read" || cr.Calls[0].Count != 2 ||
		cr.Calls[0].Outcome != snapshotv1alpha1.CallOutcome_CALL_OUTCOME_READ {
		t.Errorf("calls %v, want the cluster read twice, once to check it and once to read it", cr.Calls)
	}
	if c := cr.Cluster; c.Name != "prod" || c.Account != aksSub {
		t.Errorf("cluster %v", c)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

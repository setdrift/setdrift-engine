// tests that a credential in a node's labels or taints never reaches the node summary or the profile, with fake values only

package inventory_test

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"setdrift.io/setdrift-engine/pkg/inventory"
	"setdrift.io/setdrift-engine/pkg/profile"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// fakeToken is a fake GitLab token, a valid label value, built here so no scanner reads it in the source
var fakeToken = "glpat" + "-" + "acmeshopfakefake0123"

// check that a node whose pool, zone, instance type and taint hold a credential is summarized and profiled without it
func TestNodeCredentialsScreened(t *testing.T) {
	n := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Node",
		"metadata": map[string]any{"name": "n1", "labels": map[string]any{
			"node.kubernetes.io/instance-type": fakeToken, "topology.kubernetes.io/zone": fakeToken,
			"eks.amazonaws.com/nodegroup": fakeToken, "kubernetes.io/os": "linux"}},
		"spec": map[string]any{"providerID": "aws:///us-east-1a/i-0abc", "taints": []any{
			map[string]any{"key": "shop.acme.io/pool", "value": fakeToken, "effect": "NoSchedule"}}},
		"status": map[string]any{"allocatable": map[string]any{"cpu": "2", "memory": "4Gi", "pods": "29"},
			"nodeInfo": map[string]any{"operatingSystem": "linux", "architecture": "arm64", "kubeletVersion": "v1.37.0"}},
	}}
	lists := map[schema.GroupVersionResource]string{{Version: "v1", Resource: "nodes"}: "NodeList"}
	nodes, err := inventory.ListNodes(context.Background(), dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, n))
	if err != nil {
		t.Fatal(err)
	}
	inv := &snapshotv1alpha1.Inventory{Nodes: inventory.SummarizeNodes(nodes), Profile: profile.AddNodes(nil, nodes)}
	b, err := protojson.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), fakeToken) {
		t.Fatal("the node inventory holds the credential")
	}
	// checking the rest of the node is still counted
	if inv.GetNodes().GetCount() != 1 || inv.GetNodes().GetPlatforms()["linux/arm64"] != 1 {
		t.Errorf("summary = %v", inv.GetNodes())
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests verify's old to new for the network ranges

package main

import (
	"context"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"setdrift.io/setdrift-engine/pkg/translate"
)

// check that a kept Service range reads as the same, an assigned pod range as changed, and a cluster with no node pod ranges as taking node addresses
func TestCheckRanges(t *testing.T) {
	api := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": map[string]any{"namespace": "default", "name": "kubernetes"}, "spec": map[string]any{"clusterIP": "10.0.0.1"}}}
	node := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Node", "metadata": map[string]any{"name": "a"}, "spec": map[string]any{"podCIDRs": []any{"10.244.3.0/24"}}}}
	lists := map[schema.GroupVersionResource]string{servicesGVR: "ServiceList", nodesGVR: "NodeList"}
	sr := &translate.StampRanges{Choice: "keep", SourcePods: []string{"10.8.0.0/14"}, SourceServices: []string{"10.0.0.0/16"}}
	c := checkRanges(context.Background(), dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, api, node), sr)
	if !strings.Contains(c.Services, "is inside it") || !strings.Contains(c.Pods, "isn't: change the pod addresses") {
		t.Errorf("%+v", c)
	}
	c = checkRanges(context.Background(), dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, api), sr)
	if !strings.Contains(c.Pods, "take addresses from the node network") {
		t.Errorf("no pod ranges: %+v", c)
	}
	if checkRanges(context.Background(), nil, nil) != nil {
		t.Error("nothing recorded: want nil")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests verify's old to new for the network ranges

package main

import (
	"context"
	"os"
	"path/filepath"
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

// check that compare says a cluster value that doesn't read as an address isn't inside, and readRanges reports a broken translation.yaml and passes a missing one
func TestCompareAndReadRanges(t *testing.T) {
	if got := compare("pod", []string{"10.244.0.0/16"}, []string{"not-an-address"}); strings.Contains(got, "is inside it") || !strings.Contains(got, "doesn't read as an address") {
		t.Errorf("unreadable: %s", got)
	}
	if got := compare("pod", []string{"10.244.0.0/16"}, []string{"0.0.0.0/0"}); !strings.Contains(got, "isn't: change") {
		t.Errorf("broader: %s", got)
	}
	dir := t.TempDir()
	// invoking readRanges on a directory with no translation.yaml, its defined in verifyranges.go
	if sr, err := readRanges(dir); sr != nil || err != nil {
		t.Errorf("missing: %v %v", sr, err)
	}
	if err := os.WriteFile(filepath.Join(dir, translate.StampFile), []byte("ranges: [unclosed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readRanges(dir); err == nil || !strings.Contains(err.Error(), translate.StampFile) {
		t.Errorf("broken: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, translate.StampFile), []byte("ranges: {choice: keep, sourcePods: [10.244.0.0/16]}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if sr, err := readRanges(dir); err != nil || sr == nil || sr.Choice != "keep" {
		t.Errorf("good: %+v %v", sr, err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests listing the cluster's ServiceCIDRs

package inventory

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

// check that the ServiceCIDRs are listed as the API gives them
func TestListServiceCIDRs(t *testing.T) {
	cidr := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "networking.k8s.io/v1", "kind": "ServiceCIDR",
		"metadata": map[string]any{"name": "kubernetes"},
		"spec":     map[string]any{"cidrs": []any{"172.20.0.0/16"}},
	}}
	lists := map[schema.GroupVersionResource]string{serviceCIDRsGVR: "ServiceCIDRList"}
	got, err := ListServiceCIDRs(context.Background(), dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, cidr))
	if err != nil || len(got) != 1 || got[0].GetName() != "kubernetes" {
		t.Errorf("%v %v", got, err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

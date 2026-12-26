// lists the cluster's ServiceCIDR objects, the ranges Services get addresses from, for the profile

package inventory

import (
	"context"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

// serviceCIDRsGVR is how the dynamic client finds ServiceCIDRs, v1 since Kubernetes 1.33
var serviceCIDRsGVR = schema.GroupVersionResource{Group: "networking.k8s.io", Version: "v1", Resource: "servicecidrs"}

// ListServiceCIDRs lists the cluster's ServiceCIDRs as the API gives them
// an export of some namespaces doesnt read cluster-scoped objects, and on a cluster with no kube-proxy or kubeadm settings to read, like EKS Auto Mode, theyre the only place inside the cluster that names the Service range
// a cluster older than 1.33 doesnt serve them, which is an error the caller passes over
func ListServiceCIDRs(ctx context.Context, dyn dynamic.Interface) ([]unstructured.Unstructured, error) {
	list, err := dyn.Resource(serviceCIDRsGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

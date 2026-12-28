// tests that a load balancer's private link, like an Azure Private Link service, is said with the target's own way to build one, and other dropped settings keep the general note

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that an AKS Service with an Azure Private Link service names a ServiceAttachment on GKE and a VPC endpoint service on EKS, and the other dropped keys keep the general note
func TestPrivateLinkNamed(t *testing.T) {
	svc := `apiVersion: v1
kind: Service
metadata:
  name: api
  namespace: shop
  annotations:
    service.beta.kubernetes.io/azure-load-balancer-internal: "true"
    service.beta.kubernetes.io/azure-pls-create: "true"
    service.beta.kubernetes.io/azure-pls-name: shop-pls
    service.beta.kubernetes.io/azure-load-balancer-health-probe-request-path: /healthz
spec: {type: LoadBalancer, selector: {app: api}, ports: [{port: 443}]}`
	for to, want := range map[platform.Distribution]string{
		platform.GKE: "On GKE, publish the internal load balancer through Private Service Connect with a ServiceAttachment object (networking.gke.io/v1), a separate resource that names this Service and a Private Service Connect NAT subnet",
		platform.EKS: "On EKS, there's no annotation for it, so build an AWS PrivateLink VPC endpoint service on the NLB, outside the cluster",
	} {
		r, err := Translate([]*unstructured.Unstructured{u(t, svc)}, platform.AKS, to, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		n := notes(r)
		// checking if the private link note names both keys and the target's way
		if !strings.Contains(n, "its Azure Private Link service (service.beta.kubernetes.io/azure-pls-create, service.beta.kubernetes.io/azure-pls-name) was dropped") || !strings.Contains(n, want) {
			t.Errorf("%s: want %q in\n%s", to, want, n)
		}
		// checking if the health probe keeps the general note, and the private link keys aren't in it
		if !strings.Contains(n, "its load balancer settings (service.beta.kubernetes.io/azure-load-balancer-health-probe-request-path) were dropped") || strings.Contains(n, "azure-pls-name, ") {
			t.Errorf("%s: general note\n%s", to, n)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

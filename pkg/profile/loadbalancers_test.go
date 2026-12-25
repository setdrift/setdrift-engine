// tests that the profile lists GKE's L4 load balancing and AKS's Standard Load Balancer from the LoadBalancer Services that carry their markers, and AWS App Mesh from its kinds and controller

package profile

import (
	"slices"
	"testing"

	"setdrift.io/setdrift-engine/pkg/capability"
)

// check that each LoadBalancer Service with a cloud's marker lists that cloud's load balancing, and Services without one, or with another controller's class, list none
func TestBuildLoadBalancers(t *testing.T) {
	p := Build(objects(t, `
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {type: LoadBalancer, loadBalancerClass: networking.gke.io/l4-regional-external}
`, `
apiVersion: v1
kind: Service
metadata:
  name: web-internal
  namespace: shop
  annotations: {networking.gke.io/load-balancer-type: Internal}
spec: {type: LoadBalancer}
`, `
apiVersion: v1
kind: Service
metadata:
  name: checkout
  namespace: shop
  annotations: {service.beta.kubernetes.io/azure-load-balancer-internal: "true"}
spec: {type: LoadBalancer}
`, `
apiVersion: v1
kind: Service
metadata:
  name: plain
  namespace: shop
spec: {type: LoadBalancer}
`, `
apiVersion: v1
kind: Service
metadata:
  name: nlb
  namespace: shop
  annotations: {service.beta.kubernetes.io/azure-load-balancer-internal: "true"}
spec: {type: LoadBalancer, loadBalancerClass: eks.amazonaws.com/nlb}
`, `
apiVersion: v1
kind: Service
metadata:
  name: cart
  namespace: shop
  annotations: {networking.gke.io/load-balancer-type: Internal}
spec: {type: ClusterIP}
`))
	var got []string
	for _, c := range p.Components {
		got = append(got, c.Role+" "+c.Name+" <- "+c.Workload)
	}
	slices.Sort(got)
	// checking if each feature is listed once, under the first Service found, the plain one, the other class's and the ClusterIP one showing none
	want := []string{
		"load-balancer aks-standard-load-balancer <- Service shop/checkout",
		"load-balancer gke-l4-load-balancing <- Service shop/web",
	}
	if !slices.Equal(got, want) {
		t.Errorf("components\n%v\nwant\n%v", got, want)
	}
}

// check that the markers each cloud's controller writes show its load balancing too, GKE's finalizers and its L4 controller's annotations, and AKS's per port annotations
func TestBuildLoadBalancerWrittenMarkers(t *testing.T) {
	for _, c := range []struct {
		name, doc, want string
	}{
		{"GKE finalizer", `
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop, finalizers: [gke.networking.io/l4-netlb-v2]}
spec: {type: LoadBalancer}
`, "gke-l4-load-balancing"},
		{"GKE backend service", `
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: shop
  annotations: {service.kubernetes.io/backend-service: k8s2-abc-shop-web}
spec: {type: LoadBalancer}
`, "gke-l4-load-balancing"},
		{"AKS per port probe", `
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: shop
  annotations: {service.beta.kubernetes.io/port_80_health-probe_protocol: http}
spec: {type: LoadBalancer}
`, "aks-standard-load-balancer"},
		{"generic cleanup finalizer", `
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop, finalizers: [service.kubernetes.io/load-balancer-cleanup]}
spec: {type: LoadBalancer}
`, ""},
	} {
		p := Build(objects(t, c.doc))
		var got string
		if len(p.Components) > 0 {
			got = p.Components[0].Name
		}
		if len(p.Components) > 1 || got != c.want {
			t.Errorf("%s lists %v, want %q", c.name, p.Components, c.want)
		}
	}
}

// check that the profile's GKE classes are those of the feature table's row, and both load balancing names are rows, so diff pairs what the profile lists
func TestLoadBalancersMatchTable(t *testing.T) {
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	if f := m.Feature(gkeL4.name); f == nil || !slices.Equal(f.LoadBalancerClasses, gkeL4Classes) {
		t.Errorf("%s's classes in the table aren't the profile's %v", gkeL4.name, gkeL4Classes)
	}
	if f := m.Feature(aksStandardLB.name); f == nil || !f.DefaultLoadBalancer {
		t.Errorf("%s isn't the table's row for a Service naming no class on AKS", aksStandardLB.name)
	}
}

// check that AWS App Mesh is listed from its controller's image and from a Mesh alone, with the controller's version
func TestBuildAppMesh(t *testing.T) {
	p := Build(objects(t, `
apiVersion: apps/v1
kind: Deployment
metadata: {name: appmesh-controller, namespace: appmesh-system}
spec:
  template:
    spec:
      containers:
        - name: controller
          image: public.ecr.aws/appmesh/appmesh-controller:v1.13.3
`))
	if len(p.Components) != 1 || p.Components[0].Name != "aws-app-mesh" || p.Components[0].Version != "v1.13.3" {
		t.Errorf("components %v, want aws-app-mesh v1.13.3", p.Components)
	}
	p = Build(objects(t, `
apiVersion: appmesh.k8s.aws/v1beta2
kind: Mesh
metadata: {name: shop}
`))
	if len(p.Components) != 1 || p.Components[0].Name != "aws-app-mesh" {
		t.Errorf("components %v, want aws-app-mesh", p.Components)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

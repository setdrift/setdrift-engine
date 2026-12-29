// tests that the profile lists GKE's L4 load balancing and AKS's Standard Load Balancer by the platform, or with none known from the LoadBalancer Services that carry their markers, and AWS App Mesh from its kinds and controller

package profile

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// withLoadBalancers takes the snapshot's cluster and the objects and gives back the profile Build and AddLoadBalancers make of them
func withLoadBalancers(c *snapshotv1alpha1.Cluster, objs []*resource.Object) *snapshotv1alpha1.Profile {
	// invoking Build, its defined in profile.go, and AddLoadBalancers, its defined in loadbalancers.go
	return AddLoadBalancers(Build(objs), c, LoadBalancerServices(objs))
}

// check that AddLoadBalancers says so on its warnings when the capability map doesn't read, instead of listing nothing silently
func TestAddLoadBalancersWarns(t *testing.T) {
	was, wasOut := rules, warnings
	t.Cleanup(func() { rules, warnings = was, wasOut })
	var b strings.Builder
	rules, warnings = func() (*capability.Map, error) { return nil, errors.New("bad map") }, &b
	AddLoadBalancers(nil, nil, nil)
	if !strings.Contains(b.String(), "bad map") || strings.Contains(b.String(), ":") {
		t.Errorf("want a warning naming the error with no colons, got %q", b.String())
	}
}

// check that with no platform known each LoadBalancer Service with a cloud's marker lists that cloud's load balancing, and Services without one, or with another controller's class, list none
func TestBuildLoadBalancers(t *testing.T) {
	p := withLoadBalancers(nil, objects(t, `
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
	// checking if each feature is listed once, under the first Service found, Auto Mode's class showing Auto Mode's, the plain one and the ClusterIP one showing none
	want := []string{
		"load-balancer aks-standard-load-balancer <- Service shop/checkout",
		"load-balancer eks-auto-mode-load-balancing <- Service shop/nlb",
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
		p := withLoadBalancers(nil, objects(t, c.doc))
		var got string
		if len(p.Components) > 0 {
			got = p.Components[0].Name
		}
		if len(p.Components) > 1 || got != c.want {
			t.Errorf("%s lists %v, want %q", c.name, p.Components, c.want)
		}
	}
}

// check that a known platform decides which cloud's load balancing serves a LoadBalancer Service, whatever annotations it carries, and only with none known do the markers decide
func TestAddLoadBalancersPlatform(t *testing.T) {
	// a Service written for AKS, as one carried to another cloud keeps it
	aksService := `
apiVersion: v1
kind: Service
metadata:
  name: checkout
  namespace: shop
  annotations: {service.beta.kubernetes.io/azure-load-balancer-internal: "true"}
spec: {type: LoadBalancer}
`
	// a Service written for GKE, naming GKE's class
	gkeService := `
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {type: LoadBalancer, loadBalancerClass: networking.gke.io/l4-regional-external}
`
	// a Service with GKE's annotation and none of the cloud's class
	gkeAnnotated := `
apiVersion: v1
kind: Service
metadata:
  name: web-internal
  namespace: shop
  annotations: {networking.gke.io/load-balancer-type: Internal}
spec: {type: LoadBalancer}
`
	// a Service with no marker at all
	plain := `
apiVersion: v1
kind: Service
metadata: {name: plain, namespace: shop}
spec: {type: LoadBalancer}
`
	// a Service naming Auto Mode's class, as Auto Mode sets it on one naming none
	autoClass := `
apiVersion: v1
kind: Service
metadata: {name: cart, namespace: shop}
spec: {type: LoadBalancer, loadBalancerClass: eks.amazonaws.com/nlb}
`
	// the AWS Load Balancer Controller's workload, its webhook sets service.k8s.aws/nlb on a Service naming no class
	lbc := `
apiVersion: apps/v1
kind: Deployment
metadata: {name: aws-load-balancer-controller, namespace: kube-system}
spec:
  template:
    spec:
      containers:
        - name: controller
          image: public.ecr.aws/eks/aws-load-balancer-controller:v2.13.0
`
	// lbcTyped takes an aws-load-balancer-type value and gives back a Service naming no class with it, external and nlb-ip hand it to the controller
	lbcTyped := func(v string) string {
		return strings.Replace(plain, "metadata: {name: plain, namespace: shop}", "metadata: {name: typed, namespace: shop, annotations: {service.beta.kubernetes.io/aws-load-balancer-type: "+v+"}}", 1)
	}
	// an Auto Mode node class, Auto Mode sets its class on a Service when its created, so one still naming none isnt Auto Mode's
	autoMode := `
apiVersion: eks.amazonaws.com/v1
kind: NodeClass
metadata: {name: default}
`
	// sure takes a distribution and gives back a cluster classified as it with high confidence
	sure := func(d string) *snapshotv1alpha1.Cluster {
		return &snapshotv1alpha1.Cluster{Classification: &snapshotv1alpha1.Platform{Distribution: d, Confidence: "high"}}
	}
	const aks, gke, eks, auto = "aks-standard-load-balancer", "gke-l4-load-balancing", "eks-cloud-provider-load-balancer", "eks-auto-mode-load-balancing"
	for _, tc := range []struct {
		name    string
		cluster *snapshotv1alpha1.Cluster
		docs    []string
		want    []string
	}{
		{"AKS Service on EKS", sure("eks"), []string{aksService}, []string{eks}},
		{"AKS Service on AKS", sure("aks"), []string{aksService}, []string{aks}},
		{"AKS Service on GKE", sure("gke"), []string{aksService}, []string{gke}},
		{"GKE Services on EKS", sure("eks"), []string{gkeService, gkeAnnotated}, []string{eks}},
		{"GKE's class alone on EKS", sure("eks"), []string{gkeService}, nil},
		{"plain Service on EKS", sure("eks"), []string{plain}, []string{eks}},
		{"plain Service on EKS with the AWS Load Balancer Controller", sure("eks"), []string{plain, lbc}, []string{eks}},
		{"plain Service on EKS Auto Mode", sure("eks"), []string{plain, autoMode}, []string{eks}},
		{"external type with the AWS Load Balancer Controller", sure("eks"), []string{lbcTyped("external"), lbc}, nil},
		{"nlb-ip type with the AWS Load Balancer Controller", sure("eks"), []string{lbcTyped("nlb-ip"), lbc}, nil},
		{"nlb type with the AWS Load Balancer Controller", sure("eks"), []string{lbcTyped("nlb"), lbc}, []string{eks}},
		{"external type with no controller", sure("eks"), []string{lbcTyped("external")}, []string{eks}},
		{"Auto Mode's class on EKS", sure("eks"), []string{autoClass}, []string{auto}},
		{"Auto Mode's class on AKS", sure("aks"), []string{autoClass}, nil},
		{"GKE Services on AKS", sure("aks"), []string{gkeService, gkeAnnotated}, []string{aks}},
		{"GKE Services on GKE", sure("gke"), []string{gkeService, gkeAnnotated}, []string{gke}},
		{"plain Service on AKS", sure("aks"), []string{plain}, []string{aks}},
		{"plain Service on kind", sure("kind"), []string{plain}, nil},
		{"AKS given as the cluster's platform", &snapshotv1alpha1.Cluster{Platform: "aks"}, []string{aksService}, []string{aks}},
		{"EKS with low confidence, so the markers decide", &snapshotv1alpha1.Cluster{Classification: &snapshotv1alpha1.Platform{Distribution: "eks", Confidence: "low"}}, []string{aksService}, []string{aks}},
		{"no platform, with markers", &snapshotv1alpha1.Cluster{}, []string{aksService, gkeAnnotated}, []string{aks, gke}},
		{"no platform, plain", nil, []string{plain}, nil},
	} {
		objs := objects(t, tc.docs...)
		built := Build(objs)
		p := withLoadBalancers(tc.cluster, objs)
		var got []string
		// going over the components AddLoadBalancers added for their names
		for _, c := range p.Components {
			if !slices.ContainsFunc(built.Components, func(b *snapshotv1alpha1.ProfileComponent) bool { return b.Name == c.Name }) {
				got = append(got, c.Name)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: components %v, want %v", tc.name, got, tc.want)
		}
	}
}

// check that each load balancing name is a row of the feature table, which the profile reads its classes from, so diff pairs what the profile lists
func TestLoadBalancersMatchTable(t *testing.T) {
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	if f := m.Feature(gkeL4.name); f == nil || len(f.LoadBalancerClasses) == 0 {
		t.Errorf("%s has no classes in the table", gkeL4.name)
	}
	if f := m.Feature(aksStandardLB.name); f == nil || !f.DefaultLoadBalancer {
		t.Errorf("%s isn't the table's row for a Service naming no class on AKS", aksStandardLB.name)
	}
	if f := m.Feature(eksCloudLB.name); f == nil || !f.DefaultLoadBalancer || f.Platform != "eks" {
		t.Errorf("%s isn't the table's row for a Service naming no class on EKS", eksCloudLB.name)
	}
	if f := m.Feature(eksAutoModeLB.name); f == nil || !slices.Equal(f.LoadBalancerClasses, []string{"eks.amazonaws.com/nlb"}) {
		t.Errorf("%s's classes in the table aren't eks.amazonaws.com/nlb", eksAutoModeLB.name)
	}
	if f := m.Feature(lbcName); f == nil {
		t.Errorf("%s isn't a row of the table", lbcName)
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

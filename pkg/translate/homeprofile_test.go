// tests the load balancer class a profile of an export for its own platform records, only a class the platform serves, or none

package translate

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// serviceOf takes a Service name and its spec's extra fields and gives back a LoadBalancer Service of it in shop
func serviceOf(t *testing.T, name, extra string) *unstructured.Unstructured {
	return u(t, "apiVersion: v1\nkind: Service\nmetadata: {name: "+name+", namespace: shop}\nspec: {type: LoadBalancer, ports: [{port: 80}]"+extra+"}")
}

// check that the profile records the one load balancer class its Services share, none when theyre taken by annotation, and nothing when they differ or its a class of a controller of the user's own, like MetalLB's
func TestHomeProfileLoadBalancerClass(t *testing.T) {
	for name, c := range map[string]struct {
		services []string
		want     string
	}{
		"by annotation": {[]string{""}, "none"},
		"one class":     {[]string{", loadBalancerClass: service.k8s.aws/nlb", ", loadBalancerClass: service.k8s.aws/nlb"}, "service.k8s.aws/nlb"},
		"mixed":         {[]string{"", ", loadBalancerClass: eks.amazonaws.com/nlb"}, ""},
		"no Services":   {nil, ""},
		"MetalLB":       {[]string{", loadBalancerClass: metallb.io/metallb"}, ""},
		"tailscale":     {[]string{", loadBalancerClass: tailscale"}, ""},
		"another cloud": {[]string{", loadBalancerClass: networking.gke.io/l4-regional-external"}, ""},
	} {
		var objs []*unstructured.Unstructured
		for i, s := range c.services {
			objs = append(objs, serviceOf(t, "web"+string(rune('a'+i)), s))
		}
		p, err := ProfileFor(objs, platform.EKS, platform.EKS, "home", "", load(t))
		if err != nil {
			t.Fatal(err)
		}
		if p.Target.LoadBalancerClass != c.want {
			t.Errorf("%s: %q, want %q", name, p.Target.LoadBalancerClass, c.want)
		}
	}
}

// check that a profile whose classes show EKS standard's driver but whose Services have Auto Mode's class doesn't name the standard variant, so it loads
func TestHomeProfileVariantAndClass(t *testing.T) {
	sc := u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: gp3}\nprovisioner: ebs.csi.aws.com\nparameters: {type: gp3}")
	p, err := ProfileFor([]*unstructured.Unstructured{sc, serviceOf(t, "web", ", loadBalancerClass: eks.amazonaws.com/nlb")}, platform.EKS, platform.EKS, "home", "", load(t))
	if err != nil {
		t.Fatal(err)
	}
	if p.Target.Variant != "" || p.Target.LoadBalancerClass != "eks.amazonaws.com/nlb" {
		t.Errorf("variant %q, class %q", p.Target.Variant, p.Target.LoadBalancerClass)
	}
	// checking the variant is still read when the Services agree
	p, _ = ProfileFor([]*unstructured.Unstructured{sc, serviceOf(t, "web", ", loadBalancerClass: service.k8s.aws/nlb")}, platform.EKS, platform.EKS, "home", "", load(t))
	if p.Target.Variant != "standard" {
		t.Errorf("agreeing: variant %q", p.Target.Variant)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

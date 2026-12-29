// tests what a profile of an export for its own platform records, so a translation back keeps the cluster's built-in classes and load balancer class

package translate

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// homeClaim takes a claim name and a class and gives back a PersistentVolumeClaim of it in shop
func homeClaim(t *testing.T, name, class string) *unstructured.Unstructured {
	return u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: "+name+", namespace: shop}\nspec: {storageClassName: "+class+", accessModes: [ReadWriteOnce], resources: {requests: {storage: 10Gi}}}")
}

// serviceOf takes a Service name and its spec's extra fields and gives back a LoadBalancer Service of it in shop
func serviceOf(t *testing.T, name, extra string) *unstructured.Unstructured {
	return u(t, "apiVersion: v1\nkind: Service\nmetadata: {name: "+name+", namespace: shop}\nspec: {type: LoadBalancer, ports: [{port: 80}]"+extra+"}")
}

// check that the profile records the built-in a claim names, when the export doesnt hold that class, as its tier's class, and leaves out a tier two built-ins share
func TestHomeProfileBuiltinStorage(t *testing.T) {
	p, err := ProfileFor([]*unstructured.Unstructured{homeClaim(t, "data", "managed-csi-premium"), homeClaim(t, "logs", "azurefile-csi")}, platform.AKS, platform.AKS, "home", "", load(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Target.Storage) != 2 {
		t.Fatalf("storage: %+v", p.Target.Storage)
	}
	for tier, st := range p.Target.Storage {
		if st.Class != "managed-csi-premium" && st.Class != "azurefile-csi" {
			t.Errorf("%s: %+v", tier, st)
		}
	}
	// checking if a class the export holds is left to the export, and a tier with two built-ins named isnt guessed
	held := u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: managed-csi-premium}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: Premium_LRS}")
	p, _ = ProfileFor([]*unstructured.Unstructured{held, homeClaim(t, "data", "managed-csi-premium"), homeClaim(t, "a", "managed-csi"), homeClaim(t, "b", "default")}, platform.AKS, platform.AKS, "home", "", load(t))
	if len(p.Target.Storage) != 0 {
		t.Errorf("held class and a shared tier: %+v", p.Target.Storage)
	}
}

// check that the profile records the one load balancer class its Services share, none when theyre taken by annotation, and nothing when they differ
func TestHomeProfileLoadBalancerClass(t *testing.T) {
	for name, c := range map[string]struct {
		services []string
		want     string
	}{
		"by annotation": {[]string{""}, "none"},
		"one class":     {[]string{", loadBalancerClass: service.k8s.aws/nlb", ", loadBalancerClass: service.k8s.aws/nlb"}, "service.k8s.aws/nlb"},
		"mixed":         {[]string{"", ", loadBalancerClass: eks.amazonaws.com/nlb"}, ""},
		"no Services":   {nil, ""},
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

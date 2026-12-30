// tests verify's check for a GKE to GKE move across 1.37

package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// lbService builds a shop Service of the type given, with the class and annotations given
func lbService(name, typ, class string, annotations map[string]any) *unstructured.Unstructured {
	spec := map[string]any{"type": typ}
	if class != "" {
		spec["loadBalancerClass"] = class
	}
	meta := map[string]any{"namespace": "shop", "name": name}
	if annotations != nil {
		meta["annotations"] = annotations
	}
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": meta, "spec": spec}}
}

// check that only an external LoadBalancer Service naming no class is flagged, and only from GKE below 1.37 to GKE 1.37 or later
func TestCheckGKELoadBalancers(t *testing.T) {
	objs := []*unstructured.Unstructured{
		lbService("web", "LoadBalancer", "", nil),
		lbService("api", "ClusterIP", "", nil),
		lbService("classed", "LoadBalancer", "networking.gke.io/l4-regional-external", nil),
		lbService("internal", "LoadBalancer", "", map[string]any{"networking.gke.io/load-balancer-type": "Internal"}),
		lbService("older-internal", "LoadBalancer", "", map[string]any{"cloud.google.com/load-balancer-type": "Internal"}),
		lbService("internal-class", "LoadBalancer", "networking.gke.io/l4-regional-internal", nil),
		lbService("rbs", "LoadBalancer", "", map[string]any{"cloud.google.com/l4-rbs": "enabled"}),
		lbService("rbs-off", "LoadBalancer", "", map[string]any{"cloud.google.com/l4-rbs": "disabled"}),
		lbService("dual", "LoadBalancer", "", nil),
	}
	objs[len(objs)-1].Object["spec"].(map[string]any)["ipFamilies"] = []any{"IPv4", "IPv6"}
	// invoking checkGKELoadBalancers for GKE 1.36 to 1.37, its defined in verifygkelb.go
	c := checkGKELoadBalancers(objs, nil, "v1.36.4-gke.1000", "1.37.3-gke.1303000")
	if c == nil || len(c.Services) != 2 || c.Services[0] != "Service shop/web" || c.Services[1] != "Service shop/rbs-off" {
		t.Fatalf("1.36 to 1.37: %+v", c)
	}
	for _, want := range []string{"2 LoadBalancer Services name no loadBalancerClass", "each gets a new external IP", "1.37.3-gke.1303000", "target pool-based", "backend service-based", "spec.loadBalancerIP", gkeLegacyExternalClass} {
		if !strings.Contains(c.Message, want) {
			t.Errorf("message lacks %q: %s", want, c.Message)
		}
	}
	for name, got := range map[string]*loadBalancerCheck{
		"1.37 to 1.37":     checkGKELoadBalancers(objs, nil, "v1.37.0-gke.100", "v1.37.1-gke.200"),
		"1.36 to 1.36":     checkGKELoadBalancers(objs, nil, "v1.36.0-gke.100", "v1.36.4-gke.200"),
		"source unknown":   checkGKELoadBalancers(objs, nil, "", "v1.37.1-gke.200"),
		"target unknown":   checkGKELoadBalancers(objs, nil, "v1.36.0-gke.100", ""),
		"other namespaces": checkGKELoadBalancers(objs, []string{"billing"}, "v1.36.0-gke.100", "v1.37.1-gke.200"),
		"none to flag":     checkGKELoadBalancers(append(slices.Clone(objs[1:7]), objs[8]), nil, "v1.36.0-gke.100", "v1.37.1-gke.200"),
	} {
		if got != nil {
			t.Errorf("%s: want nil, got %+v", name, got)
		}
	}
}

// check that verify reads only GKE's own exposure keys, since it asks what GKE itself builds, so another cloud's internal key alone still warns and GKE's Internal wins over the older key's External
func TestGKEOwnExposure(t *testing.T) {
	cases := []struct {
		name string
		ann  map[string]any
		want bool
	}{
		{"AWS scheme internal alone", map[string]any{"service.beta.kubernetes.io/aws-load-balancer-scheme": "internal"}, true},
		{"Azure internal alone", map[string]any{"service.beta.kubernetes.io/azure-load-balancer-internal": "true"}, true},
		{"GKE Internal with older External", map[string]any{"networking.gke.io/load-balancer-type": "Internal", "cloud.google.com/load-balancer-type": "External"}, false},
		{"GKE internal lowercase", map[string]any{"networking.gke.io/load-balancer-type": "internal"}, false},
		{"GKE INTERNAL, which GKE reads as External", map[string]any{"networking.gke.io/load-balancer-type": "INTERNAL"}, true},
		{"GKE unknown value before older Internal", map[string]any{"networking.gke.io/load-balancer-type": "Regional", "cloud.google.com/load-balancer-type": "Internal"}, true},
		{"l4-rbs enabled", map[string]any{"cloud.google.com/l4-rbs": "enabled"}, false},
		{"l4-rbs Enabled, which GKE doesn't take", map[string]any{"cloud.google.com/l4-rbs": "Enabled"}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// invoking takesDefaultGKELoadBalancer, its defined in verifygkelb.go
			if got := takesDefaultGKELoadBalancer(lbService("web", "LoadBalancer", "", c.ann)); got != c.want {
				t.Errorf("got %t, want %t", got, c.want)
			}
		})
	}
}

// check that verify reads the export's platform and version, flags a move from GKE, and says nothing for one from EKS or on the export's own cluster
func TestGKELoadBalancersFromExport(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"kustomization.yaml": "resources: [web.yaml]\n",
		"web.yaml":           "apiVersion: v1\nkind: Service\nmetadata: {namespace: shop, name: web}\nspec: {type: LoadBalancer, ports: [{port: 80}]}\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	o := &verifyOptions{serverVersion: "v1.37.1-gke.200"}
	gke := &platform.Classification{Distribution: platform.GKE, Confidence: platform.HighConfidence}
	fromGKE := &kustomize.ExportInfo{PlatformDir: "platform/gcp/gke", KubernetesVersion: "v1.36.4-gke.1000"}
	// invoking gkeLoadBalancers, its defined in verify.go
	c, err := o.gkeLoadBalancers(fromGKE, dir, dir, gke, nil)
	if err != nil || c == nil || len(c.Services) != 1 {
		t.Fatalf("GKE 1.36 to 1.37, sameness unknown: %+v %v", c, err)
	}
	if !strings.Contains(c.Message, "1 LoadBalancer Service names") || !strings.Contains(c.Message, "it gets a new external IP") {
		t.Errorf("one Service: %s", c.Message)
	}
	same, other := true, false
	if c, _ := o.gkeLoadBalancers(fromGKE, dir, dir, gke, &same); c != nil {
		t.Errorf("same cluster: %+v", c)
	}
	if c, _ := o.gkeLoadBalancers(fromGKE, dir, dir, gke, &other); c == nil {
		t.Error("another cluster: want a finding")
	}
	fromEKS := &kustomize.ExportInfo{PlatformDir: "platform/aws/eks", KubernetesVersion: "v1.33.5-eks-1"}
	if c, _ := o.gkeLoadBalancers(fromEKS, dir, dir, gke, nil); c != nil {
		t.Errorf("EKS to GKE: %+v", c)
	}
	eks := &platform.Classification{Distribution: platform.EKS, Confidence: platform.HighConfidence}
	if c, _ := o.gkeLoadBalancers(fromGKE, dir, dir, eks, nil); c != nil {
		t.Errorf("GKE to EKS: %+v", c)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests that Run leaves the caller's Meta alone, explains a metadata-only object left without the ownership stage, keeps managedFields without a normalizer and lists AKS's coredns-custom and Standard Load Balancer by the platform

package pipeline_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/pipeline"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/resource"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// fixed is a collector that gives back the same result every time
type fixed struct{ res *collect.Result }

// Collect gives back the fixed result, so fixed satisfies collect.Collector
func (f fixed) Collect(context.Context) (*collect.Result, error) { return f.res, nil }

// configMap builds a ConfigMap object in the shop namespace, metadata-only when partial is set
func configMap(name string, partial bool) *resource.Object {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion("v1")
	u.SetKind("ConfigMap")
	u.SetNamespace("shop")
	u.SetName(name)
	o := resource.New(u)
	o.Partial = partial
	return o
}

// check that Run doesnt change the caller's Meta, its Cluster or the backing array of its Findings
func TestRunLeavesMetaAlone(t *testing.T) {
	cluster := &snapshotv1alpha1.Cluster{Name: "prod"}
	// a Findings slice with spare capacity, so an append by Run would write into the caller's backing array
	findings := make([]*snapshotv1alpha1.Finding, 1, 10)
	findings[0] = &snapshotv1alpha1.Finding{Code: "CALLER"}
	meta := snapshot.Meta{Cluster: cluster, Findings: findings}

	res := &collect.Result{KubernetesVersion: "v1.35.0", Objects: []*resource.Object{configMap("a", false)},
		Findings: []*snapshotv1alpha1.Finding{{Code: "COLLECT"}}}
	// invoking pipeline.New and Run on the fixed result, theyre defined in pkg/pipeline/pipeline.go
	snap, err := pipeline.New(fixed{res}).Run(context.Background(), meta)
	if err != nil {
		t.Fatal(err)
	}
	// checking that the caller's Cluster didnt get the collector's version, while the snapshot did
	if cluster.KubernetesVersion != "" {
		t.Errorf("caller's Cluster changed: %v", cluster)
	}
	// checking if the snapshot got the version
	if snap.Cluster.KubernetesVersion != "v1.35.0" {
		t.Errorf("snapshot Kubernetes version %q", snap.Cluster.KubernetesVersion)
	}
	// checking that the spare slot in the caller's backing array is still empty
	if extra := findings[:2][1]; extra != nil {
		t.Errorf("Run wrote into the caller's Findings backing array: %v", extra)
	}
}

// check that a metadata-only object without the ownership stage gets a clear error naming the stage, instead of Build's
func TestPartialWithoutOwnership(t *testing.T) {
	p := pipeline.New(fixed{&collect.Result{Objects: []*resource.Object{configMap("a", true)}}})
	// leaving out the ownership stage
	p.Ownership = nil
	_, err := p.Run(context.Background(), snapshot.Meta{})
	// checking if the error names the Ownership stage
	if err == nil || !strings.Contains(err.Error(), "Ownership stage is required") {
		t.Errorf("error %v, want one naming the Ownership stage", err)
	}
}

// check that without a normalizer the managedFields the collector moved out of each manifest are back in the snapshot, as the files had them
func TestManagedFieldsWithoutNormalizer(t *testing.T) {
	// invoking pipeline.New on the normalize case's manifests, which have managedFields, read as files
	p := pipeline.New(collect.FileSource{Dir: "../../testdata/corpus/normalize/input"})
	p.Normalizer = nil
	snap, err := p.Run(context.Background(), snapshot.Meta{ID: "t"})
	if err != nil {
		t.Fatal(err)
	}
	// going through the resources to find the Deployment api, whose file has managedFields
	for _, r := range snap.Resources {
		// checking if its the Deployment api
		if r.Kind == "Deployment" && r.Name == "api" {
			// checking if its manifest has the managedFields and the field managers were left to the normalizer
			if !strings.Contains(r.ManifestJson, `"managedFields":[{`) || !strings.Contains(r.ManifestJson, `"manager":"kube-controller-manager"`) {
				t.Errorf("manifest lost its managedFields: %s", r.ManifestJson)
			}
			if len(r.FieldManagers) != 0 {
				t.Errorf("field managers = %v without a normalizer, want none", r.FieldManagers)
			}
			return
		}
	}
	t.Fatal("Deployment api not in the snapshot")
}

// check that a coredns-custom with no labels is listed as AKS's on a cluster classified as AKS and not on one classified as kind
func TestDNSByPlatform(t *testing.T) {
	// going over the two platforms, with whether the profile lists coredns-custom
	for _, tc := range []struct {
		dist platform.Distribution
		want bool
	}{{platform.AKS, true}, {platform.Kind, false}} {
		u := &unstructured.Unstructured{}
		u.SetAPIVersion("v1")
		u.SetKind("ConfigMap")
		u.SetNamespace("kube-system")
		u.SetName("coredns-custom")
		_ = unstructured.SetNestedStringMap(u.Object, map[string]string{"shop.server": "shop.example.com:53 {\n    forward . 10.0.0.2\n}"}, "data")
		p := pipeline.New(fixed{&collect.Result{Objects: []*resource.Object{resource.New(u)}}})
		// a strong signal for the platform, as the probe gives for a node
		p.Platform.Initial = []platform.Signal{{Source: "node", Detail: "node", Distribution: tc.dist, Weight: platform.Strong}}
		snap, err := p.Run(context.Background(), snapshot.Meta{ID: "t"})
		if err != nil {
			t.Fatal(err)
		}
		got := false
		// going over the profile's components for AKS's coredns-custom
		for _, c := range snap.GetInventory().GetProfile().GetComponents() {
			got = got || c.Name == "aks-coredns-custom"
		}
		if got != tc.want {
			t.Errorf("%s: aks-coredns-custom listed %v, want %v (components %v)", tc.dist, got, tc.want, snap.GetInventory().GetProfile().GetComponents())
		}
	}
}

// check that a LoadBalancer Service with AKS's annotations lists AKS's Standard Load Balancer on a cluster classified as AKS and not on one classified as EKS
func TestLoadBalancerByPlatform(t *testing.T) {
	// going over the two platforms, with whether the profile lists aks-standard-load-balancer
	for _, tc := range []struct {
		dist platform.Distribution
		want bool
	}{{platform.AKS, true}, {platform.EKS, false}} {
		u := &unstructured.Unstructured{}
		u.SetAPIVersion("v1")
		u.SetKind("Service")
		u.SetNamespace("shop")
		u.SetName("checkout")
		u.SetAnnotations(map[string]string{"service.beta.kubernetes.io/azure-load-balancer-internal": "true"})
		_ = unstructured.SetNestedField(u.Object, "LoadBalancer", "spec", "type")
		p := pipeline.New(fixed{&collect.Result{Objects: []*resource.Object{resource.New(u)}}})
		// a strong signal for the platform, as the probe gives for a node
		p.Platform.Initial = []platform.Signal{{Source: "node", Detail: "node", Distribution: tc.dist, Weight: platform.Strong}}
		snap, err := p.Run(context.Background(), snapshot.Meta{ID: "t"})
		if err != nil {
			t.Fatal(err)
		}
		got := false
		// going over the profile's components for AKS's Standard Load Balancer
		for _, c := range snap.GetInventory().GetProfile().GetComponents() {
			got = got || c.Name == "aks-standard-load-balancer"
		}
		if got != tc.want {
			t.Errorf("%s: aks-standard-load-balancer listed %v, want %v (components %v)", tc.dist, got, tc.want, snap.GetInventory().GetProfile().GetComponents())
		}
	}
}

// check that a capture from a cluster measures how long a change to a platform's object lasted with the API server's time, and holds every change back when it gave none,
// the machine's clock alone isnt trusted, while a directory of manifests uses the capture's clock
func TestEditAgeByServerTime(t *testing.T) {
	captured := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	// managedCSI builds AKS's managed-csi StorageClass, created 30 days before the capture, with an annotation kubectl set on it 10 days before
	managedCSI := func() *resource.Object {
		u := &unstructured.Unstructured{}
		u.SetAPIVersion("storage.k8s.io/v1")
		u.SetKind("StorageClass")
		u.SetName("managed-csi")
		u.SetLabels(map[string]string{"kubernetes.azure.com/managedby": "aks"})
		u.SetAnnotations(map[string]string{"acme.io/tier": "gold"})
		u.Object["provisioner"] = "disk.csi.azure.com"
		u.SetCreationTimestamp(metav1.NewTime(captured.Add(-30 * 24 * time.Hour)))
		create, edit := metav1.NewTime(captured.Add(-30*24*time.Hour)), metav1.NewTime(captured.Add(-10*24*time.Hour))
		u.SetManagedFields([]metav1.ManagedFieldsEntry{
			{Manager: "kubectl-create", Operation: metav1.ManagedFieldsOperationUpdate, Time: &create, FieldsType: "FieldsV1", FieldsV1: metav1.NewFieldsV1(`{"f:provisioner":{}}`)},
			{Manager: "kubectl-annotate", Operation: metav1.ManagedFieldsOperationUpdate, Time: &edit, FieldsType: "FieldsV1", FieldsV1: metav1.NewFieldsV1(`{"f:metadata":{"f:annotations":{".":{},"f:acme.io/tier":{}}}}`)},
		})
		return resource.New(u)
	}
	for _, tc := range []struct {
		name   string
		res    *collect.Result
		recent bool
	}{
		{"from a cluster, with its time", &collect.Result{Live: true, ServerTime: captured}, false},
		{"from a cluster that gave no time", &collect.Result{Live: true}, true},
		{"from a directory", &collect.Result{}, false},
	} {
		tc.res.Objects = []*resource.Object{managedCSI()}
		p := pipeline.New(fixed{tc.res})
		p.Platform.Initial = []platform.Signal{{Source: "node", Detail: "node", Distribution: platform.AKS, Weight: platform.Strong}}
		snap, err := p.Run(context.Background(), snapshot.Meta{ID: "t", CapturedAt: captured})
		if err != nil {
			t.Fatal(err)
		}
		var codes []string
		for _, r := range snap.GetResources() {
			for _, f := range r.GetFindings() {
				codes = append(codes, f.GetCode())
			}
		}
		if got := slices.Contains(codes, "PLATFORM_EDIT_RECENT"); got != tc.recent {
			t.Errorf("%s: held %v, want %v, findings %v", tc.name, got, tc.recent, codes)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

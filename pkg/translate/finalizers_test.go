// tests cloud controller finalizers and their sibling keys, each handled the same way: removed and said going to another cloud, kept within one

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// cloudFinalizers are the cloud controller finalizers of the cloud keys catalog, by the platform whose controllers write them
// Karpenter's own karpenter.sh/termination is written on EKS and AKS alike, so its tested apart
var cloudFinalizers = map[platform.Distribution][]string{
	platform.EKS: {
		"accesslogpolicy.k8s.aws/resources", "aga.k8s.aws/resources", "application-networking.k8s.aws/iam-auth-policy",
		"elbv2.k8s.aws/resources", "gateway.k8s.aws/gatewayclass", "gateway.k8s.aws/listenerruleconfigurations",
		"gateway.k8s.aws/loadbalancerconfigurations", "gateway.k8s.aws/resources", "gateway.k8s.aws/targetgroupconfigurations",
		"ingress.k8s.aws/resources", "karpenter.k8s.aws/termination", "service.k8s.aws/resources", "serviceexport.k8s.aws/resources",
		"serviceimport.k8s.aws/resource", "servicenetwork.k8s.aws/resources", "vpcassociationpolicies.application-networking.k8s.aws/resources",
		"grpcroute.k8s.aws/resources", "httproute.k8s.aws/resources", "tlsroute.k8s.aws/resources", "networking.k8s.aws/resource-cleanup",
		"service.ki8s.aws/resources", "service.eks.amazonaws.com/resources",
	},
	platform.AKS: {"karpenter.azure.com/termination", "servicegateway.azure.com/pod-cleanup", "servicegateway.azure.com/service-cleanup"},
	platform.GKE: {
		"multiproject.networking.gke.io/ccm-cleanup", "filestore.csi.storage.gke.io/lock-release", "multiproject.networking.gke.io/neg-cleanup",
		"multishare.filestore.csi.storage.gke.io/resource-cleanup-protection", "networking.gke.io/gnp-controller",
		"networking.gke.io/ingress-finalizer", "networking.gke.io/ingress-finalizer-V2", "networking.gke.io/neg-finalizer",
		"networking.gke.io/negbinding-cleanup", "networking.gke.io/service-attachment-finalizer", "accelerator.gke.io/slice-finalizer",
		"serviceexport.net.gke.io",
	},
}

// withFinalizers builds a ConfigMap shop/web carrying the finalizers given and Kubernetes' own foregroundDeletion
func withFinalizers(t *testing.T, fins ...string) *unstructured.Unstructured {
	t.Helper()
	o := u(t, "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: web, namespace: shop}")
	o.SetFinalizers(append(fins, "foregroundDeletion"))
	return o
}

// check that every cloud controller finalizer is removed going to another cloud, each with its own line in the README naming the object, the finalizer and why, and Kubernetes' own stays
func TestCloudFinalizersRemovedAcrossClouds(t *testing.T) {
	m := load(t)
	for from, fins := range cloudFinalizers {
		for _, to := range []platform.Distribution{platform.EKS, platform.AKS, platform.GKE} {
			if to == from {
				continue
			}
			r, err := Translate([]*unstructured.Unstructured{withFinalizers(t, fins...)}, from, to, m, nil, Source{})
			if err != nil {
				t.Fatal(err)
			}
			p := patchFor(r, "ConfigMap", "web")
			// checking if only foregroundDeletion is left
			if p == nil || opAt(p, "/metadata/finalizers") == nil || len(opAt(p, "/metadata/finalizers").Value.([]any)) != 1 || opAt(p, "/metadata/finalizers").Value.([]any)[0] != "foregroundDeletion" {
				t.Fatalf("%s to %s: %+v", from, to, p)
			}
			doc := readme(r)
			// checking if the README has the object and a line for each finalizer, saying why
			if !strings.Contains(doc, "**ConfigMap shop/web**") {
				t.Errorf("%s to %s: README doesn't name the object:\n%s", from, to, doc)
			}
			for _, f := range fins {
				if !strings.Contains(doc, "finalizer "+f+" removed: only "+m.For(from).Name+" controllers write it, and no "+m.For(to).Name+" controller would remove it") {
					t.Errorf("%s to %s: README doesn't say %s was removed and why", from, to, f)
				}
			}
		}
	}
}

// check that within one cloud, with a target profile, every one of its controller finalizers stays
func TestCloudFinalizersKeptWithinCloud(t *testing.T) {
	m := load(t)
	for d, fins := range cloudFinalizers {
		r, err := Translate([]*unstructured.Unstructured{withFinalizers(t, fins...)}, d, d, m, nil, Source{Profile: profile(t, "target:\n  platform: "+string(d)+"\n")})
		if err != nil {
			t.Fatal(err)
		}
		// checking if the object was touched
		if p := patchFor(r, "ConfigMap", "web"); p != nil {
			t.Errorf("%s to %s: %+v", d, d, p)
		}
	}
}

// check that Karpenter's own finalizer stays going between EKS and AKS, whose controllers both write it, and goes to GKE
func TestKarpenterFinalizerShared(t *testing.T) {
	m := load(t)
	r, err := Translate([]*unstructured.Unstructured{withFinalizers(t, "karpenter.sh/termination")}, platform.EKS, platform.AKS, m, nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if p := patchFor(r, "ConfigMap", "web"); p != nil {
		t.Errorf("EKS to AKS: %+v", p)
	}
	r, err = Translate([]*unstructured.Unstructured{withFinalizers(t, "karpenter.sh/termination")}, platform.AKS, platform.GKE, m, nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readme(r), "finalizer karpenter.sh/termination removed: only AKS and EKS controllers write it") {
		t.Errorf("AKS to GKE:\n%s", readme(r))
	}
}

// check that GKE's sibling keys are handled alike: both legacy Service classes become the target's class with their exposure, and both static IP annotations go with the same reason
func TestGKESiblingKeysAlike(t *testing.T) {
	m := load(t)
	for cls, scheme := range map[string]string{
		"networking.gke.io/l4-regional-external-legacy": "internet-facing",
		"networking.gke.io/l4-regional-internal-legacy": "internal",
	} {
		r, err := Translate([]*unstructured.Unstructured{u(t, "apiVersion: v1\nkind: Service\nmetadata: {name: web, namespace: shop}\nspec: {type: LoadBalancer, loadBalancerClass: "+cls+", ports: [{port: 80}]}")}, platform.GKE, platform.EKS, m, []Decision{{Feature: LoadBalancerClassFeature, Choose: "auto-mode"}}, Source{})
		if err != nil {
			t.Fatal(err)
		}
		p := patchFor(r, "Service", "web")
		// checking if the class moved to EKS's and the exposure was kept
		if p == nil || opAt(p, "/spec/loadBalancerClass") == nil || opAt(p, "/metadata/annotations/service.beta.kubernetes.io~1aws-load-balancer-scheme") == nil ||
			opAt(p, "/metadata/annotations/service.beta.kubernetes.io~1aws-load-balancer-scheme").Value != scheme {
			t.Errorf("%s: %+v", cls, p)
		}
	}
	for _, a := range []string{"kubernetes.io/ingress.global-static-ip-name", "kubernetes.io/ingress.regional-static-ip-name"} {
		// checking if the capability map says the annotation is GKE's Ingress annotation
		if owners := m.IngressAnnotationOwners(a); len(owners) != 1 || owners[0] != platform.GKE {
			t.Errorf("%s belongs to %v, want GKE", a, owners)
		}
		r, err := Translate([]*unstructured.Unstructured{u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: web, namespace: shop, annotations: {"+a+": shop-ip}}\nspec: {rules: [{host: shop.acme.com}]}")}, platform.GKE, platform.EKS, m, nil, gkeIngressOn)
		if err != nil {
			t.Fatal(err)
		}
		p := patchFor(r, "Ingress", "web")
		// checking if the annotation is removed and said dropped, the class-less Ingress is GKE's and moves to EKS's controller
		if path := "/metadata/annotations/" + strings.ReplaceAll(a, "/", "~1"); p == nil || opAt(p, path) == nil || opAt(p, path).Op != "remove" || !strings.Contains(strings.Join(r.Notes, "\n"), a) {
			t.Errorf("%s: %+v, notes %q", a, p, r.Notes)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

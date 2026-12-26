// tests the platform signals read from manifests, node labels, identity annotations and load balancer annotations, and that two clouds give none

package platform

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// withAnnotations takes an object and annotations and sets them on it
func withAnnotations(o *resource.Object, a map[string]string) *resource.Object {
	o.SetAnnotations(a)
	return o
}

// deployment builds a Deployment whose Pod template has the given spec
func deployment(name string, spec map[string]any) *resource.Object {
	o := obj("apps/v1", "Deployment", "shop", name)
	o.Object["spec"] = map[string]any{"template": map[string]any{"spec": spec}}
	return o
}

// check that each kind of manifest evidence picks its cloud's managed service, and evidence for two clouds gives none and says why
func TestFromManifests(t *testing.T) {
	affinity := map[string]any{"affinity": map[string]any{"nodeAffinity": map[string]any{
		"preferredDuringSchedulingIgnoredDuringExecution": []any{map[string]any{"weight": int64(1), "preference": map[string]any{
			"matchExpressions": []any{map[string]any{"key": "cloud.google.com/gke-spot", "operator": "Exists"}}}}}}}}
	// going over each set of manifests and what it should decide
	for _, c := range []struct {
		name  string
		objs  []*resource.Object
		dist  Distribution
		infra Infrastructure
		conf  Confidence
		note  string
	}{
		{"EKS from a node selector, IRSA and an AWS load balancer (shop-aws-small)", []*resource.Object{
			deployment("web", map[string]any{"nodeSelector": map[string]any{"eks.amazonaws.com/nodegroup": "general"}}),
			withAnnotations(obj("v1", "ServiceAccount", "shop", "web"), map[string]string{"eks.amazonaws.com/role-arn": "arn:aws:iam::111111111111:role/shop-web"}),
			withAnnotations(obj("v1", "Service", "shop", "web"), map[string]string{"service.beta.kubernetes.io/aws-load-balancer-type": "external", "service.beta.kubernetes.io/aws-load-balancer-scheme": "internet-facing"}),
		}, EKS, AWS, MediumConfidence, ""},
		{"EKS from AWS load balancer annotations alone (helm-ingress-nginx-prod)", []*resource.Object{
			withAnnotations(obj("v1", "Service", "ingress-nginx", "ingress-nginx-controller"), map[string]string{"service.beta.kubernetes.io/aws-load-balancer-nlb-target-type": "ip"}),
		}, EKS, AWS, MediumConfidence, ""},
		{"GKE from preferred node affinity", []*resource.Object{deployment("web", affinity)}, GKE, GCP, MediumConfidence, ""},
		{"AKS from workload identity", []*resource.Object{
			withAnnotations(obj("v1", "ServiceAccount", "shop", "web"), map[string]string{"azure.workload.identity/client-id": "00000000-0000-0000-0000-000000000000"}),
		}, AKS, Azure, MediumConfidence, ""},
		{"AWS and Google Cloud together", []*resource.Object{
			deployment("web", map[string]any{"nodeSelector": map[string]any{"eks.amazonaws.com/nodegroup": "general"}}),
			deployment("api", affinity),
		}, Unknown, UnknownInfra, NoConfidence, "the manifests name more than one cloud (AWS, Google Cloud), so no cloud is inferred from them"},
		{"no cloud evidence", []*resource.Object{deployment("web", map[string]any{"nodeSelector": map[string]any{"kubernetes.io/os": "linux"}})},
			Unknown, UnknownInfra, NoConfidence, ""},
	} {
		// invoking FromManifests, its defined in manifests.go, and Decide on its signals
		signals, note := FromManifests(c.objs)
		got := Decide(signals)
		if got.Distribution != c.dist || got.Infrastructure != c.infra || got.Confidence != c.conf || note != c.note {
			t.Errorf("%s: got %s/%s %s, note %q, want %s/%s %s, note %q", c.name, got.Distribution, got.Infrastructure, got.Confidence, note, c.dist, c.infra, c.conf, c.note)
		}
	}
}

// check that each kind of evidence is recorded once however many objects show it, naming the first object
func TestFromManifestsOncePerEvidence(t *testing.T) {
	sel := map[string]any{"nodeSelector": map[string]any{"eks.amazonaws.com/nodegroup": "general"}}
	// invoking FromManifests on two Deployments selecting the same label, its defined in manifests.go
	signals, _ := FromManifests([]*resource.Object{deployment("web", sel), deployment("api", sel)})
	if len(signals) != 1 || !strings.Contains(signals[0].Detail, "Deployment shop/web") {
		t.Errorf("signals = %v", signals)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// a Service's load balancer settings that don't carry over are said, its exposure isn't, since that's written for the target
func TestServiceDroppedSettingsSaid(t *testing.T) {
	svc := u(t, `
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: shop
  annotations:
    service.beta.kubernetes.io/aws-load-balancer-scheme: internal
    service.beta.kubernetes.io/aws-load-balancer-ssl-cert: arn:aws:acm:us-east-2:111122223333:certificate/abc
    service.beta.kubernetes.io/aws-load-balancer-healthcheck-path: /healthz
spec: {type: LoadBalancer, ports: [{port: 443}]}`)
	r, err := Translate([]*unstructured.Unstructured{svc}, platform.EKS, platform.AKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	notes := strings.Join(r.Notes, "\n")
	for _, k := range []string{"aws-load-balancer-ssl-cert", "aws-load-balancer-healthcheck-path"} {
		if !strings.Contains(notes, k) {
			t.Errorf("%s isn't said: %s", k, notes)
		}
	}
	if strings.Contains(notes, "aws-load-balancer-scheme") {
		t.Errorf("the exposure annotation is said as dropped, it's written for AKS: %s", notes)
	}
	if strings.Contains(notes, "arn:aws:acm") {
		t.Errorf("the note quotes a value: %s", notes)
	}
}

// podSpecOf gives back a translated Deployment's Pod spec
func podSpecOf(t *testing.T, objs []*unstructured.Unstructured, name string) map[string]any {
	t.Helper()
	d := find(objs, "Deployment", name)
	if d == nil {
		t.Fatalf("no Deployment %s", name)
	}
	spec, _, _ := unstructured.NestedMap(d.Object, "spec", "template", "spec")
	return spec
}

// deployment is a Deployment with the given Pod spec placement, as YAML under spec.template.spec
func deployment(t *testing.T, name, placement string) *unstructured.Unstructured {
	t.Helper()
	return u(t, `
apiVersion: apps/v1
kind: Deployment
metadata: {name: `+name+`, namespace: shop}
spec:
  selector: {matchLabels: {app: `+name+`}}
  template:
    metadata: {labels: {app: `+name+`}}
    spec:
      containers: [{name: app, image: busybox}]
`+placement)
}

// the well-known node labels with the source's own values go, with what to ask for instead, the ones every platform sets alike stay
func TestSourceValuedNodeLabels(t *testing.T) {
	d := deployment(t, "orders", `
      nodeSelector:
        node.kubernetes.io/instance-type: m5.large
        topology.kubernetes.io/zone: us-east-2a
        kubernetes.io/arch: amd64`)
	r, err := Translate([]*unstructured.Unstructured{d}, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	got := translated(t, []*unstructured.Unstructured{d}, platform.EKS, platform.GKE)
	sel := podSpecOf(t, got, "orders")["nodeSelector"].(map[string]any)
	if len(sel) != 1 || sel["kubernetes.io/arch"] != "amd64" {
		t.Errorf("nodeSelector %v, want only kubernetes.io/arch", sel)
	}
	notes := strings.Join(r.Notes, "\n")
	for _, want := range []string{"node.kubernetes.io/instance-type=m5.large", "vCPUs and memory", "topology.kubernetes.io/zone=us-east-2a", "one of the target's zones"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes don't say %q: %s", want, notes)
		}
	}
}

// a nodeAffinity's expressions get the nodeSelector's rules: a pool key moves to the target's, a spot label becomes the target's with its toleration, a label with the source's values goes
func TestNodeAffinityTranslated(t *testing.T) {
	d := deployment(t, "orders", `
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
            - matchExpressions:
              - {key: eks.amazonaws.com/nodegroup, operator: In, values: [batch, web]}
              - {key: kubernetes.io/arch, operator: In, values: [amd64]}
          preferredDuringSchedulingIgnoredDuringExecution:
          - weight: 50
            preference:
              matchExpressions:
              - {key: eks.amazonaws.com/capacityType, operator: In, values: [SPOT]}
          - weight: 10
            preference:
              matchExpressions:
              - {key: topology.kubernetes.io/zone, operator: In, values: [us-east-2a]}`)
	got := translated(t, []*unstructured.Unstructured{d}, platform.EKS, platform.AKS)
	spec := podSpecOf(t, got, "orders")
	na := spec["affinity"].(map[string]any)["nodeAffinity"].(map[string]any)
	req := na["requiredDuringSchedulingIgnoredDuringExecution"].(map[string]any)["nodeSelectorTerms"].([]any)[0].(map[string]any)["matchExpressions"].([]any)
	if k := req[0].(map[string]any)["key"]; k != "kubernetes.azure.com/agentpool" {
		t.Errorf("pool key %v", k)
	}
	if v := req[0].(map[string]any)["values"].([]any); len(v) != 2 || v[0] != "batch" || v[1] != "web" {
		t.Errorf("pool values %v", v)
	}
	if k := req[1].(map[string]any)["key"]; k != "kubernetes.io/arch" {
		t.Errorf("arch %v", k)
	}
	prefs := na["preferredDuringSchedulingIgnoredDuringExecution"].([]any)
	if len(prefs) != 1 {
		t.Fatalf("preferences %v, want the zone one gone", prefs)
	}
	e := prefs[0].(map[string]any)["preference"].(map[string]any)["matchExpressions"].([]any)[0].(map[string]any)
	if e["key"] != "kubernetes.azure.com/scalesetpriority" || e["values"].([]any)[0] != "spot" {
		t.Errorf("spot %v", e)
	}
	tols, _ := spec["tolerations"].([]any)
	if len(tols) != 1 || tols[0].(map[string]any)["key"] != "kubernetes.azure.com/scalesetpriority" {
		t.Errorf("tolerations %v, want AKS's spot taint tolerated", tols)
	}
}

// required terms are ORed, so a term left with nothing it asked for would match any node: the requirement as a whole goes, never an empty term, which matches none
// with nothing else under affinity, affinity goes, with a pod anti-affinity beside it, only nodeAffinity does
func TestNodeAffinityRelaxed(t *testing.T) {
	only := deployment(t, "a", `
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
            - matchExpressions:
              - {key: kubernetes.io/arch, operator: In, values: [arm64]}
            - matchExpressions:
              - {key: topology.kubernetes.io/zone, operator: In, values: [us-east-2a]}`)
	beside := deployment(t, "b", `
      affinity:
        podAntiAffinity:
          preferredDuringSchedulingIgnoredDuringExecution:
          - weight: 1
            podAffinityTerm: {topologyKey: kubernetes.io/hostname, labelSelector: {matchLabels: {app: b}}}
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
            - matchExpressions:
              - {key: node.kubernetes.io/instance-type, operator: In, values: [m5.large]}`)
	got := translated(t, []*unstructured.Unstructured{only, beside}, platform.EKS, platform.GKE)
	if a, ok := podSpecOf(t, got, "a")["affinity"]; ok {
		t.Errorf("a's affinity %v, want it gone", a)
	}
	b := podSpecOf(t, got, "b")["affinity"].(map[string]any)
	if _, ok := b["nodeAffinity"]; ok {
		t.Errorf("b's nodeAffinity %v, want it gone", b["nodeAffinity"])
	}
	if _, ok := b["podAntiAffinity"]; !ok {
		t.Error("b's podAntiAffinity is gone")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

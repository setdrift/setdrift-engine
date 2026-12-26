// tests what a translation says about the gaps it leaves, dropped load balancer settings and node placement it relaxes or rewrites

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that a Service's load balancer settings that dont carry over are said, and its exposure isnt, since thats written for the target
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
	// invoking Translate from EKS to AKS, its defined in translate.go
	r, err := Translate([]*unstructured.Unstructured{svc}, platform.EKS, platform.AKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	notes := strings.Join(r.Notes, "\n")
	// checking that each dropped setting is named in the notes
	for _, k := range []string{"aws-load-balancer-ssl-cert", "aws-load-balancer-healthcheck-path"} {
		// checking if this setting is missing
		if !strings.Contains(notes, k) {
			t.Errorf("%s isn't said: %s", k, notes)
		}
	}
	// checking if the exposure annotation is said as dropped
	if strings.Contains(notes, "aws-load-balancer-scheme") {
		t.Errorf("the exposure annotation is said as dropped, it's written for AKS: %s", notes)
	}
	// checking if a note quotes the certificate's value
	if strings.Contains(notes, "arn:aws:acm") {
		t.Errorf("the note quotes a value: %s", notes)
	}
}

// podSpecOf takes translated objects and a Deployment's name and gives back that Deployment's Pod spec
func podSpecOf(t *testing.T, objs []*unstructured.Unstructured, name string) map[string]any {
	t.Helper()
	// invoking find for the Deployment, its defined in roundtrip_test.go
	d := find(objs, "Deployment", name)
	// checking if theres no such Deployment
	if d == nil {
		t.Fatalf("no Deployment %s", name)
	}
	spec, _, _ := unstructured.NestedMap(d.Object, "spec", "template", "spec")
	return spec
}

// deployment takes a name and Pod spec placement YAML and builds a Deployment with that placement under spec.template.spec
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

// check that the well-known node labels with the source's own values go, with what to ask for instead, and the ones every platform sets alike stay
// u-6tb1.metal is in no platform's instance types, so it goes too
func TestSourceValuedNodeLabels(t *testing.T) {
	d := deployment(t, "orders", `
      nodeSelector:
        node.kubernetes.io/instance-type: u-6tb1.metal
        topology.kubernetes.io/zone: us-east-2a
        kubernetes.io/arch: amd64`)
	// invoking Translate for the notes, its defined in translate.go
	r, err := Translate([]*unstructured.Unstructured{d}, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	// invoking translated for the objects kustomize builds from the translation, its defined in roundtrip_test.go
	got := translated(t, []*unstructured.Unstructured{d}, platform.EKS, platform.GKE)
	sel := podSpecOf(t, got, "orders")["nodeSelector"].(map[string]any)
	// checking if only the arch label is left
	if len(sel) != 1 || sel["kubernetes.io/arch"] != "amd64" {
		t.Errorf("nodeSelector %v, want only kubernetes.io/arch", sel)
	}
	notes := strings.Join(r.Notes, "\n")
	// checking that the notes name each removed label and what to ask for instead
	for _, want := range []string{"node.kubernetes.io/instance-type=u-6tb1.metal", "vCPUs and memory", "topology.kubernetes.io/zone=us-east-2a", "one of the target's zones"} {
		// checking if this is missing
		if !strings.Contains(notes, want) {
			t.Errorf("notes don't say %q: %s", want, notes)
		}
	}
}

// check that a nodeAffinity's expressions get the nodeSelector's rules
// a pool key moves to the target's, a spot label becomes the target's with its toleration, and a label with the source's values goes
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
	// checking if the pool key became AKS's
	if k := req[0].(map[string]any)["key"]; k != "kubernetes.azure.com/agentpool" {
		t.Errorf("pool key %v", k)
	}
	// checking if the pool values stayed
	if v := req[0].(map[string]any)["values"].([]any); len(v) != 2 || v[0] != "batch" || v[1] != "web" {
		t.Errorf("pool values %v", v)
	}
	// checking if the arch expression stayed
	if k := req[1].(map[string]any)["key"]; k != "kubernetes.io/arch" {
		t.Errorf("arch %v", k)
	}
	prefs := na["preferredDuringSchedulingIgnoredDuringExecution"].([]any)
	// checking if the zone preference is gone
	if len(prefs) != 1 {
		t.Fatalf("preferences %v, want the zone one gone", prefs)
	}
	e := prefs[0].(map[string]any)["preference"].(map[string]any)["matchExpressions"].([]any)[0].(map[string]any)
	// checking if the spot preference became AKS's spot label
	if e["key"] != "kubernetes.azure.com/priority" || e["values"].([]any)[0] != "spot" {
		t.Errorf("spot %v", e)
	}
	tols, _ := spec["tolerations"].([]any)
	// checking if AKS's spot taint is tolerated
	if len(tols) != 1 || tols[0].(map[string]any)["key"] != "kubernetes.azure.com/scalesetpriority" {
		t.Errorf("tolerations %v, want AKS's spot taint tolerated", tols)
	}
}

// check that both of AKS's spot labels are read, the recommended priority and the deprecated scalesetpriority, and become GKE's with its toleration
func TestAKSSpotLabelsRead(t *testing.T) {
	for _, key := range []string{"kubernetes.azure.com/priority", "kubernetes.azure.com/scalesetpriority"} {
		d := deployment(t, "orders", `
      nodeSelector:
        `+key+`: spot`)
		spec := podSpecOf(t, translated(t, []*unstructured.Unstructured{d}, platform.AKS, platform.GKE), "orders")
		sel, _ := spec["nodeSelector"].(map[string]any)
		// checking if the selector became GKE's spot label and nothing else
		if len(sel) != 1 || sel["cloud.google.com/gke-spot"] != "true" {
			t.Errorf("%s: selector %v, want cloud.google.com/gke-spot=true", key, sel)
		}
		tols, _ := spec["tolerations"].([]any)
		// checking if GKE's spot taint is tolerated
		if len(tols) != 1 || tols[0].(map[string]any)["key"] != "cloud.google.com/gke-spot" {
			t.Errorf("%s: tolerations %v, want GKE's spot taint tolerated", key, tols)
		}
	}
}

// check that when one of the ORed required terms is left asking for no label, the requirement goes with all its terms, since that term would match any node and an empty term matches none
// check that with no other affinity beside it the affinity goes, and with a pod anti-affinity beside it only nodeAffinity does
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
              - {key: node.kubernetes.io/instance-type, operator: In, values: [u-6tb1.metal]}`)
	got := translated(t, []*unstructured.Unstructured{only, beside}, platform.EKS, platform.GKE)
	// checking if a's affinity is still there
	if a, ok := podSpecOf(t, got, "a")["affinity"]; ok {
		t.Errorf("a's affinity %v, want it gone", a)
	}
	b := podSpecOf(t, got, "b")["affinity"].(map[string]any)
	// checking if b's nodeAffinity is still there
	if _, ok := b["nodeAffinity"]; ok {
		t.Errorf("b's nodeAffinity %v, want it gone", b["nodeAffinity"])
	}
	// checking if b's podAntiAffinity is gone
	if _, ok := b["podAntiAffinity"]; !ok {
		t.Error("b's podAntiAffinity is gone")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

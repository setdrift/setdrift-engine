// tests that a GPU count node label becomes the target's, with nodes without GPUs said the way the target marks them

package translate

import (
	"fmt"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// gpuExprs takes the source, the target and a Deployment's node affinity expressions, translates it and gives back its required expressions and the notes
func gpuExprs(t *testing.T, from, to platform.Distribution, exprs string) ([]any, string) {
	t.Helper()
	d := deployment(t, "web", `
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
            - matchExpressions:
`+exprs)
	r, err := Translate([]*unstructured.Unstructured{d}, from, to, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	spec := podSpecOf(t, translated(t, []*unstructured.Unstructured{d}, from, to), "web")
	aff, _ := spec["affinity"].(map[string]any)
	if aff == nil {
		t.Fatalf("the node affinity went: notes %v", r.Notes)
	}
	terms := aff["nodeAffinity"].(map[string]any)["requiredDuringSchedulingIgnoredDuringExecution"].(map[string]any)["nodeSelectorTerms"].([]any)
	return terms[0].(map[string]any)["matchExpressions"].([]any), strings.Join(r.Notes, "\n")
}

// check that EKS Karpenter's GPU count becomes AKS's, a no-GPU DoesNotExist becoming In 0 since AKS sets 0 on nodes without GPUs, and a count staying as it is
func TestGPUCountToAKS(t *testing.T) {
	exprs, notes := gpuExprs(t, platform.EKS, platform.AKS, `              - {key: karpenter.k8s.aws/instance-gpu-count, operator: DoesNotExist}
              - {key: karpenter.k8s.aws/instance-gpu-count, operator: Lt, values: ["3"]}`)
	if len(exprs) != 2 {
		t.Fatalf("expressions %v", exprs)
	}
	none, few := exprs[0].(map[string]any), exprs[1].(map[string]any)
	if none["key"] != "karpenter.azure.com/sku-gpu-count" || none["operator"] != "In" || len(none["values"].([]any)) != 1 || none["values"].([]any)[0] != "0" {
		t.Errorf("no GPUs must be sku-gpu-count In 0 on AKS: %v", none)
	}
	if few["key"] != "karpenter.azure.com/sku-gpu-count" || few["operator"] != "Lt" || few["values"].([]any)[0] != "3" {
		t.Errorf("a count must keep its operator and value: %v", few)
	}
	if strings.Contains(notes, "gpu-count") {
		t.Errorf("a mapped GPU count is no relaxed placement: %s", notes)
	}
}

// check that a no-GPU DoesNotExist for AKS also asks for nodes without the label, since AKS's node pools outside node auto-provisioning leave it off
// with only In 0 the Pods would stay Pending on a cluster without node auto-provisioning
func TestGPUCountToAKSWithoutNAP(t *testing.T) {
	d := deployment(t, "web", `
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
            - matchExpressions:
              - {key: karpenter.k8s.aws/instance-gpu-count, operator: DoesNotExist}
              - {key: kubernetes.io/arch, operator: In, values: [amd64]}
          preferredDuringSchedulingIgnoredDuringExecution:
          - weight: 10
            preference:
              matchExpressions:
              - {key: karpenter.k8s.aws/instance-gpu-count, operator: DoesNotExist}`)
	spec := podSpecOf(t, translated(t, []*unstructured.Unstructured{d}, platform.EKS, platform.AKS), "web")
	na := spec["affinity"].(map[string]any)["nodeAffinity"].(map[string]any)
	terms := na["requiredDuringSchedulingIgnoredDuringExecution"].(map[string]any)["nodeSelectorTerms"].([]any)
	if len(terms) != 2 {
		t.Fatalf("want the term twice, In 0 and DoesNotExist: %v", terms)
	}
	for i, op := range []string{"In", "DoesNotExist"} {
		exprs := terms[i].(map[string]any)["matchExpressions"].([]any)
		gpu := exprs[0].(map[string]any)
		if gpu["key"] != "karpenter.azure.com/sku-gpu-count" || gpu["operator"] != op {
			t.Errorf("term %d: %v, want sku-gpu-count %s", i, gpu, op)
		}
		// the DoesNotExist term is a node pool's node, and a GPU node pool's leaves the count off too, so AKS's accelerator label keeps those out
		rest := exprs[1:]
		if op == "DoesNotExist" {
			if len(rest) == 0 || fmt.Sprint(rest[0]) != "map[key:kubernetes.azure.com/accelerator operator:DoesNotExist]" {
				t.Errorf("term %d must keep GPU node pools' nodes out: %v", i, exprs)
				continue
			}
			rest = rest[1:]
		}
		if len(rest) != 1 || rest[0].(map[string]any)["key"] != "kubernetes.io/arch" {
			t.Errorf("term %d must keep the term's other expressions: %v", i, exprs)
		}
	}
	prefs := na["preferredDuringSchedulingIgnoredDuringExecution"].([]any)
	if len(prefs) != 2 {
		t.Fatalf("want the preference twice: %v", prefs)
	}
	if e := prefs[1].(map[string]any)["preference"].(map[string]any)["matchExpressions"].([]any)[0].(map[string]any); e["operator"] != "DoesNotExist" {
		t.Errorf("second preference %v, want DoesNotExist", e)
	}
}

// check that the way back, AKS's In 0 becomes EKS's DoesNotExist, on Auto Mode's label, the one an EKS translation writes
func TestGPUCountFromAKS(t *testing.T) {
	exprs, _ := gpuExprs(t, platform.AKS, platform.EKS, `              - {key: karpenter.azure.com/sku-gpu-count, operator: In, values: ["0"]}`)
	e := exprs[0].(map[string]any)
	if _, has := e["values"]; e["key"] != "eks.amazonaws.com/instance-gpu-count" || e["operator"] != "DoesNotExist" || has {
		t.Errorf("no GPUs must be instance-gpu-count DoesNotExist on EKS: %v", e)
	}
}

// check that GKE's GPU count is mapped too, left off nodes without GPUs as on EKS, so EKS's DoesNotExist stays one and AKS's In 0 becomes one
func TestGPUCountToGKE(t *testing.T) {
	exprs, _ := gpuExprs(t, platform.EKS, platform.GKE, `              - {key: karpenter.k8s.aws/instance-gpu-count, operator: DoesNotExist}`)
	if e := exprs[0].(map[string]any); e["key"] != "cloud.google.com/gke-accelerator-count" || e["operator"] != "DoesNotExist" {
		t.Errorf("no GPUs must be gke-accelerator-count DoesNotExist on GKE: %v", e)
	}
	exprs, _ = gpuExprs(t, platform.AKS, platform.GKE, `              - {key: karpenter.azure.com/sku-gpu-count, operator: In, values: ["0"]}`)
	if e := exprs[0].(map[string]any); e["key"] != "cloud.google.com/gke-accelerator-count" || e["operator"] != "DoesNotExist" {
		t.Errorf("AKS's In 0 must be DoesNotExist on GKE: %v", e)
	}
}

// check that a GKE nodeSelector on the GPU count becomes AKS's with the same count
func TestGPUCountFromGKE(t *testing.T) {
	d := deployment(t, "web", `
      nodeSelector:
        cloud.google.com/gke-accelerator-count: "2"`)
	sel, _ := podSpecOf(t, translated(t, []*unstructured.Unstructured{d}, platform.GKE, platform.AKS), "web")["nodeSelector"].(map[string]any)
	if len(sel) != 1 || sel["karpenter.azure.com/sku-gpu-count"] != "2" {
		t.Errorf("nodeSelector %v, want karpenter.azure.com/sku-gpu-count: 2", sel)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

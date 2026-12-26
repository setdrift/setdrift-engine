// tests that a toleration of the source's GPU taint becomes one of the target's, the way a spot one does

package translate

import (
	"reflect"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// gpuTolerations takes the source, the target and a Deployment's tolerations, translates it and gives back its tolerations and the patch's reasons
func gpuTolerations(t *testing.T, from, to platform.Distribution, tols string) ([]any, string) {
	t.Helper()
	d := deployment(t, "trainer", `
      tolerations:
`+tols)
	r, err := Translate([]*unstructured.Unstructured{d}, from, to, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	why := ""
	// checking if theres a patch for the Deployment, if so its reasons are given back
	if p := patchFor(r, "Deployment", "trainer"); p != nil {
		why = strings.Join(p.Why, "\n")
	}
	got, _ := podSpecOf(t, translated(t, []*unstructured.Unstructured{d}, from, to), "trainer")["tolerations"].([]any)
	return got, why
}

// check that each GPU taint toleration becomes the target's, other tolerations staying beside it, with a reason naming both taints
func TestGPUTolerationTranslated(t *testing.T) {
	for _, c := range []struct {
		from, to platform.Distribution
		tol      string
		want     map[string]any
		why      string
	}{
		{platform.GKE, platform.AKS, `{key: nvidia.com/gpu, operator: Equal, value: present, effect: NoSchedule}`,
			map[string]any{"key": "sku", "operator": "Equal", "value": "gpu", "effect": "NoSchedule"},
			"toleration for GKE's GPU taint nvidia.com/gpu=present:NoSchedule becomes one for AKS's GPU taint sku=gpu:NoSchedule"},
		{platform.AKS, platform.GKE, `{key: sku, operator: Equal, value: gpu, effect: NoSchedule}`,
			map[string]any{"key": "nvidia.com/gpu", "operator": "Equal", "value": "present", "effect": "NoSchedule"},
			"toleration for AKS's GPU taint sku=gpu:NoSchedule becomes one for GKE's GPU taint nvidia.com/gpu=present:NoSchedule"},
		{platform.EKS, platform.AKS, `{key: nvidia.com/gpu, operator: Exists, effect: NoSchedule}`,
			map[string]any{"key": "sku", "operator": "Equal", "value": "gpu", "effect": "NoSchedule"},
			"toleration for EKS's GPU taint nvidia.com/gpu:NoSchedule becomes one for AKS's GPU taint sku=gpu:NoSchedule"},
		{platform.GKE, platform.EKS, `{key: nvidia.com/gpu, operator: Equal, value: present, effect: NoSchedule}`,
			map[string]any{"key": "nvidia.com/gpu", "operator": "Exists", "effect": "NoSchedule"},
			"toleration for GKE's GPU taint nvidia.com/gpu=present:NoSchedule becomes one for EKS's GPU taint nvidia.com/gpu:NoSchedule"},
	} {
		got, why := gpuTolerations(t, c.from, c.to, `      - {key: dedicated, operator: Equal, value: ml, effect: NoSchedule}
      - `+c.tol)
		other := map[string]any{"key": "dedicated", "operator": "Equal", "value": "ml", "effect": "NoSchedule"}
		// checking if the other toleration stayed and the GPU one became the target's
		if len(got) != 2 || !reflect.DeepEqual(got[0], other) || !reflect.DeepEqual(got[1], c.want) {
			t.Errorf("%s to %s: tolerations %v, want %v and %v", c.from, c.to, got, other, c.want)
		}
		// checking if the reason names both taints
		if !strings.Contains(why, c.why) {
			t.Errorf("%s to %s: reasons %q, want %q", c.from, c.to, why, c.why)
		}
	}
}

// check that a toleration that tolerates the target's GPU taint too stays as it is, like an Exists on nvidia.com/gpu from EKS to GKE
func TestGPUTolerationKept(t *testing.T) {
	for _, c := range []struct {
		from, to platform.Distribution
		tol      string
	}{
		{platform.EKS, platform.GKE, `{key: nvidia.com/gpu, operator: Exists, effect: NoSchedule}`},
		{platform.EKS, platform.GKE, `{key: nvidia.com/gpu, operator: Exists}`},
		{platform.GKE, platform.AKS, `{operator: Exists}`},
	} {
		got, why := gpuTolerations(t, c.from, c.to, "      - "+c.tol)
		// checking if the toleration is the only one and no reason mentions a GPU taint
		if len(got) != 1 || strings.Contains(why, "GPU taint") {
			t.Errorf("%s to %s: %s became %v, reasons %q, want it kept", c.from, c.to, c.tol, got, why)
		}
	}
}

// check that the target's GPU taint is tolerated once when a toleration for it is already there beside the source's
func TestGPUTolerationNotDoubled(t *testing.T) {
	got, _ := gpuTolerations(t, platform.GKE, platform.AKS, `      - {key: nvidia.com/gpu, operator: Equal, value: present, effect: NoSchedule}
      - {key: sku, operator: Equal, value: gpu, effect: NoSchedule}`)
	want := map[string]any{"key": "sku", "operator": "Equal", "value": "gpu", "effect": "NoSchedule"}
	// checking if only the target's toleration is left
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("tolerations %v, want only %v", got, want)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests that a toleration of another platform's taint is never removed without a reason

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that a toleration of AKS's spot taint, with no spot label asked for, goes from a Deployment with a reason naming the taint
func TestForeignTolerationSaid(t *testing.T) {
	d := deployment(t, "web", `
      tolerations:
      - {key: kubernetes.azure.com/scalesetpriority, operator: Equal, value: spot, effect: NoSchedule}
`)
	r, err := Translate([]*unstructured.Unstructured{d}, platform.AKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "Deployment", "web")
	// checking if the toleration went and the reason says why
	if p == nil || !strings.Contains(strings.Join(p.Why, "\n"), "toleration for AKS's taint kubernetes.azure.com/scalesetpriority removed: no GKE node carries it") {
		t.Errorf("%+v", p)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

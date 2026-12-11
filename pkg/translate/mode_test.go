// tests the translation's mode: match by default and recorded, the planned modes refused, and a decision asked again in another mode

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that no mode is match, and the planned and unknown ones are refused, naming match
func TestModeChecked(t *testing.T) {
	objs := []*unstructured.Unstructured{u(t, "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a, namespace: shop}")}
	r, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil || r.Mode != ModeMatch {
		t.Fatalf("mode %q, %v", r.Mode, err)
	}
	for mode, want := range map[string]string{ModeTargetDefaults: "is planned and not built yet", ModeSourceFloor: "is planned and not built yet", "closest": `mode "closest" isn't one`} {
		if _, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{Mode: mode}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", mode, err)
		}
	}
}

// check that match leaves a decision's basis as earlier versions wrote it, so their choices carry over, and another mode asks again
func TestModeInDecisionBasis(t *testing.T) {
	d := Decision{Feature: "exposure/shop/web", Options: []string{"internal", "external"}, Basis: "abc123"}
	earlier := map[string]Decision{d.Feature: {Feature: d.Feature, Choose: "internal", Basis: "abc123"}}
	match := &translator{mode: ModeMatch, chosen: earlier, r: &Result{}}
	if got := match.decide(d); got != "internal" {
		t.Errorf("match: %q, want the earlier choice", got)
	}
	other := &translator{mode: ModeSourceFloor, chosen: earlier, r: &Result{}}
	if got := other.decide(d); got != "" || other.r.Decisions[0].Previous != "internal" {
		t.Errorf("source-floor: %q %+v, want it asked again", got, other.r.Decisions[0])
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

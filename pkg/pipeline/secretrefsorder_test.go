// tests that the Secrets the objects name are found after the redactor ran, so a value the redactor takes out never reaches the inventory

package pipeline_test

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/pipeline"
	"setdrift.io/setdrift-engine/pkg/resource"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// renamer is a redactor that renames every secretKeyRef to after-redact, so the inventory tells if it ran first
type renamer struct{}

// Name names the stage, so renamer satisfies resource.Stage
func (renamer) Name() string { return "renamer" }

// Process renames the secretKeyRef of each container's env
func (renamer) Process(_ context.Context, objs []*resource.Object) ([]*resource.Object, []*snapshotv1alpha1.Finding, error) {
	for _, o := range objs {
		cs, _, _ := unstructured.NestedSlice(o.Object, "spec", "containers")
		for _, c := range cs {
			env, _ := c.(map[string]any)["env"].([]any)
			for _, e := range env {
				if ref, ok := e.(map[string]any)["valueFrom"].(map[string]any)["secretKeyRef"].(map[string]any); ok {
					ref["name"] = "after-redact"
				}
			}
		}
		_ = unstructured.SetNestedSlice(o.Object, cs, "spec", "containers")
	}
	return objs, nil, nil
}

// check that the inventory's SecretReferences are found from what the redactor gives back, not what the collector read
func TestRedactorBeforeSecretReferences(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Pod",
		"metadata": map[string]any{"namespace": "shop", "name": "web"},
		"spec": map[string]any{"containers": []any{map[string]any{"name": "web", "image": "shop/web:1",
			"env": []any{map[string]any{"name": "DB_PASSWORD", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "before-redact", "key": "password"}}}}}}}}}
	p := pipeline.New(fixed{&collect.Result{Objects: []*resource.Object{resource.New(u)}}})
	p.Redactor = renamer{}
	p.SecretReferences = true
	snap, err := p.Run(context.Background(), snapshot.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	refs := snap.GetInventory().GetSecretReferences()
	if len(refs) != 1 || refs[0].GetName() != "after-redact" {
		t.Errorf("secret references %v, want after-redact, found after the redactor", refs)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

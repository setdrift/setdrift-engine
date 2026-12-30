// tests that OmittedDefaults reads which fields an object sets before any rule drops one

package normalize

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// check that a StatefulSet setting its update strategy to the default's first form isnt said to leave it out
// the first form's rule drops it, before, the next forms then found it gone and named it a default the object leaves out
func TestOmittedDefaultsSeesFieldsBeforeDrops(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apps/v1", "kind": "StatefulSet",
		"metadata": map[string]any{"namespace": "shop", "name": "db"},
		"spec":     map[string]any{"replicas": int64(1), "updateStrategy": map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"partition": int64(0)}}}}}
	var paths []string
	for _, d := range OmittedDefaults(u) {
		paths = append(paths, strings.Join(d.Path, "."))
	}
	got := strings.Join(paths, " ")
	if strings.Contains(got, "spec.updateStrategy") {
		t.Errorf("omitted %s, want spec.updateStrategy counted as set", got)
	}
	// checking one it does leave out is still named, and the object is left as it was
	if !strings.Contains(got, "spec.podManagementPolicy") {
		t.Errorf("omitted %s, want spec.podManagementPolicy", got)
	}
	if _, found, _ := unstructured.NestedMap(u.Object, "spec", "updateStrategy"); !found {
		t.Error("OmittedDefaults changed the object")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

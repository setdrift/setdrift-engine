// tests that what the live object already carries unchanged isnt counted as something the export would break, and that what the export brings still is

package verify

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// karpenterPod takes a name and whether it carries Karpenter's do-not-disrupt annotation, and builds a Pod in shop
func karpenterPod(name string, annotated bool) *unstructured.Unstructured {
	md := map[string]any{"name": name, "namespace": "shop"}
	if annotated {
		md["annotations"] = map[string]any{"karpenter.sh/do-not-disrupt": "true"}
	}
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": md,
		"spec": map[string]any{"containers": []any{map[string]any{"name": "a", "image": "b"}}}}}
}

// podRepo takes Pod names and writes a cluster's directory listing each as a Pod carrying Karpenter's annotation, and gives back the cluster's directory
func podRepo(t *testing.T, names ...string) string {
	t.Helper()
	files := map[string]string{"clusters/c/kustomization.yaml": kustomization("namespaces/shop")}
	var listed []string
	for _, n := range names {
		files["clusters/c/namespaces/shop/pod/"+n+".yaml"] = "apiVersion: v1\nkind: Pod\nmetadata: {name: " + n + ", namespace: shop, annotations: {karpenter.sh/do-not-disrupt: \"true\"}}\nspec: {containers: [{name: a, image: b}]}\n"
		listed = append(listed, "pod/"+n+".yaml")
	}
	files["clusters/c/namespaces/shop/kustomization.yaml"] = kustomization(listed...)
	return filepath.Join(writeRepo(t, files), "clusters", "c")
}

// check that a GKE Pod already carrying Karpenter's annotation, restored unchanged, passes with a note, as the GKE e2e restore does
func TestMisfitAlreadyThereIsANote(t *testing.T) {
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	cluster := fakeCluster{live: map[string]*unstructured.Unstructured{"scratch-user": karpenterPod("scratch-user", true)}}
	report, err := DryRunVerifier{Cluster: cluster, Mapper: mapper(), Target: platform.GKE, Capability: m}.Verify(context.Background(), podRepo(t, "scratch-user"))
	if err != nil {
		t.Fatal(err)
	}
	if !report.Passed() || report.Clean != 1 || len(report.Diffs) != 0 {
		t.Errorf("an annotation already on the live object, unchanged, must not fail the run: clean %d, diffs %+v", report.Clean, report.Diffs)
	}
	if len(report.AlreadyThere) != 1 || report.AlreadyThere[0].Kind != KindAlreadyThere || !strings.Contains(strings.Join(report.AlreadyThere[0].Paths, " "), "karpenter.sh/do-not-disrupt") {
		t.Errorf("the annotation must be noted as already there: %+v", report.AlreadyThere)
	}
}

// check that the same annotation still fails the run when the export brings it, new on a live Pod or on a Pod not in the cluster yet
func TestMisfitTheExportBringsStillFails(t *testing.T) {
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	cluster := fakeCluster{
		live:    map[string]*unstructured.Unstructured{"added": karpenterPod("added", false)},
		results: map[string]*unstructured.Unstructured{"added": karpenterPod("added", true)},
	}
	report, err := DryRunVerifier{Cluster: cluster, Mapper: mapper(), Target: platform.GKE, Capability: m}.Verify(context.Background(), podRepo(t, "added", "fresh"))
	if err != nil {
		t.Fatal(err)
	}
	if report.Passed() || len(report.AlreadyThere) != 0 {
		t.Errorf("an annotation the export brings must fail the run and not be noted as already there: already %+v", report.AlreadyThere)
	}
	for _, ref := range []string{"Pod shop/added", "Pod shop/fresh"} {
		i := slices.IndexFunc(report.Diffs, func(d Diff) bool { return d.Ref == ref })
		if i < 0 || !strings.Contains(strings.Join(report.Diffs[i].Paths, " "), "karpenter.sh/do-not-disrupt") {
			t.Errorf("%s must be a difference naming the annotation: %+v", ref, report.Diffs)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

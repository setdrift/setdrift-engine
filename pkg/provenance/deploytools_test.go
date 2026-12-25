// tests the provenance of objects each deploy tool applied on kind, scrubbed to their markers and field managers

package provenance

import (
	"cmp"
	"encoding/json"
	"os"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that each deploy tool's object from kind gets its tool's provenance, and the ones only kubectl or a custom field manager wrote stay unmanaged
// testdata/deploy-tools.json holds Deployments acme/shop's web applied by kubectl 1.37.4, Helm 3.22.2 and 4.3.3, Argo CD 3.6.7, Flux 2.10.2,
// kapp 0.66.3, OpenTofu 1.13.12 with the Kubernetes provider 3.6.0 and Pulumi with pulumi-kubernetes 4.35.2, on kind 1.37
// and kapp's app record and change record for its app shop/web, from kapp 0.66.3 on kind 1.37 with the app id set to web-kapp's
// Classify sees one object at a time, so it names kapp's app only on the records, Process also from the app record it collected
func TestDeployTools(t *testing.T) {
	b, err := os.ReadFile("testdata/deploy-tools.json")
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		t.Fatal(err)
	}
	type want struct {
		source  snapshotv1alpha1.Source
		manager string
		// process is the manager Process gives when its not the same as Classify's
		process string
	}
	// each object by namespace/name, how the tool applied it and the provenance it should get
	wants := map[string]want{
		"shop/web-csa":          {snapshotv1alpha1.Source_SOURCE_UNMANAGED, "", ""}, // kubectl apply
		"shop/web-ssa":          {snapshotv1alpha1.Source_SOURCE_UNMANAGED, "", ""}, // kubectl apply --server-side
		"shop/web-create":       {snapshotv1alpha1.Source_SOURCE_UNMANAGED, "", ""}, // kubectl create
		"shop/web-kust":         {snapshotv1alpha1.Source_SOURCE_UNMANAGED, "", ""}, // kubectl apply -k
		"shop/web-ci":           {snapshotv1alpha1.Source_SOURCE_UNMANAGED, "", ""}, // kubectl apply --server-side --field-manager=github-actions
		"shop/web-cicsa":        {snapshotv1alpha1.Source_SOURCE_UNMANAGED, "", ""}, // kubectl apply --field-manager=gitlab-deploy
		"shop/web-helm3":        {snapshotv1alpha1.Source_SOURCE_HELM, "shop/shop3", ""},
		"shop/web-helm4":        {snapshotv1alpha1.Source_SOURCE_HELM, "shop/shop4", ""},
		"shop/web-argo":         {snapshotv1alpha1.Source_SOURCE_ARGO_CD, "shop", ""},
		"argo-ssa/web-fluxhelm": {snapshotv1alpha1.Source_SOURCE_ARGO_CD, "shop-ssa", ""}, // ServerSideApply=true
		"/argo-ssa":             {snapshotv1alpha1.Source_SOURCE_ARGO_CD, "", ""},         // CreateNamespace=true
		"shop/web-flux":         {snapshotv1alpha1.Source_SOURCE_FLUX, "flux-system/shop", ""},
		"shop/web-fluxhelm":     {snapshotv1alpha1.Source_SOURCE_FLUX, "flux-system/shop-helm", ""},
		"shop/web-kapp":         {snapshotv1alpha1.Source_SOURCE_CI_CD, KappManager, "kapp/shop/web"},
		"shop/web":              {snapshotv1alpha1.Source_SOURCE_CI_CD, "kapp/shop/web", ""},  // kapp's app record
		"shop/web-change-ksmzq": {snapshotv1alpha1.Source_SOURCE_CI_CD, "kapp/shop/web", ""},  // kapp's change record
		"shop/web-tf":           {snapshotv1alpha1.Source_SOURCE_CI_CD, TerraformManager, ""}, // kubernetes_deployment_v1
		"shop/web-tf-manifest":  {snapshotv1alpha1.Source_SOURCE_CI_CD, TerraformManager, ""}, // kubernetes_manifest
		"shop/web-pulumi":       {snapshotv1alpha1.Source_SOURCE_CI_CD, PulumiManager, ""},
	}
	seen := 0
	objs := make([]*resource.Object, 0, len(list.Items))
	// going over the objects from kind
	for _, item := range list.Items {
		o := resource.New(&unstructured.Unstructured{Object: item})
		objs = append(objs, o)
		key := o.GetNamespace() + "/" + o.GetName()
		w, ok := wants[key]
		// checking if the object has an expectation, if not the testdata and the test are out of step
		if !ok {
			t.Errorf("%s has no expected provenance", key)
			continue
		}
		seen++
		// invoking Classify, its defined in provenance.go
		got := LabelClassifier{}.Classify(o)
		// checking if the classifier gave the tool's source and manager
		if got.Source != w.source || got.Manager != w.manager {
			t.Errorf("%s: Classify = %s %q, want %s %q", key, got.Source, got.Manager, w.source, w.manager)
		}
	}
	// checking that every expectation had its object
	if seen != len(wants) {
		t.Errorf("checked %d objects, want %d", seen, len(wants))
	}
	// invoking Process to classify the objects together, the way a collection does, its defined in provenance.go
	out, _, err := LabelClassifier{}.Process(t.Context(), objs)
	if err != nil {
		t.Fatal(err)
	}
	// going over what Process gave back, checking each against its expectation
	for _, o := range out {
		key := o.GetNamespace() + "/" + o.GetName()
		w := wants[key]
		manager := cmp.Or(w.process, w.manager)
		// checking if Process gave the tool's source and manager
		if o.Provenance.GetSource() != w.source || o.Provenance.GetManager() != manager {
			t.Errorf("%s: Process = %s %q, want %s %q", key, o.Provenance.GetSource(), o.Provenance.GetManager(), w.source, manager)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

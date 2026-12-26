// tests that a package Crossplane installed as another package's dependency is Crossplane's, and one the user installed stays theirs

package provenance

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/ownership"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that, after the ownership stage reads the Lock, a dependency Provider only Crossplane wrote is Crossplane's, and a dependency Provider applied with kubectl stays the user's
func TestCrossplaneDependencyProvenance(t *testing.T) {
	// mk builds a cluster-scoped Crossplane object with the given fields and field managers
	mk := func(kind, name string, fields map[string]any, managers ...metav1.ManagedFieldsEntry) *resource.Object {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "pkg.crossplane.io/v1", "kind": kind}}
		for k, v := range fields {
			u.Object[k] = v
		}
		u.SetName(name)
		u.SetManagedFields(managers)
		return resource.New(u)
	}
	fields := metav1.NewFieldsV1
	// the resolver's entry owns only spec.package, the crossplane CLI's also owns its revision settings
	crossplane := metav1.ManagedFieldsEntry{Manager: "crossplane", FieldsType: "FieldsV1", FieldsV1: fields(`{"f:spec":{"f:package":{}}}`)}
	xpkgInstall := metav1.ManagedFieldsEntry{Manager: "crossplane", FieldsType: "FieldsV1",
		FieldsV1: fields(`{"f:spec":{"f:package":{},"f:revisionActivationPolicy":{},"f:revisionHistoryLimit":{}}}`)}
	status := metav1.ManagedFieldsEntry{Manager: "crossplane", Subresource: "status", FieldsType: "FieldsV1", FieldsV1: fields(`{"f:status":{"f:conditions":{}}}`)}
	kubectl := metav1.ManagedFieldsEntry{Manager: "kubectl-client-side-apply", FieldsType: "FieldsV1", FieldsV1: fields(`{"f:spec":{"f:package":{}}}`)}
	pkg := func(ref string) map[string]any { return map[string]any{"spec": map[string]any{"package": ref}} }
	lock := mk("Lock", "lock", map[string]any{"packages": []any{
		map[string]any{"name": "provider-aws-s3-f63d1caed87f", "source": "xpkg.crossplane.io/crossplane-contrib/provider-aws-s3",
			"dependencies": []any{map[string]any{"package": "xpkg.crossplane.io/crossplane-contrib/provider-family-aws", "type": "Provider"}}},
		map[string]any{"name": "acme-shop-platform-0123456789ab", "source": "xpkg.crossplane.io/acme/shop-platform",
			"dependencies": []any{map[string]any{"package": "crossplane-contrib/function-patch-and-transform", "type": "Function"}}},
	}}, crossplane)
	family := mk("Provider", "crossplane-contrib-provider-family-aws", pkg("xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.11.0"), crossplane, status)
	// a dependency by digest, with the registry Crossplane added
	fn := mk("Function", "crossplane-contrib-function-patch-and-transform", pkg("xpkg.crossplane.io/crossplane-contrib/function-patch-and-transform@sha256:0123"), crossplane)
	// the same dependency the user applied themselves, and one they changed
	applied := mk("Provider", "provider-family-aws", pkg("xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.11.0"), kubectl, status)
	changed := mk("Provider", "crossplane-contrib-provider-family-aws-edited", pkg("xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.11.0"),
		crossplane, metav1.ManagedFieldsEntry{Manager: "kubectl-edit", FieldsType: "FieldsV1", FieldsV1: fields(`{"f:spec":{"f:revisionHistoryLimit":{}}}`)})
	// a Provider the crossplane CLI's xpkg install wrote, which isnt in the Lock as a dependency
	cli := mk("Provider", "provider-aws-s3", pkg("xpkg.crossplane.io/crossplane-contrib/provider-aws-s3:v2.11.0"), crossplane)
	// the same dependency, installed with the crossplane CLI's xpkg install, which writes as crossplane too, and one with no managedFields
	installed := mk("Provider", "crossplane-contrib-provider-family-aws-installed", pkg("xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.11.0"), xpkgInstall, status)
	bare := mk("Provider", "crossplane-contrib-provider-family-aws-bare", pkg("xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.11.0"))
	// invoking the ownership stage, which reads the Lock and drops it, then the provenance stage
	objs, _, err := ownership.ControllerOwnerResolver{}.Process(context.Background(), []*resource.Object{lock, family, fn, applied, changed, cli, installed, bare})
	if err != nil {
		t.Fatal(err)
	}
	objs, _, err = LabelClassifier{}.Process(context.Background(), objs)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]*snapshotv1alpha1.Provenance{}
	for _, o := range objs {
		got[o.GetName()] = o.Provenance
	}
	// checking if the Lock was dropped and every package kept
	if len(objs) != 7 || got["lock"] != nil {
		t.Fatalf("kept %d objects: %v", len(objs), got)
	}
	for name, want := range map[string]snapshotv1alpha1.Source{
		"crossplane-contrib-provider-family-aws":           snapshotv1alpha1.Source_SOURCE_OPERATOR,
		"crossplane-contrib-function-patch-and-transform":  snapshotv1alpha1.Source_SOURCE_OPERATOR,
		"provider-family-aws":                              snapshotv1alpha1.Source_SOURCE_UNMANAGED,
		"crossplane-contrib-provider-family-aws-edited":    snapshotv1alpha1.Source_SOURCE_UNMANAGED,
		"provider-aws-s3":                                  snapshotv1alpha1.Source_SOURCE_UNMANAGED,
		"crossplane-contrib-provider-family-aws-installed": snapshotv1alpha1.Source_SOURCE_UNMANAGED,
		"crossplane-contrib-provider-family-aws-bare":      snapshotv1alpha1.Source_SOURCE_UNMANAGED,
	} {
		// checking the source, and that Crossplane's are named as its dependencies
		p := got[name]
		if p.GetSource() != want || (want == snapshotv1alpha1.Source_SOURCE_OPERATOR && p.GetManager() != ownership.CrossplaneDependency) {
			t.Errorf("%s: %v %q, want %v", name, p.GetSource(), p.GetManager(), want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests an Object's ref, the capture time in the context and the StatefulSet claim prefixes

package resource

import (
	"context"
	"reflect"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// object builds an Object of the given type, namespace and name for the tests
func object(apiVersion, kind, ns, name string) *Object {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion(apiVersion)
	u.SetKind(kind)
	u.SetNamespace(ns)
	u.SetName(name)
	return New(u)
}

// check that Ref puts the group before the kind only when there is one, and the namespace before the name only when there is one
func TestRef(t *testing.T) {
	// going through a namespaced kind with a group, a cluster-scoped one with a group and a core namespaced one
	for _, c := range []struct {
		o    *Object
		want string
	}{
		{object("apps/v1", "Deployment", "shop", "web"), "apps/Deployment shop/web"},
		{object("rbac.authorization.k8s.io/v1", "ClusterRole", "", "view"), "rbac.authorization.k8s.io/ClusterRole view"},
		{object("v1", "ConfigMap", "shop", "a"), "ConfigMap shop/a"},
	} {
		// invoking Ref and checking if it gives the expected name, its defined in resource.go
		if got := c.o.Ref(); got != c.want {
			t.Errorf("Ref() = %q, want %q", got, c.want)
		}
	}
}

// check that CaptureTime reports no time when none or a zero one was set, and gives back the time that was set
func TestCaptureTime(t *testing.T) {
	// checking if a context with no capture time reports one
	if _, ok := CaptureTime(context.Background()); ok {
		t.Error("CaptureTime on a context without one: ok")
	}
	// checking if a zero capture time counts as set
	if _, ok := CaptureTime(WithCaptureTime(context.Background(), time.Time{})); ok {
		t.Error("a zero capture time counts as set")
	}
	at := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	// checking if the time that was set comes back
	if got, ok := CaptureTime(WithCaptureTime(context.Background(), at)); !ok || !got.Equal(at) {
		t.Errorf("CaptureTime = %v, %v; want %v, true", got, ok, at)
	}
}

// check that a StatefulSet's volume claim template gives the claim prefix mapped to the StatefulSet, and other kinds give no prefix
func TestClaimTemplatePrefixes(t *testing.T) {
	sts := object("apps/v1", "StatefulSet", "shop", "db")
	// giving the StatefulSet one volume claim template named data
	if err := unstructured.SetNestedSlice(sts.Object, []any{map[string]any{"metadata": map[string]any{"name": "data"}}},
		"spec", "volumeClaimTemplates"); err != nil {
		t.Fatal(err)
	}
	// invoking ClaimTemplatePrefixes with the StatefulSet and a ConfigMap, its defined in resource.go
	got := ClaimTemplatePrefixes([]*Object{sts, object("v1", "ConfigMap", "shop", "x")})
	// checking if only the StatefulSet's prefix came back
	if len(got) != 1 || got["shop/data-db-"] != "db" {
		t.Errorf("ClaimTemplatePrefixes = %v, want shop/data-db- -> db", got)
	}
}

// check that CompactManagedFields takes managedFields out of the manifest, GetManagedFields still gives them, and ExpandManagedFields puts back the same manifest
func TestCompactManagedFields(t *testing.T) {
	o := object("apps/v1", "Deployment", "shop", "web")
	at := metav1.NewTime(time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC))
	o.Unstructured.SetManagedFields([]metav1.ManagedFieldsEntry{{
		Manager: "kubectl", Operation: metav1.ManagedFieldsOperationApply, APIVersion: "apps/v1", Time: &at,
		FieldsType: "FieldsV1", FieldsV1: metav1.NewFieldsV1(`{"f:spec":{"f:replicas":{}}}`),
	}})
	want := o.Unstructured.DeepCopy().Object
	read := o.GetManagedFields()

	// invoking CompactManagedFields, its defined in resource.go
	o.CompactManagedFields()
	// checking that the manifest no longer has them and the object still gives the same entries
	if _, ok := o.Object["metadata"].(map[string]any)["managedFields"]; ok {
		t.Error("managedFields still in the manifest")
	}
	if got := o.GetManagedFields(); !reflect.DeepEqual(got, read) {
		t.Errorf("GetManagedFields() = %v, want %v", got, read)
	}
	// checking that a caller changing what it was given leaves the object as it was, as with the manifest
	o.GetManagedFields()[0].Manager = "changed"
	if got := o.GetManagedFields()[0].Manager; got != "kubectl" {
		t.Errorf("manager = %q after changing a copy, want kubectl", got)
	}

	// invoking ExpandManagedFields and checking the manifest is as read
	o.ExpandManagedFields()
	if !reflect.DeepEqual(o.Object, want) {
		t.Errorf("manifest after ExpandManagedFields = %v, want %v", o.Object, want)
	}

	// checking that SetManagedFields(nil) drops them either way
	o.CompactManagedFields()
	o.SetManagedFields(nil)
	if got := o.GetManagedFields(); got != nil {
		t.Errorf("GetManagedFields() = %v after SetManagedFields(nil)", got)
	}
	o.ExpandManagedFields()
	if _, ok := o.Object["metadata"].(map[string]any)["managedFields"]; ok {
		t.Error("managedFields back in the manifest after SetManagedFields(nil)")
	}

	// checking that an object without metadata, or with unreadable managedFields, is left as it is
	bare := New(&unstructured.Unstructured{Object: map[string]any{"kind": "ConfigMap"}})
	bare.CompactManagedFields()
	bad := New(&unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"managedFields": "not a list"}}})
	bad.CompactManagedFields()
	if bad.Object["metadata"].(map[string]any)["managedFields"] != "not a list" {
		t.Error("unreadable managedFields were taken out of the manifest")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

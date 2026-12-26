// tests who created an object and who changed it since, from its managedFields write times

package provenance

import (
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// the fields of a write of content, and of a controller adding only its finalizer
const (
	contentFields   = `{"f:data":{}}`
	finalizerFields = `{"f:metadata":{"f:finalizers":{".":{},"v:\"shop.acme.io/cleanup\"":{}}}}`
)

// the operations of a server-side apply and of any other write
const applyOp, updateOp = metav1.ManagedFieldsOperationApply, metav1.ManagedFieldsOperationUpdate

// mfEntry builds a managedFields entry by manager, with its operation, its last write time in seconds after noon and its fields
func mfEntry(manager string, op metav1.ManagedFieldsOperationType, sec int, fields string) metav1.ManagedFieldsEntry {
	t := metav1.NewTime(time.Date(2026, 12, 25, 12, 0, sec, 0, time.UTC))
	return metav1.ManagedFieldsEntry{Manager: manager, Operation: op, Time: &t, FieldsV1: metav1.NewFieldsV1(fields)}
}

// withWrites sets o's managedFields to the entries, in the order given, the API server's order lists Apply entries first, then by time, then by name
func withWrites(o *resource.Object, entries ...metav1.ManagedFieldsEntry) *resource.Object {
	o.SetManagedFields(entries)
	return o
}

// check that createdBy and changedSince go by write times, not managedFields' order, and leave out writes of only finalizers
func TestCreatedBy(t *testing.T) {
	// cm builds a ConfigMap with the given managedFields entries
	cm := func(entries ...metav1.ManagedFieldsEntry) *resource.Object {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap"}}
		u.SetName("settings")
		u.SetNamespace("shop")
		return withWrites(resource.New(u), entries...)
	}
	acme := func(m string) bool { return m == "acme-installer" || m == "acme-operator" }
	anyone, no := anyManager, noManager
	for _, tc := range []struct {
		name          string
		o             *resource.Object
		creators, own func(string) bool
		creator       string
		changed       []string // changedSince's writers
	}{
		{"one writer", cm(mfEntry("acme-installer", updateOp, 0, contentFields)), anyone, no, "acme-installer", nil},
		{"a later edit", cm(mfEntry("acme-installer", updateOp, 0, contentFields), mfEntry("kubectl-edit", updateOp, 60, contentFields)),
			anyone, no, "acme-installer", []string{"kubectl-edit"}},
		{"a later server-side apply, listed first", cm(mfEntry("kubectl", applyOp, 60, contentFields), mfEntry("acme-installer", updateOp, 0, contentFields)),
			anyone, no, "acme-installer", []string{"kubectl"}},
		{"a write of only a finalizer since", cm(mfEntry("acme-installer", updateOp, 0, contentFields), mfEntry("shop-controller", updateOp, 60, finalizerFields)),
			anyone, no, "acme-installer", nil},
		{"a finalizer added in the creator's second, listed first", cm(mfEntry("aaa-controller", updateOp, 0, finalizerFields), mfEntry("acme-installer", updateOp, 0, contentFields)),
			anyone, no, "acme-installer", nil},
		{"two writers in the same second, in managedFields' order", cm(mfEntry("acme-installer", updateOp, 0, contentFields), mfEntry("kubectl-edit", updateOp, 0, contentFields)),
			anyone, no, "", []string{"kubectl-edit"}},
		{"no write times, in managedFields' order", cm(metav1.ManagedFieldsEntry{Manager: "acme-installer"}, metav1.ManagedFieldsEntry{Manager: "kubectl-edit"}),
			anyone, no, "", []string{"kubectl-edit"}},
		{"a cloud component writing after the creator", cm(mfEntry("acme-installer", updateOp, 0, contentFields), mfEntry("eno-reconciler", updateOp, 60, contentFields)),
			anyone, no, "acme-installer", nil},
		{"a cloud component creating it, then an edit listed first", cm(mfEntry("kubectl", applyOp, 60, contentFields), mfEntry("eno-reconciler", updateOp, 0, contentFields)),
			anyone, no, "eno-reconciler", []string{"kubectl"}},
		{"a creator's own managers in the same second", cm(mfEntry("acme-installer", updateOp, 0, contentFields), mfEntry("acme-operator", updateOp, 0, contentFields), mfEntry("kubectl-edit", updateOp, 60, contentFields)),
			acme, acme, "acme-installer", []string{"acme-operator", "kubectl-edit"}},
		{"a user's object a creator's manager wrote later", cm(mfEntry("kubectl-create", updateOp, 0, contentFields), mfEntry("acme-operator", updateOp, 60, contentFields)),
			acme, acme, "", []string{"acme-operator"}},
	} {
		// invoking createdBy and changedSince, theyre defined in provenance.go
		creator, _ := createdBy(tc.o, tc.creators, tc.own)
		_, changed := changedSince(tc.o, anyManager, noManager)
		// checking if the creator and the writers since are as expected
		if creator != tc.creator || !slices.Equal(changed, tc.changed) {
			t.Errorf("%s: created by %q, changed by %v; want %q, %v", tc.name, creator, changed, tc.creator, tc.changed)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

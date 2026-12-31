// tests what the agent's check of the role syncer finds: a missing role once the install has had time to write it, and a role owned by an earlier binding

package rolesync

import (
	"context"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
)

// check that a role missing beside an old binding is named, a new binding's isn't yet, and a role whose owner's UID isn't the binding's is named
func TestCheckSyncerOwner(t *testing.T) {
	n := Names{Release: "acme", Namespace: "shop"}
	crb := func(age time.Duration, uid string) *rbacv1.ClusterRoleBinding {
		return &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "acme-crds", UID: types.UID(uid), CreationTimestamp: metav1.NewTime(time.Now().Add(-age))}}
	}
	owned := func(uid string) *rbacv1.ClusterRole {
		return &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "acme-crds", Labels: map[string]string{"app.kubernetes.io/managed-by": FieldManager},
			ManagedFields:   []metav1.ManagedFieldsEntry{{Manager: FieldManager, Operation: metav1.ManagedFieldsOperationApply}},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRoleBinding", Name: "acme-crds", UID: types.UID(uid)}}}}
	}
	for _, c := range []struct {
		name    string
		objects []runtime.Object
		want    string
	}{
		{"missing, an old binding", []runtime.Object{crb(time.Hour, "b1")}, "is missing"},
		{"missing, a binding just made", []runtime.Object{crb(time.Minute, "b1")}, ""},
		{"owned by the binding", []runtime.Object{crb(time.Hour, "b1"), owned("b1")}, ""},
		{"owned by an earlier binding", []runtime.Object{crb(time.Hour, "b2"), owned("b1")}, "an earlier ClusterRoleBinding"},
		{"no binding", nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			cs := fake.NewClientset(c.objects...)
			err := CheckSyncer(context.Background(), cs.RbacV1(), cs.BatchV1(), n)
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
}

// check that the last finished run failing is reported, each run having retried once, and a run that passed since, or one still going, clears it
func TestCheckSyncerRuns(t *testing.T) {
	n := Names{Release: "acme", Namespace: "shop"}
	job := func(name string, age time.Duration, done batchv1.JobConditionType) *batchv1.Job {
		j := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop", CreationTimestamp: metav1.NewTime(time.Now().Add(-age)),
			Labels: map[string]string{"app.kubernetes.io/name": "setdrift-role-syncer", "app.kubernetes.io/instance": "acme"}}}
		if done != "" {
			j.Status.Conditions = []batchv1.JobCondition{{Type: done, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"}}
		}
		return j
	}
	for _, c := range []struct {
		name string
		jobs []runtime.Object
		want string
	}{
		{"the last run failed", []runtime.Object{job("a", 2*time.Hour, batchv1.JobComplete), job("b", time.Hour, batchv1.JobFailed)}, "last run failed twice, as BackoffLimitExceeded"},
		{"a run passed since", []runtime.Object{job("a", 2*time.Hour, batchv1.JobFailed), job("b", time.Hour, batchv1.JobComplete)}, ""},
		{"a run still going after a failure", []runtime.Object{job("a", 2*time.Hour, batchv1.JobFailed), job("b", time.Minute, "")}, "last run failed twice"},
		{"another release's failure", []runtime.Object{func() *batchv1.Job {
			j := job("a", time.Hour, batchv1.JobFailed)
			j.Labels["app.kubernetes.io/instance"] = "other"
			return j
		}()}, ""},
		{"no runs", nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			cs := fake.NewClientset(c.jobs...)
			err := CheckSyncer(context.Background(), cs.RbacV1(), cs.BatchV1(), n)
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

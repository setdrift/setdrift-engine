// tests the limits on a retry's lists on a guess, M-4, a cluster with many namespaces and many refused types makes a bounded number of requests
// and what the limits hold back is unread as not tried, an incomplete export, never a refusal and never SECRETS_NOT_LISTED

package collect_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/finding"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// manyRefused makes a cluster of n namespaces and k custom types, each refused across the cluster and in every namespace but allowed's, with core Secrets too, and the rules reviews answered by review
func manyRefused(n, k int, review clienttesting.ReactionFunc, allowed string) (*collect.ClusterCollector, *dynamicfake.FakeDynamicClient) {
	types := []apiType{namespaceType, configMapType, secretType}
	for i := range k {
		types = append(types, apiType{"shop.acme.io/v1", fmt.Sprintf("widgets%d", i), fmt.Sprintf("Widget%d", i), true})
	}
	var objs []*unstructured.Unstructured
	for i := range n {
		objs = append(objs, owned("v1", "Namespace", fmt.Sprintf("ns-%04d", i), fmt.Sprintf("n%d", i), nil))
	}
	disc, dyn := fakeCluster(types, objs...)
	// the access reviews allow reading across the cluster, and lists in allowed, the namespace a Role allows the types in
	grant(dyn, "viewer", "", allowed)
	dyn.PrependReactor("list", "*", func(a clienttesting.Action) (bool, runtime.Object, error) {
		r := a.GetResource()
		if (strings.HasPrefix(r.Resource, "widgets") || r.Resource == "secrets") && (allowed == "" || a.GetNamespace() != allowed) {
			return true, nil, apierrors.NewForbidden(r.GroupResource(), "", errors.New("no"))
		}
		return false, nil, nil
	})
	dyn.PrependReactor("create", "selfsubjectrulesreviews", review)
	return &collect.ClusterCollector{Discovery: disc, Dynamic: dyn}, dyn
}

// calls counts the lists made in a namespace, the retry's, and the rules reviews sent
func calls(dyn *dynamicfake.FakeDynamicClient) (lists, reviews int) {
	for _, a := range dyn.Actions() {
		switch {
		case a.GetVerb() == "list" && a.GetNamespace() != "":
			lists++
		case a.GetVerb() == "create" && a.GetResource().Resource == "selfsubjectrulesreviews":
			reviews++
		}
	}
	return lists, reviews
}

// check that 2,000 namespaces and 100 refused types make a bounded number of requests, whether the rules reviews fail everywhere or answer incomplete everywhere
// and that each type the limits held back is LIST_NOT_TRIED, incomplete, unread as not tried, never LIST_DENIED for those namespaces, and core Secrets with failed reviews never SECRETS_NOT_LISTED
// before, the retry tried every type in every namespace one at a time, 200,000 lists
func TestRetryBounded(t *testing.T) {
	failed := func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewInternalError(errors.New("authorizer down"))
	}
	incompleteReview := func(a clienttesting.Action) (bool, runtime.Object, error) {
		out := a.(clienttesting.CreateAction).GetObject().(*unstructured.Unstructured).DeepCopy()
		_ = unstructured.SetNestedField(out.Object, true, "status", "incomplete")
		return true, out, nil
	}
	for name, c := range map[string]struct {
		review     clienttesting.ReactionFunc
		maxReviews int
	}{
		"reviews fail":       {failed, collect.RetryStreak + 8},
		"reviews incomplete": {incompleteReview, 2000},
	} {
		col, dyn := manyRefused(2000, 100, c.review, "")
		res, err := col.Collect(context.Background())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		lists, reviews := calls(dyn)
		if lists > collect.RetryBudget || reviews > c.maxReviews {
			t.Errorf("%s: %d lists in namespaces and %d rules reviews, want at most %d and %d", name, lists, reviews, collect.RetryBudget, c.maxReviews)
		}
		notTried := 0
		for _, f := range res.Findings {
			switch f.GetCode() {
			case collect.ListNotTried:
				notTried++
			case collect.ListDenied, collect.SecretsNotListed:
				// Secrets with incomplete reviews arent tried at all, the decided EKS wording, so they may say so
				if !(name == "reviews incomplete" && f.GetCode() == collect.SecretsNotListed) {
					t.Errorf("%s: %s = %q, want what wasnt tried never read as refused", name, f.GetCode(), f.GetMessage())
				}
			}
		}
		if notTried == 0 || finding.Of(collect.ListNotTried).Class != finding.Incomplete {
			t.Errorf("%s: %d LIST_NOT_TRIED findings, want the held back types incomplete", name, notTried)
		}
		for _, u := range res.Scope.GetUnread() {
			if strings.HasPrefix(u.GetKind(), "Widget") && u.GetReason() != snapshotv1alpha1.UnreadReason_UNREAD_REASON_NOT_TRIED {
				t.Errorf("%s: %s unread as %v, want not tried", name, u.GetKind(), u.GetReason())
			}
		}
		// checking a type the limits held back in every namespace isnt recorded as listed, no namespace listed it
		for _, l := range res.Scope.GetListed() {
			if strings.HasPrefix(l.GetKind(), "Widget") {
				t.Errorf("%s: %s recorded as listed", name, l.GetKind())
			}
		}
	}
}

// check that a type a Role allows in one namespace past the first refusals is held back once RetryStreak refusals came in a row, and the namespaces left are named as not tried
// and that one allowed before the streak ends it, so the type is read there and tried on
func TestRetryStreak(t *testing.T) {
	failed := func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewInternalError(errors.New("authorizer down"))
	}
	for name, c := range map[string]struct {
		allowed string
		listed  bool
		// the namespaces not tried, and the Widget0 entries unread as not tried, one for the type when its listed nowhere
		notTried, entries int
	}{
		"allowed after the streak": {"ns-0015", false, 30 - collect.RetryStreak, 1},
		"allowed in the streak":    {"ns-0005", true, 30 - 5 - 1 - collect.RetryStreak, 30 - 5 - 1 - collect.RetryStreak},
	} {
		col, _ := manyRefused(30, 1, failed, c.allowed)
		res, err := col.Collect(context.Background())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		listed, entries := false, 0
		for _, l := range res.Scope.GetListed() {
			listed = listed || l.GetKind() == "Widget0"
		}
		for _, u := range res.Scope.GetUnread() {
			if u.GetKind() == "Widget0" && u.GetReason() == snapshotv1alpha1.UnreadReason_UNREAD_REASON_NOT_TRIED {
				entries++
			}
		}
		msg := ""
		for _, f := range res.Findings {
			if f.GetCode() == collect.ListNotTried && strings.HasPrefix(f.GetMessage(), "widgets0.shop.acme.io ") {
				msg = f.GetMessage()
			}
		}
		if listed != c.listed || entries != c.entries || !strings.Contains(msg, fmt.Sprintf("wasn't tried in %d namespaces: ", c.notTried)) {
			t.Errorf("%s: listed %v, %d entries not tried, LIST_NOT_TRIED %q, want %v, %d and %d namespaces", name, listed, entries, msg, c.listed, c.entries, c.notTried)
		}
	}
}

// reviewsBy answers each namespace's rules review as answers says, "fail" fails it, "incomplete" answers incomplete, "secrets" allows listing Secrets, anything else answers with no rule
func reviewsBy(answers map[string]string) clienttesting.ReactionFunc {
	return func(a clienttesting.Action) (bool, runtime.Object, error) {
		u := a.(clienttesting.CreateAction).GetObject().(*unstructured.Unstructured)
		ns, _, _ := unstructured.NestedString(u.Object, "spec", "namespace")
		out := u.DeepCopy()
		switch answers[ns] {
		case "fail":
			return true, nil, apierrors.NewInternalError(errors.New("authorizer down"))
		case "incomplete":
			_ = unstructured.SetNestedField(out.Object, true, "status", "incomplete")
		case "secrets":
			_ = unstructured.SetNestedSlice(out.Object, []any{map[string]any{"verbs": []any{"list"}, "apiGroups": []any{""}, "resources": []any{"secrets"}}}, "status", "resourceRules")
		default:
			_ = unstructured.SetNestedSlice(out.Object, nil, "status", "resourceRules")
		}
		return true, out, nil
	}
}

// check the Secrets a retry couldnt read are named in order, and a refusal in every namespace tried keeps the namespaces the cluster couldnt answer for, for the wording
// a-ns answers with no rule, b-ns's review fails so its tried and refused, c-ns allows them unless it answers with no rule, d-ns answers with no rule, or incomplete so its not tried
func TestRetryDeniedOrder(t *testing.T) {
	ns := []*unstructured.Unstructured{}
	for _, n := range []string{"a-ns", "b-ns", "c-ns", "d-ns"} {
		ns = append(ns, owned("v1", "Namespace", n, n, nil))
	}
	for name, c := range map[string]struct {
		answers map[string]string
		want    string
	}{
		"some read": {map[string]string{"b-ns": "fail", "c-ns": "secrets"},
			"Secrets weren't listed in 3 namespaces: a-ns, b-ns, d-ns (the cluster's role refuses it, as view-only roles like AmazonEKSViewPolicy do)"},
		"none read": {map[string]string{"b-ns": "fail", "d-ns": "incomplete"},
			"Secrets weren't listed (the cluster couldn't say which namespaces allow them, so they weren't tried in 1 namespace; its role refuses them in 3 namespaces)"},
	} {
		disc, dyn := fakeCluster([]apiType{namespaceType, configMapType, secretType}, ns...)
		grant(dyn, "viewer", "", "c-ns")
		dyn.PrependReactor("list", "secrets", func(a clienttesting.Action) (bool, runtime.Object, error) {
			if a.GetNamespace() == "c-ns" {
				return false, nil, nil
			}
			return true, nil, apierrors.NewForbidden(secretsGR, "", errors.New("view-only"))
		})
		dyn.PrependReactor("create", "selfsubjectrulesreviews", reviewsBy(c.answers))
		snap := runRead(t, &collect.ClusterCollector{Discovery: disc, Dynamic: dyn})
		if got := codes(snap)[collect.SecretsNotListed]; got != c.want {
			t.Errorf("%s: SECRETS_NOT_LISTED = %q, want %q", name, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

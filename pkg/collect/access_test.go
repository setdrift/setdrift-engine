// tests the access checks, which namespaces the credentials may read and what happens when they cant read some

package collect_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/pipeline"
)

// grant makes the fake cluster answer access reviews as if the credentials are identity and may list only in the namespaces given, across the cluster only if empty is one of them
func grant(dyn *dynamicfake.FakeDynamicClient, identity string, namespaces ...string) {
	allowed := map[string]bool{}
	// marking each namespace given as allowed
	for _, ns := range namespaces {
		allowed[ns] = true
	}
	// answering every access review with whether its namespace is allowed
	dyn.PrependReactor("create", "selfsubjectaccessreviews", func(a clienttesting.Action) (bool, runtime.Object, error) {
		u := a.(clienttesting.CreateAction).GetObject().(*unstructured.Unstructured)
		ns, _, _ := unstructured.NestedString(u.Object, "spec", "resourceAttributes", "namespace")
		out := u.DeepCopy()
		_ = unstructured.SetNestedField(out.Object, allowed[ns], "status", "allowed")
		return true, out, nil
	})
	// answering every SelfSubjectReview with identity
	dyn.PrependReactor("create", "selfsubjectreviews", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "authentication.k8s.io/v1", "kind": "SelfSubjectReview",
			"status": map[string]any{"userInfo": map[string]any{"username": identity}},
		}}, nil
	})
	// lists in namespaces not allowed are refused, the way RBAC refuses them
	dyn.PrependReactor("list", "*", func(a clienttesting.Action) (bool, runtime.Object, error) {
		// checking if its a list of namespaces or in an allowed namespace, if so the fake cluster answers it as usual
		if a.GetResource().Resource == "namespaces" || allowed[a.GetNamespace()] {
			return false, nil, nil
		}
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: a.GetResource().Resource}, "", errors.New("no"))
	})
}

// inNamespace moves u into namespace ns and gives it back, for building objects inline
func inNamespace(u *unstructured.Unstructured, ns string) *unstructured.Unstructured {
	u.SetNamespace(ns)
	return u
}

// check that CheckNamespaces passes a readable namespace and names the missing and unreadable ones with the fix
func TestCheckNamespaces(t *testing.T) {
	_, dyn := fakeCluster([]apiType{namespaceType, configMapType},
		owned("v1", "Namespace", "shop", "n1", nil), owned("v1", "Namespace", "prod", "n2", nil))
	grant(dyn, "system:serviceaccount:default:reader", "shop")
	ctx := context.Background()

	// checking if a readable namespace passes
	if err := collect.CheckNamespaces(ctx, dyn, []string{"shop"}, false, true); err != nil {
		t.Errorf("readable: %v", err)
	}
	err := collect.CheckNamespaces(ctx, dyn, []string{"foo"}, false, true)
	var nsErr *collect.NamespaceError
	// checking if a missing namespace is named, with the cluster's namespaces to spot a typo
	if !errors.As(err, &nsErr) || len(nsErr.Missing) != 1 || !strings.Contains(err.Error(), "Namespace foo does not exist in this cluster; its namespaces are prod, shop") {
		t.Errorf("missing: %v", err)
	}
	err = collect.CheckNamespaces(ctx, dyn, []string{"shop", "prod"}, false, true)
	// checking if an unreadable namespace is named, with who the credentials are and the rolebinding that fixes it
	if !errors.As(err, &nsErr) || len(nsErr.Unreadable) != 1 || nsErr.Unreadable[0] != "prod" ||
		!strings.Contains(err.Error(), "(system:serviceaccount:default:reader) can't read anything in namespace prod") ||
		!strings.Contains(err.Error(), "--serviceaccount=default:reader") {
		t.Errorf("unreadable: %v", err)
	}
	// checking if a missing namespace passes when it isnt required, verify allows them
	if err := collect.CheckNamespaces(ctx, dyn, []string{"foo"}, false, false); err != nil && strings.Contains(err.Error(), "does not exist") {
		t.Errorf("not required: %v", err)
	}
}

// check that an empty namespace is refused before anything is read, both when checked and when collected, so it never reads every namespace
func TestEmptyNamespaceRefused(t *testing.T) {
	disc, dyn := fakeCluster([]apiType{namespaceType, configMapType},
		owned("v1", "Namespace", "shop", "n1", nil), owned("v1", "Namespace", "prod", "n2", nil),
		inNamespace(owned("v1", "ConfigMap", "settings", "c1", nil), "prod"))
	ctx := context.Background()
	// checking if CheckNamespaces refuses a list with an empty namespace in it
	if err := collect.CheckNamespaces(ctx, dyn, []string{"shop", ""}, false, false); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Errorf("CheckNamespaces: got %v, want an empty namespace error", err)
	}
	// checking if a collector given an empty namespace refuses to read rather than reading prod's ConfigMap
	c := &collect.ClusterCollector{Discovery: disc, Dynamic: dyn, Namespaces: []string{"shop", ""}}
	if _, err := c.Collect(ctx); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Errorf("Collect: got %v, want an empty namespace error", err)
	}
}

// check that credentials able to list namespaces but not read across them read the ones they can, and the snapshot says which they couldnt
func TestReadableNamespacesOnly(t *testing.T) {
	disc, dyn := fakeCluster([]apiType{namespaceType, configMapType},
		owned("v1", "Namespace", "shop", "n1", nil), owned("v1", "Namespace", "prod", "n2", nil),
		owned("v1", "ConfigMap", "in-shop", "c1", nil), inNamespace(owned("v1", "ConfigMap", "in-prod", "c2", nil), "prod"))
	grant(dyn, "stage-reader", "shop")
	snap, err := pipeline.New(&collect.ClusterCollector{Discovery: disc, Dynamic: dyn}).Run(context.Background(), raceMeta())
	if err != nil {
		t.Fatal(err)
	}
	// checking if only the readable namespace's objects were exported
	if got := strings.Join(names(snap), " "); got != "ConfigMap/in-shop Namespace/shop" {
		t.Errorf("exported %s, want only shop's ConfigMap and Namespace", got)
	}
	sc := snap.GetScope()
	// checking if the scope says which namespaces were read, which werent, and who the credentials are
	if sc.GetMode() != "readable-namespaces" || strings.Join(sc.GetNamespaces(), ",") != "shop" ||
		strings.Join(sc.GetUnreadable(), ",") != "prod" || sc.GetIdentity() != "stage-reader" {
		t.Errorf("scope = %v", sc)
	}

	// reading no namespace at all is a terminal error, not an empty export
	disc, dyn = fakeCluster([]apiType{namespaceType, configMapType}, owned("v1", "Namespace", "shop", "n1", nil))
	grant(dyn, "nobody")
	_, err = (&collect.ClusterCollector{Discovery: disc, Dynamic: dyn}).Collect(context.Background())
	var nothing *collect.ReadNothingError
	// checking if the error says the namespaces can be listed but none read
	if !errors.As(err, &nothing) || !strings.Contains(err.Error(), "can list the cluster's 1 namespaces but can't read any object in them") {
		t.Errorf("read nothing: %v", err)
	}
}

// check that a namespace refusing a type is skipped for that type only, not the type everywhere
func TestListDeniedInOneNamespace(t *testing.T) {
	disc, dyn := fakeCluster([]apiType{namespaceType, configMapType},
		owned("v1", "Namespace", "shop", "n1", nil), owned("v1", "Namespace", "stage", "n2", nil),
		owned("v1", "ConfigMap", "in-shop", "c1", nil), inNamespace(owned("v1", "ConfigMap", "in-stage", "c2", nil), "stage"))
	grant(dyn, "mixed", "shop", "stage")
	// refusing ConfigMap lists in stage only
	dyn.PrependReactor("list", "configmaps", func(a clienttesting.Action) (bool, runtime.Object, error) {
		// checking if the list is in stage, if so its refused
		if a.GetNamespace() == "stage" {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "", errors.New("no"))
		}
		return false, nil, nil
	})
	c := &collect.ClusterCollector{Discovery: disc, Dynamic: dyn, Namespaces: []string{"shop", "stage"}, RequireNamespaces: true}
	snap, err := pipeline.New(c).Run(context.Background(), raceMeta())
	if err != nil {
		t.Fatal(err)
	}
	// checking if shop's ConfigMap and both Namespaces were exported
	if got := strings.Join(names(snap), " "); got != "ConfigMap/in-shop Namespace/shop Namespace/stage" {
		t.Errorf("exported %s", got)
	}
	// checking if the LIST_DENIED finding names the namespace and how many types it refused
	if msg := codes(snap)["LIST_DENIED"]; !strings.Contains(msg, "in namespace stage, these credentials (mixed) may not list 1 type") {
		t.Errorf("LIST_DENIED = %q", msg)
	}
	// checking if the scope records the ConfigMaps in stage as unread
	if u := snap.GetScope().GetUnread(); len(u) != 1 || u[0].GetNamespace() != "stage" || u[0].GetKind() != "ConfigMap" {
		t.Errorf("unread = %v", u)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

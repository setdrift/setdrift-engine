// tests that verify lists what a cluster already has of an export not applied to it yet, and says when it has none of it

package verify

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/ptr"
)

// object takes an apiVersion, a kind, a namespace and a name and builds an object, namespace empty for a cluster-scoped one
func object(apiVersion, kind, ns, name string) *unstructured.Unstructured {
	md := map[string]any{"name": name}
	if ns != "" {
		md["namespace"] = ns
	}
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": md}}
}

// check that on another cluster, part way, each object already there that differs is listed in its group, with the namespace holding one, and an unchanged object isnt
func TestCollisionsBeforeApply(t *testing.T) {
	objs := []*unstructured.Unstructured{
		object("v1", "Namespace", "", "shop"),
		object("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", "widgets.acme.io"),
		object("admissionregistration.k8s.io/v1", "ValidatingWebhookConfiguration", "", "shop-guard"),
		object("storage.k8s.io/v1", "StorageClass", "", "fast"),
		object("v1", "ConfigMap", "shop", "settings"),
		object("v1", "ConfigMap", "shop", "same"),
		object("v1", "ConfigMap", "shop", "fresh"),
	}
	live := make([]*unstructured.Unstructured, len(objs))
	diffs := make([]*Diff, len(objs))
	// every object is there but the last, the namespace and same are unchanged, the StorageClass is refused
	for i, o := range objs[:6] {
		live[i] = o.DeepCopy()
	}
	diffs[1], diffs[2], diffs[4] = &Diff{Kind: KindChanged}, &Diff{Kind: KindChanged}, &Diff{Kind: KindChanged}
	diffs[3] = &Diff{Kind: KindRejected}
	diffs[6] = &Diff{Kind: KindNotInCluster}

	// invoking collisions, its defined in collisions.go
	st := collide(t, DryRunVerifier{OtherCluster: true}, objs, live, diffs)
	if st.none || st.unread != 0 {
		t.Fatalf("a cluster with some of the export, all read, isn't one with none of it: %+v", st)
	}
	want := []Collision{
		{Ref: "Namespace shop", Group: CollisionNamespace, Name: "shop"},
		{Ref: "apiextensions.k8s.io/CustomResourceDefinition widgets.acme.io", Group: CollisionCRD, Name: "widgets.acme.io", Changes: true},
		{Ref: "admissionregistration.k8s.io/ValidatingWebhookConfiguration shop-guard", Group: CollisionWebhook, Name: "shop-guard", Changes: true},
		{Ref: "storage.k8s.io/StorageClass fast", Group: CollisionStorageClass, Name: "fast", Refused: true},
		{Ref: "ConfigMap shop/settings", Group: CollisionObject, Name: "shop/settings", Changes: true},
	}
	if len(st.found) != len(want) {
		t.Fatalf("got %+v, want %+v", st.found, want)
	}
	for i := range want {
		if st.found[i] != want[i] {
			t.Errorf("%d: got %+v, want %+v", i, st.found[i], want[i])
		}
	}

	// the export's own cluster, or a cluster with all of it, has nothing to collide with
	if st := collide(t, (DryRunVerifier{}), objs, live, diffs); st.found != nil {
		t.Errorf("the export's own cluster must list nothing: %+v", st.found)
	}
	all := append([]*unstructured.Unstructured{}, live...)
	all[6] = objs[6].DeepCopy()
	if st := collide(t, (DryRunVerifier{OtherCluster: true}), objs, all, make([]*Diff, len(objs))); st.found != nil || st.none {
		t.Errorf("a cluster with all of the export is restored, nothing collides: %+v", st)
	}
}

// listCluster is a fakeCluster that can also list, it serves the objects set for a resource and namespace a page at a time, or the error set, and records what it was asked for
type listCluster struct {
	fakeCluster
	// the objects by resource and namespace, like configmaps/shop
	items map[string][]*unstructured.Unstructured
	// the error every list gives back, nil for none
	err error
	// asked records each resource and namespace listed, nil to record nothing
	asked *[]string
	// errAt is the error a list gives back for a resource, namespace and continue token, like configmaps/shop@500, until once is set and its been given
	errAt map[string]error
	// once makes each errAt error given back only the first time
	once bool
	// given records the errAt errors given back
	given map[string]bool
	// mu guards asked and given, lists run at once, needed when either is used
	mu *sync.Mutex
}

// the fake must be a Lister, or the tests below would run without listing at all
var _ Lister = listCluster{}

// List takes a resource type, a namespace, a limit and a continue token, an offset here, and gives back copies of that page of the objects set for them, or the error set, for Lister
func (c listCluster) List(ctx context.Context, gvr schema.GroupVersionResource, ns string, limit int64, cont string) ([]unstructured.Unstructured, string, error) {
	// checking if its recording, if so the call is noted
	if c.asked != nil {
		c.mu.Lock()
		*c.asked = append(*c.asked, gvr.Resource+"/"+ns)
		c.mu.Unlock()
	}
	// checking if the run was cancelled, as the real client would
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	// checking if lists fail
	if c.err != nil {
		return nil, "", c.err
	}
	// checking if an error is set for this page, given once when once is set
	if err := c.errAt[gvr.Resource+"/"+ns+"@"+cont]; err != nil {
		c.mu.Lock()
		key := gvr.Resource + "/" + ns + "@" + cont
		given := c.given[key]
		c.given[key] = true
		c.mu.Unlock()
		if !c.once || !given {
			return nil, "", err
		}
	}
	all := c.items[gvr.Resource+"/"+ns]
	start, _ := strconv.Atoi(cont)
	end := min(start+int(limit), len(all))
	var out []unstructured.Unstructured
	// copying each object on this page
	for _, o := range all[start:end] {
		out = append(out, *o.DeepCopy())
	}
	next := ""
	// checking if theres more after this page, if so the token is where it starts
	if end < len(all) {
		next = strconv.Itoa(end)
	}
	return out, next, nil
}

// collide takes a test and a verifier and invokes collisions, failing the test on an error, its defined in collisions.go
func collide(t *testing.T, v DryRunVerifier, objs, live []*unstructured.Unstructured, diffs []*Diff) targetState {
	t.Helper()
	st, err := v.collisions(context.Background(), objs, live, diffs)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// restoreMapper builds a RESTMapper serving Namespaces, ConfigMaps, Secrets, Deployments, StatefulSets and PersistentVolumeClaims
func restoreMapper() meta.RESTMapper {
	m := meta.NewDefaultRESTMapper(nil)
	m.Add(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "StatefulSet"}, meta.RESTScopeNamespace)
	m.Add(schema.GroupVersionKind{Version: "v1", Kind: "PersistentVolumeClaim"}, meta.RESTScopeNamespace)
	m.Add(schema.GroupVersionKind{Version: "v1", Kind: "Namespace"}, meta.RESTScopeRoot)
	m.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	m.Add(schema.GroupVersionKind{Version: "v1", Kind: "Secret"}, meta.RESTScopeNamespace)
	m.Add(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}, meta.RESTScopeNamespace)
	return m
}

// check that a namespace is listed only when it holds objects the export doesnt have, a partial restore and a re-export after one list nothing, whenever the namespace was created
func TestCollisionsPartRestore(t *testing.T) {
	exported := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	objs := []*unstructured.Unstructured{
		object("v1", "Namespace", "", "shop"),
		object("apps/v1", "Deployment", "shop", "web"),
		object("v1", "ConfigMap", "shop", "settings"),
	}
	m := restoreMapper()
	// the cluster publishes kube-root-ca.crt in every namespace, and a ConfigMap with a controller owner belongs to that owner
	owned := object("v1", "ConfigMap", "shop", "web-generated")
	owned.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "web", UID: "u1", Controller: ptr.To(true)}})
	system := []*unstructured.Unstructured{object("v1", "ConfigMap", "shop", "kube-root-ca.crt"), owned}
	theirs := object("v1", "ConfigMap", "shop", "theirs")

	// the restore applied the namespace and web, both clean, and not settings yet
	live := []*unstructured.Unstructured{objs[0].DeepCopy(), objs[1].DeepCopy(), nil}
	diffs := []*Diff{nil, nil, {Kind: KindNotInCluster}}
	cluster := listCluster{items: map[string][]*unstructured.Unstructured{"configmaps/shop": system, "deployments/shop": {objs[1]}}}
	v := DryRunVerifier{OtherCluster: true, ExportedAt: exported, Cluster: cluster, Mapper: m}
	// a partial restore, its namespace made after the export, and a re-export after it, its namespace made before the new export, list nothing
	for _, created := range []time.Time{exported.Add(time.Hour), exported.Add(-time.Hour)} {
		live[0].SetCreationTimestamp(metav1.NewTime(created))
		// invoking collisions, its defined in collisions.go
		if st := collide(t, v, objs, live, diffs); len(st.found) != 0 || st.none {
			t.Errorf("a namespace holding only the export's clean objects, created %v, must list nothing: %+v", created, st)
		}
	}

	// a namespace made after the export, holding someone else's ConfigMap and none of the export's objects, was there before the restore
	live[0].SetCreationTimestamp(metav1.NewTime(exported.Add(time.Hour)))
	live[1], diffs[1] = nil, &Diff{Kind: KindNotInCluster}
	v.Cluster = listCluster{items: map[string][]*unstructured.Unstructured{"configmaps/shop": append([]*unstructured.Unstructured{theirs}, system...)}}
	if st := collide(t, v, objs, live, diffs); len(st.found) != 1 || st.found[0].Ref != "Namespace shop" || st.found[0].Changes {
		t.Errorf("a namespace holding an object the export doesnt have must be listed, unchanged: %+v", st.found)
	}
	// someone else's Deployment counts the same, its type is one the export has there
	v.Cluster = listCluster{items: map[string][]*unstructured.Unstructured{"configmaps/shop": system, "deployments/shop": {object("apps/v1", "Deployment", "shop", "api")}}}
	if st := collide(t, v, objs, live, diffs); len(st.found) != 1 || st.found[0].Ref != "Namespace shop" {
		t.Errorf("a namespace holding a Deployment the export doesnt have must be listed: %+v", st.found)
	}
	// a namespace whose objects may not be listed cant be told apart from one holding someone else's, so its listed, saying why
	v.Cluster = listCluster{err: apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "", errors.New("no list"))}
	if st := collide(t, v, objs, live, diffs); len(st.found) != 1 || st.found[0].Ref != "Namespace shop" || !st.found[0].Unlisted || st.found[0].ListFailed {
		t.Errorf("a namespace that may not be listed must be listed as unlisted: %+v", st.found)
	}
	// a list failing for another reason is listed too, marked apart, its not about permissions
	v.Cluster = listCluster{err: apierrors.NewInternalError(errors.New("etcd timeout"))}
	if st := collide(t, v, objs, live, diffs); len(st.found) != 1 || st.found[0].Unlisted || !st.found[0].ListFailed {
		t.Errorf("a namespace whose list failed must be listed as failed: %+v", st.found)
	}
}

// partRestore gives back an export of Namespace shop, Deployment web and Deployment api plus extra, and a target the restore gave the namespace and web, not api
func partRestore(extra ...*unstructured.Unstructured) (objs, live []*unstructured.Unstructured, diffs []*Diff) {
	objs = append([]*unstructured.Unstructured{
		object("v1", "Namespace", "", "shop"),
		object("apps/v1", "Deployment", "shop", "web"),
		object("apps/v1", "Deployment", "shop", "api"),
	}, extra...)
	live = make([]*unstructured.Unstructured, len(objs))
	diffs = make([]*Diff, len(objs))
	live[0], live[1] = objs[0].DeepCopy(), objs[1].DeepCopy()
	diffs[2] = &Diff{Kind: KindNotInCluster}
	// the extra objects are there and clean
	for i := 3; i < len(objs); i++ {
		live[i] = objs[i].DeepCopy()
	}
	return objs, live, diffs
}

// check that Secrets are never listed, even when the export has one in the namespace, a list would read their values
func TestCollisionsNeverListSecrets(t *testing.T) {
	objs, live, diffs := partRestore(object("v1", "Secret", "shop", "creds"))
	var asked []string
	cluster := listCluster{items: map[string][]*unstructured.Unstructured{"deployments/shop": {objs[1]}}, asked: &asked, mu: &sync.Mutex{}}
	// invoking collisions, its defined in collisions.go
	st := collide(t, DryRunVerifier{OtherCluster: true, Cluster: cluster, Mapper: restoreMapper()}, objs, live, diffs)
	if len(st.found) != 0 {
		t.Errorf("a partial restore must list nothing: %+v", st.found)
	}
	if !slices.Contains(asked, "configmaps/shop") || !slices.Contains(asked, "deployments/shop") {
		t.Errorf("ConfigMaps and the export's Deployments must be listed, got %v", asked)
	}
	if slices.Contains(asked, "secrets/shop") {
		t.Errorf("Secrets must never be listed, got %v", asked)
	}
}

// check that ConfigMaps are listed even when the export has none in the namespace, so someone else's ConfigMap is found
func TestCollisionsAlwaysListConfigMaps(t *testing.T) {
	objs, live, diffs := partRestore()
	cluster := listCluster{items: map[string][]*unstructured.Unstructured{
		"deployments/shop": {objs[1]},
		"configmaps/shop":  {object("v1", "ConfigMap", "shop", "kube-root-ca.crt"), object("v1", "ConfigMap", "shop", "theirs")},
	}}
	// invoking collisions, its defined in collisions.go
	st := collide(t, DryRunVerifier{OtherCluster: true, Cluster: cluster, Mapper: restoreMapper()}, objs, live, diffs)
	if len(st.found) != 1 || st.found[0].Ref != "Namespace shop" || st.found[0].Unlisted {
		t.Errorf("a namespace holding someone else's ConfigMap must be listed, though the export has no ConfigMaps: %+v", st.found)
	}
}

// check that lists follow continue tokens, someone else's ConfigMap after 520 of the export's is found, and that a namespace read up to the cap with nothing found is noted, not listed
func TestCollisionsPages(t *testing.T) {
	var cms []*unstructured.Unstructured
	// building 520 of the export's ConfigMaps, more than a page
	for i := range 520 {
		cms = append(cms, object("v1", "ConfigMap", "shop", fmt.Sprintf("cm-%04d", i)))
	}
	objs, live, diffs := partRestore(cms...)
	theirs := object("v1", "ConfigMap", "shop", "zz-theirs")
	cluster := listCluster{items: map[string][]*unstructured.Unstructured{"deployments/shop": {objs[1]}, "configmaps/shop": append(slices.Clone(cms), theirs)}}
	v := DryRunVerifier{OtherCluster: true, Cluster: cluster, Mapper: restoreMapper()}
	// invoking collisions, its defined in collisions.go
	if st := collide(t, v, objs, live, diffs); len(st.found) != 1 || st.found[0].Ref != "Namespace shop" {
		t.Errorf("someone else's ConfigMap on the second page must be found: %+v", st.found)
	}
	// with only the export's, nothing is listed and nothing is partly read
	cluster.items["configmaps/shop"] = cms
	v.Cluster = cluster
	if st := collide(t, v, objs, live, diffs); len(st.found) != 0 || len(st.partly) != 0 {
		t.Errorf("a namespace holding only the export's 520 ConfigMaps must list nothing: %+v", st)
	}

	// more of the export's ConfigMaps than the cap, someone else's past it, the namespace is read up to the cap and noted
	cms = nil
	for i := range NamespaceReadCap + 10 {
		cms = append(cms, object("v1", "ConfigMap", "shop", fmt.Sprintf("cm-%05d", i)))
	}
	objs, live, diffs = partRestore(cms...)
	cluster = listCluster{items: map[string][]*unstructured.Unstructured{"deployments/shop": {objs[1]}, "configmaps/shop": append(slices.Clone(cms), theirs)}}
	v.Cluster = cluster
	if st := collide(t, v, objs, live, diffs); len(st.found) != 0 || !slices.Equal(st.partly, []string{"shop"}) {
		t.Errorf("a namespace read up to the cap must be noted as partly read, not listed: %+v", st.partly)
	}
}

// check that an object that couldnt be read keeps the target from being called empty, and is counted
func TestCollisionsUnread(t *testing.T) {
	objs := []*unstructured.Unstructured{object("v1", "ConfigMap", "shop", "a"), object("v1", "ConfigMap", "shop", "b"), object("v1", "ConfigMap", "shop", "c")}
	live := make([]*unstructured.Unstructured, len(objs))
	diffs := []*Diff{{Kind: KindNotInCluster}, {Kind: KindNotChecked}, {Kind: KindRejected}}
	// invoking collisions, its defined in collisions.go
	st := collide(t, DryRunVerifier{OtherCluster: true}, objs, live, diffs)
	if st.none || st.unread != 2 || len(st.found) != 0 {
		t.Errorf("a refused get and a failed one must leave the target unknown, 2 unread: %+v", st)
	}
}

// check that Verify on another cluster with none of the export says so, and lists a changed ConfigMap when the cluster has part of it
func TestVerifyEmptyAndPartTarget(t *testing.T) {
	repo := writeRepo(t, map[string]string{
		"clusters/c/kustomization.yaml":                 kustomization("namespaces/shop"),
		"clusters/c/namespaces/shop/kustomization.yaml": kustomization("configmap/a.yaml", "configmap/b.yaml"),
		"clusters/c/namespaces/shop/configmap/a.yaml":   manifest("ConfigMap", "a"),
		"clusters/c/namespaces/shop/configmap/b.yaml":   manifest("ConfigMap", "b"),
	})
	root := filepath.Join(repo, "clusters", "c")
	// invoking Verify on an empty cluster, its defined in dryrun.go
	report, err := DryRunVerifier{Cluster: fakeCluster{}, Mapper: mapper(), OtherCluster: true}.Verify(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if !report.NoneInCluster || len(report.Collisions) != 0 {
		t.Errorf("an empty target must say none of the export is there: none %v, collisions %+v", report.NoneInCluster, report.Collisions)
	}
	// the cluster has a with another value, and not b
	cluster := fakeCluster{live: map[string]*unstructured.Unstructured{"a": cm("a", "other", "1")}, results: map[string]*unstructured.Unstructured{"a": cm("a", "v", "1")}}
	report, err = DryRunVerifier{Cluster: cluster, Mapper: mapper(), OtherCluster: true}.Verify(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if report.NoneInCluster || len(report.Collisions) != 1 || report.Collisions[0].Ref != "ConfigMap shop/a" || !report.Collisions[0].Changes {
		t.Errorf("a changed object already there must be listed as a collision: %+v", report.Collisions)
	}
}

// check that a claim a StatefulSet of the export made from its template isnt taken as someone else's, the export's own objects go in with each page
func TestCollisionsStatefulSetClaims(t *testing.T) {
	db := object("apps/v1", "StatefulSet", "shop", "db")
	db.Object["spec"] = map[string]any{"volumeClaimTemplates": []any{map[string]any{"metadata": map[string]any{"name": "data"}}}}
	objs, live, diffs := partRestore(db, object("v1", "PersistentVolumeClaim", "shop", "uploads"))
	cluster := listCluster{items: map[string][]*unstructured.Unstructured{
		"deployments/shop":            {objs[1]},
		"statefulsets/shop":           {db},
		"persistentvolumeclaims/shop": {object("v1", "PersistentVolumeClaim", "shop", "uploads"), object("v1", "PersistentVolumeClaim", "shop", "data-db-0")},
	}}
	if st := collide(t, DryRunVerifier{OtherCluster: true, Cluster: cluster, Mapper: restoreMapper()}, objs, live, diffs); len(st.found) != 0 {
		t.Errorf("a claim from the export's StatefulSet must not make the namespace listed: %+v", st.found)
	}
}

// check that a continue token that expired, 410 Gone, starts that type's list again once, and a second one marks the list failed
func TestCollisionsExpiredToken(t *testing.T) {
	var cms []*unstructured.Unstructured
	// building 600 of the export's ConfigMaps, two pages
	for i := range 600 {
		cms = append(cms, object("v1", "ConfigMap", "shop", fmt.Sprintf("cm-%04d", i)))
	}
	objs, live, diffs := partRestore(cms...)
	items := map[string][]*unstructured.Unstructured{"deployments/shop": {objs[1]}, "configmaps/shop": append(slices.Clone(cms), object("v1", "ConfigMap", "shop", "zz-theirs"))}
	gone := map[string]error{"configmaps/shop@500": apierrors.NewResourceExpired("the continue token expired")}
	v := DryRunVerifier{OtherCluster: true, Mapper: restoreMapper()}
	v.Cluster = listCluster{items: items, errAt: gone, once: true, given: map[string]bool{}, mu: &sync.Mutex{}}
	if st := collide(t, v, objs, live, diffs); len(st.found) != 1 || st.found[0].ListFailed || st.found[0].Unlisted {
		t.Errorf("an expired token must start the list again and find zz-theirs: %+v", st.found)
	}
	v.Cluster = listCluster{items: items, errAt: gone, given: map[string]bool{}, mu: &sync.Mutex{}}
	if st := collide(t, v, objs, live, diffs); len(st.found) != 1 || !st.found[0].ListFailed {
		t.Errorf("a token that expires again must mark the list failed: %+v", st.found)
	}
}

// check that a run cancelled while namespaces are listed gives back the cancellation, not every namespace as unlisted
func TestCollisionsCancelled(t *testing.T) {
	objs, live, diffs := partRestore()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	v := DryRunVerifier{OtherCluster: true, Cluster: listCluster{items: map[string][]*unstructured.Unstructured{"deployments/shop": {objs[1]}}}, Mapper: restoreMapper()}
	// invoking collisions, its defined in collisions.go
	if st, err := v.collisions(ctx, objs, live, diffs); !errors.Is(err, context.Canceled) || len(st.found) != 0 {
		t.Errorf("a cancelled run must give back context.Canceled and nothing found, got %v, %+v", err, st.found)
	}
}

// check that the export's ConfigMaps owned by its Deployment, more than the cap, with someone else's past them, leave the namespace partly read and not listed
func TestCollisionsPartlyReadOwned(t *testing.T) {
	objs, live, diffs := partRestore()
	var cms []*unstructured.Unstructured
	// building more ConfigMaps owned by web than the cap
	for i := range NamespaceReadCap {
		cm := object("v1", "ConfigMap", "shop", fmt.Sprintf("web-%05d", i))
		cm.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "web", UID: "u1", Controller: ptr.To(true)}})
		cms = append(cms, cm)
	}
	cluster := listCluster{items: map[string][]*unstructured.Unstructured{"deployments/shop": {objs[1]}, "configmaps/shop": append(cms, object("v1", "ConfigMap", "shop", "zz-theirs"))}}
	if st := collide(t, DryRunVerifier{OtherCluster: true, Cluster: cluster, Mapper: restoreMapper()}, objs, live, diffs); len(st.found) != 0 || !slices.Equal(st.partly, []string{"shop"}) {
		t.Errorf("a namespace read up to the cap must be partly read and not listed: %+v", st)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

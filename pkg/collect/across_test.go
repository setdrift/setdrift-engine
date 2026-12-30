// tests reading several namespaces with one list across the cluster, when the credentials may and its cheaper, and per namespace otherwise

package collect_test

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// pagedDynamic serves ConfigMap lists across namespaces a page at a time, the way the API server does, as the fake client ignores limit and continue
// it records the namespace of every ConfigMap list, empty for one across namespaces
type pagedDynamic struct {
	dynamic.Interface
	// the ConfigMaps across namespaces, in the API server's order
	cms []*unstructured.Unstructured
	// count false leaves out how many items are left, as the API server does for a list with a selector
	count bool
	// later is what pages after the first fail with, when set
	later error
	// onLater, when set, is called before a later page fails
	onLater func()
	// ignoreLimit gives every item in the first page, as a server that ignores the page size does
	ignoreLimit bool
	// allowAcross serves ConfigMap lists across namespaces even when access refuses them, as a role on that type alone would
	allowAcross bool
	// the pages served across namespaces, so a test can tell if a kept object still points into one
	pages []*unstructured.UnstructuredList
	// the namespace of each ConfigMap list asked for, all for one across namespaces
	lists []string
}

// Resource gives back gvr's client, one that pages ConfigMaps
func (d *pagedDynamic) Resource(gvr schema.GroupVersionResource) dynamic.NamespaceableResourceInterface {
	return pagedResource{d.Interface.Resource(gvr), d, gvr.Resource == "configmaps"}
}

// pagedResource is one type's client, its Namespace pages ConfigMap lists
type pagedResource struct {
	dynamic.NamespaceableResourceInterface
	// the cluster
	d *pagedDynamic
	// tells if its ConfigMaps
	cm bool
}

// Namespace gives back the client for ns
func (r pagedResource) Namespace(ns string) dynamic.ResourceInterface {
	return pagedNamespace{r.NamespaceableResourceInterface.Namespace(ns), r, ns}
}

// pagedNamespace is one type's client in one namespace, or across namespaces when ns is empty
type pagedNamespace struct {
	dynamic.ResourceInterface
	// the type's client
	r pagedResource
	// the namespace, empty for across namespaces
	ns string
}

// List records a ConfigMap list and pages it across namespaces, the continue token is the offset
func (n pagedNamespace) List(ctx context.Context, opts metav1.ListOptions) (*unstructured.UnstructuredList, error) {
	// checking if its ConfigMaps, if not the fake answers
	if !n.r.cm {
		return n.ResourceInterface.List(ctx, opts)
	}
	d := n.r.d
	d.lists = append(d.lists, cmp.Or(n.ns, "all"))
	// checking if its one namespace, if so the fake answers, refusing it when access says so
	if n.ns != "" {
		return n.ResourceInterface.List(ctx, opts)
	}
	// asking the fake first, unless lists across are allowed anyway, so a refusal across namespaces still comes back
	if _, err := n.ResourceInterface.List(ctx, opts); err != nil && !d.allowAcross {
		return nil, err
	}
	from, _ := strconv.Atoi(opts.Continue)
	// checking if this is a later page and later pages fail, if so it fails
	if from > 0 && d.later != nil {
		if d.onLater != nil {
			d.onLater()
		}
		return nil, d.later
	}
	to := len(d.cms)
	// checking if a page size was asked for and is heeded, if so the page ends there
	if opts.Limit > 0 && !d.ignoreLimit {
		to = min(from+int(opts.Limit), len(d.cms))
	}
	list := &unstructured.UnstructuredList{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMapList"}}
	// adding the page's items
	for _, u := range d.cms[from:to] {
		list.Items = append(list.Items, *u.DeepCopy())
	}
	// checking if theres more, if so the page says where to go on and, when counting, how many are left
	if to < len(d.cms) {
		list.SetContinue(strconv.Itoa(to))
		// checking if the count is given
		if d.count {
			left := int64(len(d.cms) - to)
			list.SetRemainingItemCount(&left)
		}
	}
	d.pages = append(d.pages, list)
	return list, nil
}

// acrossCluster is a fake cluster with ConfigMaps in prod, shop, stage and zoo, whose lists across namespaces come in pages, and the extra types given, empty
func acrossCluster(count bool, extra ...apiType) (*collect.ClusterCollector, *dynamicfake.FakeDynamicClient, *pagedDynamic) {
	cms := []*unstructured.Unstructured{
		inNamespace(owned("v1", "ConfigMap", "in-prod", "c1", nil), "prod"),
		owned("v1", "ConfigMap", "in-shop", "c2", nil),
		inNamespace(owned("v1", "ConfigMap", "in-stage", "c3", nil), "stage"),
		inNamespace(owned("v1", "ConfigMap", "in-zoo", "c4", nil), "zoo"),
	}
	disc, dyn := fakeCluster(append([]apiType{namespaceType, configMapType}, extra...),
		owned("v1", "Namespace", "prod", "n1", nil), owned("v1", "Namespace", "shop", "n2", nil), owned("v1", "Namespace", "stage", "n3", nil),
		owned("v1", "Namespace", "zoo", "n4", nil), cms[0], cms[1], cms[2], cms[3])
	paged := &pagedDynamic{Interface: dyn, cms: cms, count: count}
	return &collect.ClusterCollector{Discovery: disc, Dynamic: paged}, dyn, paged
}

// check that several namespaces are read with one list across the cluster when its allowed and cheaper, per namespace otherwise
// and that either way the same objects come back and no object outside the namespaces asked for reaches anything
func TestNamespacesListedAcross(t *testing.T) {
	// running each case in its own subtest
	for _, tc := range []struct {
		name string
		// the namespaces asked for
		namespaces []string
		// the page size, and whether the fake says how many items are left
		pageSize int64
		count    bool
		// the namespaces given access, empty for across the cluster
		granted []string
		// what later pages fail with, and whether the server ignores the page size
		later       error
		ignoreLimit bool
		// the ConfigMaps exported, and the ConfigMap lists made, by namespace, all for one across namespaces
		want, lists string
		// the error Collect should give, empty for none
		wantErr string
	}{
		// four items in two pages of two, no more than the two namespaces asked for, with a ConfigMap outside them on each page
		{name: "across in pages", namespaces: []string{"shop", "stage"}, pageSize: 2, count: true, granted: []string{"", "shop", "stage"},
			want: "in-shop in-stage", lists: "all all"},
		// the whole list in its first page
		{name: "across in one page", namespaces: []string{"shop", "stage"}, pageSize: 500, count: true, granted: []string{"", "shop", "stage"},
			want: "in-shop in-stage", lists: "all"},
		// four pages of one, more than the two namespaces asked for, so the first page is dropped
		{name: "too many pages", namespaces: []string{"shop", "stage"}, pageSize: 1, count: true, granted: []string{"", "shop", "stage"},
			want: "in-shop in-stage", lists: "all shop stage"},
		// the count left unknown, as with a selector
		{name: "count unknown", namespaces: []string{"shop", "stage"}, pageSize: 2, granted: []string{"", "shop", "stage"},
			want: "in-shop in-stage", lists: "all shop stage"},
		// the list across refused, each namespace allowed, so the access review says no and no list across is made
		{name: "across refused", namespaces: []string{"shop", "stage"}, pageSize: 500, count: true, granted: []string{"shop", "stage"},
			want: "in-shop in-stage", lists: "shop stage"},
		// the list expired after the first page, its the type's failure as an expired list per namespace is
		{name: "expired later", namespaces: []string{"shop", "stage"}, pageSize: 2, count: true, granted: []string{"", "shop", "stage"},
			later: apierrors.NewResourceExpired("continue expired"), lists: "all all",
			wantErr: "no resource type could be listed; first error: listing across the requested namespaces failed after the first page: expired (HTTP 410 Expired)"},
		// a later page refused, its the type's failure, not a refusal of every namespace
		{name: "refused later", namespaces: []string{"shop", "stage"}, pageSize: 2, count: true, granted: []string{"", "shop", "stage"},
			later: apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "", errors.New("no")), lists: "all all",
			wantErr: "no resource type could be listed; first error: listing across the requested namespaces failed after the first page: forbidden (HTTP 403 Forbidden; configmaps)"},
		// a later page failed on the server
		{name: "server error later", namespaces: []string{"shop", "stage"}, pageSize: 2, count: true, granted: []string{"", "shop", "stage"},
			later: apierrors.NewInternalError(errors.New("etcd")), lists: "all all",
			wantErr: "no resource type could be listed; first error: listing across the requested namespaces failed after the first page: internal error (HTTP 500 InternalError)"},
		// the server ignored the page size, so the whole cluster's list is dropped and the lists per namespace run
		{name: "limit ignored", namespaces: []string{"shop", "stage"}, pageSize: 2, count: true, granted: []string{"", "shop", "stage"},
			ignoreLimit: true, want: "in-shop in-stage", lists: "all shop stage"},
		// one namespace, never listed across
		{name: "one namespace", namespaces: []string{"shop"}, pageSize: 500, count: true, granted: []string{"", "shop"},
			want: "in-shop", lists: "shop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, dyn, paged := acrossCluster(tc.count)
			paged.later, paged.ignoreLimit = tc.later, tc.ignoreLimit
			grant(dyn, "reader", tc.granted...)
			c.Namespaces, c.PageSize = tc.namespaces, tc.pageSize
			var seen []string
			// recording every object the redact func sees, the first thing after the list to touch an object
			c.Redact = func(o *resource.Object) { seen = append(seen, o.GetNamespace()+"/"+o.GetName()) }
			res, err := c.Collect(context.Background())
			// checking if the lists were made across namespaces or per namespace as expected
			if l := strings.Join(paged.lists, " "); l != tc.lists {
				t.Errorf("ConfigMap lists in %q, want %q", l, tc.lists)
			}
			// checking if an error was expected, if so its the type's failure and not a refusal of the namespaces
			if tc.wantErr != "" {
				var noAccess *collect.NoAccessError
				if err == nil || errors.As(err, &noAccess) || !strings.HasPrefix(err.Error(), tc.wantErr) {
					t.Errorf("error %v, want %s", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			// naming each ConfigMap exported
			for _, o := range res.Objects {
				// checking if its a ConfigMap
				if o.GetKind() == "ConfigMap" {
					got = append(got, o.GetName())
				}
			}
			slices.Sort(got)
			// checking if any ConfigMap kept still points into a page, which would hold the page and the items dropped from it in memory
			for _, o := range res.Objects {
				// going through each page served
				for _, page := range paged.pages {
					// checking each of its items
					for i := range page.Items {
						if o.Unstructured == &page.Items[i] {
							t.Errorf("%s points into its page", o.GetName())
						}
					}
				}
			}
			// checking if the same ConfigMaps came back, each once
			if strings.Join(got, " ") != tc.want {
				t.Errorf("exported %v, want %s", got, tc.want)
			}
			// checking if no object outside the namespaces asked for reached the redact func
			for _, s := range seen {
				// checking if its outside them
				if !slices.Contains(tc.namespaces, strings.SplitN(s, "/", 2)[0]) {
					t.Errorf("redact saw %s, outside the namespaces asked for", s)
				}
			}
			// checking if nothing was refused, the lists per namespace are allowed
			for _, f := range res.Findings {
				// checking if its a refusal
				if f.Code == collect.ListDenied {
					t.Errorf("finding %s: %s", f.Code, f.Message)
				}
			}
		})
	}
}

// check that a later page's failure records the type unread for the reason the server gave, a refusal only as an error since the first page was allowed
// and that the message names the namespaces asked for
func TestAcrossLaterPageReasons(t *testing.T) {
	// running each case in its own subtest
	for _, tc := range []struct {
		name string
		// what later pages fail with
		later error
		// the reason the ConfigMaps are unread for, and the start of the LIST_FAILED message after the type
		reason snapshotv1alpha1.UnreadReason
		msg    string
	}{
		{name: "refused", later: apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "", errors.New("no")),
			reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_ERROR, msg: "listing across the requested namespaces failed after the first page: forbidden (HTTP 403 Forbidden; configmaps)"},
		{name: "server error", later: apierrors.NewInternalError(errors.New("etcd")),
			reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_ERROR, msg: "listing across the requested namespaces failed after the first page: internal error (HTTP 500 InternalError)"},
		{name: "unavailable", later: apierrors.NewServiceUnavailable("down"),
			reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_API_UNAVAILABLE, msg: "listing across the requested namespaces failed after the first page: unavailable (HTTP 503 ServiceUnavailable)"},
		{name: "not found", later: apierrors.NewNotFound(schema.GroupResource{Resource: "configmaps"}, ""),
			reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_NOT_FOUND, msg: "listing across the requested namespaces failed after the first page: not found (HTTP 404 NotFound; configmaps)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, dyn, paged := acrossCluster(true, podType)
			paged.later = tc.later
			grant(dyn, "reader", "", "shop", "stage")
			c.Namespaces, c.PageSize = []string{"shop", "stage"}, 2
			res, err := c.Collect(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			// checking if the lists across were made, a first page then a later one that failed
			if l := strings.Join(paged.lists, " "); l != "all all" {
				t.Errorf("ConfigMap lists in %q, want two across namespaces", l)
			}
			var failed string
			// finding the LIST_FAILED message
			for _, f := range res.Findings {
				// checking if its the list failure
				if f.Code == "LIST_FAILED" {
					failed = f.Message
				}
			}
			// checking if the message names the type and says what failed
			if !strings.HasPrefix(failed, "/v1, Resource=configmaps: "+tc.msg) {
				t.Errorf("LIST_FAILED = %q, want it to start with %q", failed, tc.msg)
			}
			var reason snapshotv1alpha1.UnreadReason
			// finding the ConfigMaps' unread entry
			for _, u := range res.Scope.GetUnread() {
				// checking if its the ConfigMaps across every namespace read
				if u.GetKind() == "ConfigMap" && u.GetNamespace() == "" {
					reason = u.GetReason()
				}
			}
			// checking if the reason is the one the server gave
			if reason != tc.reason {
				t.Errorf("unread reason %v, want %v", reason, tc.reason)
			}
		})
	}
}

// acrossLists gives the namespace of each list of resource the fake cluster served, all for one across namespaces
func acrossLists(dyn *dynamicfake.FakeDynamicClient, resource string) []string {
	var out []string
	// going through every request the fake cluster got
	for _, a := range dyn.Actions() {
		// checking if its a list of the type
		if a.GetVerb() == "list" && a.GetResource().Resource == resource {
			out = append(out, cmp.Or(a.GetNamespace(), "all"))
		}
	}
	return out
}

// acrossReviews counts the access reviews that asked about listing resource across every namespace
func acrossReviews(dyn *dynamicfake.FakeDynamicClient, resource string) int {
	n := 0
	// going through every request the fake cluster got
	for _, a := range dyn.Actions() {
		create, ok := a.(clienttesting.CreateAction)
		// checking if its an access review
		if !ok || a.GetResource().Resource != "selfsubjectaccessreviews" {
			continue
		}
		u := create.GetObject().(*unstructured.Unstructured)
		attrs, _, _ := unstructured.NestedStringMap(u.Object, "spec", "resourceAttributes")
		// checking if it asks about listing the type across every namespace
		if attrs["verb"] == "list" && attrs["resource"] == resource && attrs["namespace"] == "" {
			n++
		}
	}
	return n
}

// check that Secrets are always listed per namespace, even when a list across would be allowed and cheaper
// a list across would bring the Secrets in the namespaces not asked for into the process, values and all
func TestSecretsNeverListedAcross(t *testing.T) {
	c, dyn, _ := acrossCluster(true, secretType)
	grant(dyn, "reader", "", "shop", "stage")
	c.Namespaces, c.PageSize = []string{"shop", "stage"}, 500
	if _, err := c.Collect(context.Background()); err != nil {
		t.Fatal(err)
	}
	// checking if the Secrets were listed in each namespace asked for, and never across
	if l := strings.Join(acrossLists(dyn, "secrets"), " "); l != "shop stage" {
		t.Errorf("Secret lists in %q, want shop stage", l)
	}
	// checking if the Secrets werent even asked about, they never go across whatever the answer
	if n := acrossReviews(dyn, "secrets"); n != 0 {
		t.Errorf("%d access reviews for Secrets across namespaces, want none", n)
	}
	// checking if the ConfigMaps still went across, so its only the Secrets left out
	if l := strings.Join(acrossLists(dyn, "configmaps"), " "); l != "all" {
		t.Errorf("ConfigMap lists in %q, want one across namespaces", l)
	}
}

// check that the namespaces the credentials can read are never listed across, scope found they may not read across the cluster
// so namespace-scoped credentials make no list thats sure to be refused, which would fill the audit log
func TestReadableNamespacesNotListedAcross(t *testing.T) {
	c, dyn, paged := acrossCluster(true, podType)
	grant(dyn, "reader", "shop", "stage")
	// serving ConfigMaps across namespaces even so, so only the collector can keep it from listing across
	paged.allowAcross = true
	res, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// checking if its the readable namespaces being read
	if got := res.Scope.GetNamespaces(); strings.Join(got, " ") != "shop stage" {
		t.Fatalf("read namespaces %v, want shop stage", got)
	}
	// checking if each type was listed per namespace only
	for _, resource := range []string{"configmaps", "pods"} {
		// checking this types lists
		if l := strings.Join(acrossLists(dyn, resource), " "); l != "shop stage" {
			t.Errorf("%s lists in %q, want shop stage", resource, l)
		}
	}
}

// check that when the access review says a type cant be listed across namespaces, no list across is made, so nothing is refused
// and that each type is asked about once, however many lists it takes
func TestAcrossAskedFirst(t *testing.T) {
	c, dyn, paged := acrossCluster(true, podType)
	grant(dyn, "reader", "shop", "stage")
	// serving ConfigMaps across namespaces even so, so only the access review can keep the collector from listing across
	paged.allowAcross = true
	c.Namespaces = []string{"shop", "stage"}
	res, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// checking if each type was listed per namespace only, after one access review
	for _, resource := range []string{"configmaps", "pods"} {
		if l := strings.Join(acrossLists(dyn, resource), " "); l != "shop stage" {
			t.Errorf("%s lists in %q, want shop stage", resource, l)
		}
		if n := acrossReviews(dyn, resource); n != 1 {
			t.Errorf("%d access reviews for %s across namespaces, want one", n, resource)
		}
	}
	// checking if nothing was refused
	for _, f := range res.Findings {
		if f.Code == collect.ListDenied {
			t.Errorf("finding %s: %s", f.Code, f.Message)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

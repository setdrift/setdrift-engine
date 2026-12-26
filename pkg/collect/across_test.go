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

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/resource"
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
	// ignoreLimit gives every item in the first page, as a server that ignores the page size does
	ignoreLimit bool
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
	// asking the fake first, so a refusal across namespaces still comes back
	if _, err := n.ResourceInterface.List(ctx, opts); err != nil {
		return nil, err
	}
	from, _ := strconv.Atoi(opts.Continue)
	// checking if this is a later page and later pages fail, if so it fails
	if from > 0 && d.later != nil {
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
	return list, nil
}

// acrossCluster is a fake cluster with ConfigMaps in prod, shop, stage and zoo, whose lists across namespaces come in pages
func acrossCluster(count bool) (*collect.ClusterCollector, *dynamicfake.FakeDynamicClient, *pagedDynamic) {
	cms := []*unstructured.Unstructured{
		inNamespace(owned("v1", "ConfigMap", "in-prod", "c1", nil), "prod"),
		owned("v1", "ConfigMap", "in-shop", "c2", nil),
		inNamespace(owned("v1", "ConfigMap", "in-stage", "c3", nil), "stage"),
		inNamespace(owned("v1", "ConfigMap", "in-zoo", "c4", nil), "zoo"),
	}
	disc, dyn := fakeCluster([]apiType{namespaceType, configMapType},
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
		// the list across refused, each namespace allowed
		{name: "across refused", namespaces: []string{"shop", "stage"}, pageSize: 500, count: true, granted: []string{"shop", "stage"},
			want: "in-shop in-stage", lists: "all shop stage"},
		// the list expired after the first page, its the type's failure as an expired list per namespace is
		{name: "expired later", namespaces: []string{"shop", "stage"}, pageSize: 2, count: true, granted: []string{"", "shop", "stage"},
			later: apierrors.NewResourceExpired("continue expired"), lists: "all all",
			wantErr: "no resource type could be listed; first error: listing across the requested namespaces failed after the first page: continue expired"},
		// a later page refused, its the type's failure, not a refusal of every namespace
		{name: "refused later", namespaces: []string{"shop", "stage"}, pageSize: 2, count: true, granted: []string{"", "shop", "stage"},
			later: apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "", errors.New("no")), lists: "all all",
			wantErr: "no resource type could be listed; first error: listing across the requested namespaces failed after the first page: configmaps is forbidden"},
		// a later page failed on the server
		{name: "server error later", namespaces: []string{"shop", "stage"}, pageSize: 2, count: true, granted: []string{"", "shop", "stage"},
			later: apierrors.NewInternalError(errors.New("etcd")), lists: "all all",
			wantErr: "no resource type could be listed; first error: listing across the requested namespaces failed after the first page: Internal error occurred: etcd"},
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

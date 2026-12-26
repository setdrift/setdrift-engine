// tests reading several namespaces with one list across the cluster, when the credentials may and its cheaper, and per namespace otherwise

package collect_test

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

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
	to := len(d.cms)
	// checking if a page size was asked for, if so the page ends there
	if opts.Limit > 0 {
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

// acrossCluster is a fake cluster with ConfigMaps in prod, shop and stage, whose lists across namespaces come in pages
func acrossCluster(count bool) (*collect.ClusterCollector, *dynamicfake.FakeDynamicClient, *pagedDynamic) {
	cms := []*unstructured.Unstructured{
		inNamespace(owned("v1", "ConfigMap", "in-prod", "c1", nil), "prod"),
		owned("v1", "ConfigMap", "in-shop", "c2", nil),
		inNamespace(owned("v1", "ConfigMap", "in-stage", "c3", nil), "stage"),
	}
	disc, dyn := fakeCluster([]apiType{namespaceType, configMapType},
		owned("v1", "Namespace", "prod", "n1", nil), owned("v1", "Namespace", "shop", "n2", nil), owned("v1", "Namespace", "stage", "n3", nil),
		cms[0], cms[1], cms[2])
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
		// the ConfigMaps exported, and the ConfigMap lists made, by namespace, all for one across namespaces
		want, lists string
	}{
		// three items in two pages of two, no more than the two namespaces asked for
		{name: "across in pages", namespaces: []string{"shop", "stage"}, pageSize: 2, count: true, granted: []string{"", "shop", "stage"},
			want: "in-shop in-stage", lists: "all all"},
		// the whole list in its first page
		{name: "across in one page", namespaces: []string{"shop", "stage"}, pageSize: 500, count: true, granted: []string{"", "shop", "stage"},
			want: "in-shop in-stage", lists: "all"},
		// three pages of one, more than the two namespaces asked for, so the first page is dropped
		{name: "too many pages", namespaces: []string{"shop", "stage"}, pageSize: 1, count: true, granted: []string{"", "shop", "stage"},
			want: "in-shop in-stage", lists: "all shop stage"},
		// the count left unknown, as with a selector
		{name: "count unknown", namespaces: []string{"shop", "stage"}, pageSize: 2, granted: []string{"", "shop", "stage"},
			want: "in-shop in-stage", lists: "all shop stage"},
		// the list across refused, each namespace allowed
		{name: "across refused", namespaces: []string{"shop", "stage"}, pageSize: 500, count: true, granted: []string{"shop", "stage"},
			want: "in-shop in-stage", lists: "all shop stage"},
		// one namespace, never listed across
		{name: "one namespace", namespaces: []string{"shop"}, pageSize: 500, count: true, granted: []string{"", "shop"},
			want: "in-shop", lists: "shop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, dyn, paged := acrossCluster(tc.count)
			grant(dyn, "reader", tc.granted...)
			c.Namespaces, c.PageSize = tc.namespaces, tc.pageSize
			var seen []string
			// recording every object the redact func sees, the first thing after the list to touch an object
			c.Redact = func(o *resource.Object) { seen = append(seen, o.GetNamespace()+"/"+o.GetName()) }
			res, err := c.Collect(context.Background())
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
			// checking if the lists were made across namespaces or per namespace as expected
			if l := strings.Join(paged.lists, " "); l != tc.lists {
				t.Errorf("ConfigMap lists in %q, want %q", l, tc.lists)
			}
			// checking if no object outside the namespaces asked for reached the redact func
			for _, s := range seen {
				// checking if its in prod
				if strings.HasPrefix(s, "prod/") {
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

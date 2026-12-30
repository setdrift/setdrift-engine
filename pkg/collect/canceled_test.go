// checks a cancel that lands while the server answers with an error ends the run, rather than counting as one type's failure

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
	clienttesting "k8s.io/client-go/testing"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/pipeline"
)

// check every place a server's answer is taken as one type's or one object's failure: a list, a list across namespaces, a Namespace object, a hydrating GET or list and an owner's GET
func TestCancelBeatsServerAnswer(t *testing.T) {
	refused := apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "", errors.New("denied"))
	for _, tc := range []struct {
		name, verb, resource string
		set                  func(c *collect.ClusterCollector)
	}{
		{name: "list", verb: "list", resource: "deployments"},
		{name: "hydrating GET", verb: "get", resource: "pods"},
		{name: "hydrating list", verb: "list", resource: "pods", set: func(c *collect.ClusterCollector) { c.HydrateGetLimit = 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, dyn := newCollector(t)
			if tc.set != nil {
				tc.set(c)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			asked := 0
			dyn.PrependReactor(tc.verb, tc.resource, func(clienttesting.Action) (bool, runtime.Object, error) {
				asked++
				cancel()
				return true, nil, refused
			})
			if _, err := c.Collect(ctx); !errors.Is(err, context.Canceled) {
				t.Errorf("got %v, want the cancel", err)
			}
			// nothing more is asked for once canceled, a second bare Pod's GET would be
			if asked != 1 {
				t.Errorf("asked %d times", asked)
			}
		})
	}
	t.Run("namespace object", func(t *testing.T) {
		shop := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "shop"}}}
		disc, dyn := fakeCluster([]apiType{podType, {gv: "v1", resource: "namespaces", kind: "Namespace"}}, shop)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		gets := 0
		// the first get is the access check's, the second reads the Namespace into the export
		dyn.PrependReactor("get", "namespaces", func(clienttesting.Action) (bool, runtime.Object, error) {
			if gets++; gets == 1 {
				return false, nil, nil
			}
			cancel()
			return true, nil, refused
		})
		_, err := (&collect.ClusterCollector{Discovery: disc, Dynamic: dyn, Namespaces: []string{"shop"}}).Collect(ctx)
		if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "getting namespace shop") {
			t.Errorf("got %v after %d gets, want the cancel at the Namespace", err, gets)
		}
	})
	t.Run("list across namespaces", func(t *testing.T) {
		c, dyn, paged := acrossCluster(true, podType)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		paged.later, paged.onLater = refused, cancel
		grant(dyn, "reader", "", "shop", "stage")
		c.Namespaces, c.PageSize = []string{"shop", "stage"}, 2
		if _, err := c.Collect(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("got %v, want the cancel", err)
		}
	})
	t.Run("owner GET", func(t *testing.T) {
		orphan := owned("v1", "Pod", "migrate-1", "p2", ref("batch/v1", "Job", "migrate", "job-gone"))
		disc, dyn := fakeCluster([]apiType{podType, jobType}, orphan)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		dyn.PrependReactor("get", "jobs", func(clienttesting.Action) (bool, runtime.Object, error) {
			cancel()
			return true, nil, refused
		})
		if _, err := pipeline.New(&collect.ClusterCollector{Discovery: disc, Dynamic: dyn}).Run(ctx, raceMeta()); !errors.Is(err, context.Canceled) {
			t.Errorf("got %v, want the cancel", err)
		}
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

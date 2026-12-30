// checks a cancel that lands while the server answers with an error ends verify, rather than counting as one object's difference

package verify

import (
	"context"
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// cancelling cancels as it answers one kind of request with a server's error
type cancelling struct {
	fakeCluster
	// get and apply are the answers, nil means the fake's own
	get, apply error
	cancel     func()
	// gets, when set, counts the gets
	gets *int
}

func (c cancelling) Get(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	if c.gets != nil {
		*c.gets++
	}
	if c.get != nil {
		c.cancel()
		return nil, c.get
	}
	return c.fakeCluster.Get(ctx, gvr, ns, name)
}

func (c cancelling) DryRunApply(ctx context.Context, gvr schema.GroupVersionResource, obj *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	if c.apply != nil {
		c.cancel()
		return nil, c.apply
	}
	return c.fakeCluster.DryRunApply(ctx, gvr, obj)
}

// check that a get's and a dry-run's server error after a cancel end the run with the cancel
func TestVerifyCancelBeatsServerAnswer(t *testing.T) {
	repo := writeRepo(t, map[string]string{"kustomization.yaml": kustomization("cm.yaml"), "cm.yaml": manifest("ConfigMap", "a")})
	answer := apierrors.NewInternalError(errors.New("etcd"))
	for name, c := range map[string]cancelling{"get": {get: answer}, "dry-run": {apply: answer}} {
		ctx, cancel := context.WithCancel(context.Background())
		c.cancel, c.fakeCluster = cancel, fakeCluster{live: map[string]*unstructured.Unstructured{"a": cm("a", "v", "1")}}
		if _, err := (DryRunVerifier{Cluster: c, Mapper: mapper()}).Verify(ctx, repo); !errors.Is(err, context.Canceled) {
			t.Errorf("%s: got %v, want the cancel", name, err)
		}
		cancel()
	}
}

// check that a CRD lookup answered with an error after a cancel is the cancel
func TestMissingCRDsCanceled(t *testing.T) {
	repo := writeRepo(t, map[string]string{
		"kustomization.yaml": kustomization("crd.yaml"),
		"crd.yaml": "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata: {name: widgets.example.com}\n" +
			"spec: {group: example.com, names: {kind: Widget, plural: widgets}, scope: Namespaced}\n",
	})
	m := mapper().(interface {
		Add(schema.GroupVersionKind, meta.RESTScope)
		meta.RESTMapper
	})
	m.Add(crdGVK, meta.RESTScopeRoot)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gets := 0
	c := cancelling{get: apierrors.NewInternalError(errors.New("etcd")), cancel: cancel, gets: &gets}
	if _, err := (DryRunVerifier{Cluster: c, Mapper: m}).Verify(ctx, repo); !errors.Is(err, context.Canceled) || gets != 1 {
		t.Errorf("got %v after %d gets, want the cancel at the CRD's lookup", err, gets)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

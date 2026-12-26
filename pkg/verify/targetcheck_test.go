// tests that the target check counts a type the cluster doesnt serve as missing, and groups both kinds of webhook configuration together

package verify

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// check that an object of a type the cluster doesnt serve counts as missing, so a cluster with none of the export is empty and one with some of it lists what it has
func TestCollisionsNotServedIsMissing(t *testing.T) {
	objs := []*unstructured.Unstructured{object("acme.io/v1", "Widget", "shop", "cart"), object("v1", "ConfigMap", "shop", "settings")}
	// invoking collisions on a cluster with neither, the Widget's CRD missing, its defined in collisions.go
	st := collide(t, DryRunVerifier{OtherCluster: true}, objs, make([]*unstructured.Unstructured, 2), []*Diff{{Kind: KindNotServed}, {Kind: KindNotInCluster}})
	if !st.none || st.unread != 0 {
		t.Errorf("a type not served is missing, not unread, so the target is empty: %+v", st)
	}
	// the cluster has settings with other contents, and still doesnt serve Widgets
	live := []*unstructured.Unstructured{nil, objs[1].DeepCopy()}
	st = collide(t, DryRunVerifier{OtherCluster: true}, objs, live, []*Diff{{Kind: KindNotServed}, {Kind: KindChanged}})
	if st.none || st.unread != 0 || len(st.found) != 1 || st.found[0].Ref != "ConfigMap shop/settings" {
		t.Errorf("with a type not served the export isn't all here, so what is here is listed: %+v", st)
	}
}

// check that a MutatingWebhookConfiguration is in the webhook group, like a ValidatingWebhookConfiguration, and one of another group isnt
func TestCollisionGroupWebhooks(t *testing.T) {
	for _, c := range []struct {
		o    *unstructured.Unstructured
		want CollisionGroup
	}{
		{object("admissionregistration.k8s.io/v1", "MutatingWebhookConfiguration", "", "shop-inject"), CollisionWebhook},
		{object("admissionregistration.k8s.io/v1", "ValidatingWebhookConfiguration", "", "shop-guard"), CollisionWebhook},
		{object("acme.io/v1", "MutatingWebhookConfiguration", "", "shop-inject"), CollisionObject},
	} {
		// invoking collisionGroup, its defined in collisions.go
		if got := collisionGroup(c.o); got != c.want {
			t.Errorf("%s: group %q, want %q", Ref(c.o), got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

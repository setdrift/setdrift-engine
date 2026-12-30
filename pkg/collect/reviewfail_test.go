// tests that a rules review that failed is kept apart from one that answered incomplete, so no namespace is taken for refusing Secrets on a timeout
// and that the read's findings keep no credential an error quotes, and a discovery that failed for more than the metrics APIs stays incomplete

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
	"setdrift.io/setdrift-engine/pkg/finding"
	"setdrift.io/setdrift-engine/pkg/pipeline"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// shopReviewTimesOut makes shop's rules review time out and answers kube-system's in full, with no rule for Secrets
func shopReviewTimesOut(dyn *dynamicfake.FakeDynamicClient) {
	dyn.PrependReactor("create", "selfsubjectrulesreviews", func(a clienttesting.Action) (bool, runtime.Object, error) {
		u := a.(clienttesting.CreateAction).GetObject().(*unstructured.Unstructured)
		ns, _, _ := unstructured.NestedString(u.Object, "spec", "namespace")
		if ns == "shop" {
			return true, nil, apierrors.NewTimeoutError("the review took too long", 1)
		}
		out := u.DeepCopy()
		_ = unstructured.SetNestedSlice(out.Object, nil, "status", "resourceRules")
		return true, out, nil
	})
}

// check the reviewer's repro, Secrets refused across the cluster and shop's rules review timing out, has Secrets tried in shop, never taken as refused there
// before, the failed review was read as an incomplete answer, shop went in denied untried, and the export was complete with shop's Secrets missing
func TestSecretsReviewTimeoutTried(t *testing.T) {
	// shop allows Secrets, kube-system refuses them
	disc, dyn := fakeCluster([]apiType{namespaceType, configMapType, secretType}, append(twoNamespaces(), owned("v1", "Secret", "db", "s1", nil))...)
	grant(dyn, "viewer", "", "shop")
	dyn.PrependReactor("list", "secrets", func(a clienttesting.Action) (bool, runtime.Object, error) {
		if a.GetNamespace() == "shop" {
			return false, nil, nil
		}
		return true, nil, apierrors.NewForbidden(secretsGR, "", errors.New("view-only"))
	})
	shopReviewTimesOut(dyn)
	snap := runRead(t, &collect.ClusterCollector{Discovery: disc, Dynamic: dyn})
	if got := strings.Join(secretLists(dyn), ","); got != ",shop" {
		t.Errorf("Secrets listed in %q, want across the cluster then shop", got)
	}
	if want := "Secrets weren't listed in 1 namespace: kube-system (the cluster's role refuses it, as view-only roles like AmazonEKSViewPolicy do)"; codes(snap)[collect.SecretsNotListed] != want {
		t.Errorf("SECRETS_NOT_LISTED = %q, want %q", codes(snap)[collect.SecretsNotListed], want)
	}
	found := false
	for _, r := range snap.GetResources() {
		found = found || (r.GetKind() == "Secret" && r.GetName() == "db")
	}
	if !found {
		t.Errorf("shop's Secret db wasn't read: %v", names(snap))
	}
	// checking the list in shop timing out too is LIST_FAILED, the export lacks them, never SECRETS_NOT_LISTED
	disc, dyn = fakeCluster([]apiType{namespaceType, configMapType, secretType}, twoNamespaces()...)
	grant(dyn, "viewer", "")
	dyn.PrependReactor("list", "secrets", func(a clienttesting.Action) (bool, runtime.Object, error) {
		if a.GetNamespace() == "shop" {
			return true, nil, apierrors.NewTimeoutError("the list took too long", 1)
		}
		return true, nil, apierrors.NewForbidden(secretsGR, "", errors.New("view-only"))
	})
	shopReviewTimesOut(dyn)
	snap = runRead(t, &collect.ClusterCollector{Discovery: disc, Dynamic: dyn})
	c := codes(snap)
	if _, masked := c[collect.SecretsNotListed]; masked || !strings.Contains(c["LIST_FAILED"], "secrets") || len(incomplete(snap)) == 0 {
		t.Errorf("list in shop timed out: codes %v, want LIST_FAILED on secrets, incomplete", c)
	}
}

// check that Secrets not tried because every rules review was incomplete, as on EKS, say the cluster couldnt say which namespaces allow them, never that its role refuses them
func TestSecretsIncompleteReviewsWording(t *testing.T) {
	disc, dyn := viewOnly([]apiType{namespaceType, configMapType, secretType}, twoNamespaces()...)
	dyn.PrependReactor("create", "selfsubjectrulesreviews", func(a clienttesting.Action) (bool, runtime.Object, error) {
		out := a.(clienttesting.CreateAction).GetObject().(*unstructured.Unstructured).DeepCopy()
		_ = unstructured.SetNestedField(out.Object, true, "status", "incomplete")
		return true, out, nil
	})
	snap := runRead(t, &collect.ClusterCollector{Discovery: disc, Dynamic: dyn})
	want := "Secrets weren't listed (the cluster couldn't say which namespaces allow them, so they weren't tried in 2 namespaces)"
	if got := codes(snap)[collect.SecretsNotListed]; got != want {
		t.Errorf("SECRETS_NOT_LISTED = %q, want %q", got, want)
	}
}

// check that a list's error keeps only its class and structure in the snapshot, never the text the API server or a webhook gave, whatever it quotes
// before, the snapshot's JSON held that text through a pattern redactor, which kept missing forms, like an env entry's name and value
// and that the class README.md writes is read from the error, never from the type's name before it, a type named webhooks or timeouts included
func TestListFailedRedacted(t *testing.T) {
	for name, c := range map[string]struct {
		resource string
		err      error
		want     string
		reason   string
	}{
		"webhook": {"widgets", apierrors.NewInternalError(errors.New(`failed calling webhook "shop.acme.io": [{"name":"DB_PASSWORD","value":"made-up-1"}]`)),
			"shop.acme.io/v1, Resource=widgets: webhook failed (HTTP 500 InternalError; webhook shop.acme.io)", "webhook failed"},
		"timeout after a key": {"widgets", apierrors.NewTimeoutError(`backend said token=made-up-1 then context deadline exceeded`, 1),
			"shop.acme.io/v1, Resource=widgets: timeout (HTTP 504 Timeout)", "timeout"},
		"type named webhooks": {"webhooks", apierrors.NewForbidden(schema.GroupResource{Group: "shop.acme.io", Resource: "webhooks"}, "", errors.New("AccountKey=made-up-1")),
			"shop.acme.io/v1, Resource=webhooks: forbidden (HTTP 403 Forbidden; webhooks.shop.acme.io)", "forbidden"},
		"type named apikeys": {"apikeys", apierrors.NewServiceUnavailable("made-up-1"),
			"shop.acme.io/v1, Resource=apikeys: unavailable (HTTP 503 ServiceUnavailable)", "unavailable"},
	} {
		widgets := apiType{"shop.acme.io/v1", c.resource, "Widget", true}
		disc, dyn := fakeCluster([]apiType{namespaceType, configMapType, widgets}, twoNamespaces()...)
		grant(dyn, "viewer", "")
		dyn.PrependReactor("list", c.resource, func(clienttesting.Action) (bool, runtime.Object, error) { return true, nil, c.err })
		snap := runRead(t, &collect.ClusterCollector{Discovery: disc, Dynamic: dyn})
		msg := codes(snap)["LIST_FAILED"]
		if msg != c.want {
			t.Errorf("%s: LIST_FAILED = %q, want %q", name, msg, c.want)
		}
		// checking README's wording reads the class from the error alone
		if got, want := finding.Safe("LIST_FAILED", msg), "shop.acme.io/v1, Resource="+c.resource+" couldn't be listed ("+c.reason+")"; got != want {
			t.Errorf("%s: Safe = %q, want %q", name, got, want)
		}
	}
}

// check that text an aggregated API server gave, outside an error, like a kind thats not a plain name, is redacted too before it enters the snapshot
func TestBadKindRedacted(t *testing.T) {
	odd := apiType{"shop.acme.io/v1", "widgets", "password=made-up-1", true}
	disc, dyn := fakeCluster([]apiType{namespaceType, configMapType, odd}, twoNamespaces()...)
	grant(dyn, "viewer", "")
	msg := codes(runRead(t, &collect.ClusterCollector{Discovery: disc, Dynamic: dyn}))["DISCOVERY_BAD_KIND"]
	if !strings.Contains(msg, "widgets") || strings.Contains(msg, "made-up-1") || !strings.Contains(msg, redact.Placeholder) {
		t.Errorf("DISCOVERY_BAD_KIND = %q, want the kind's value redacted", msg)
	}
}

// check that a discovery that failed for an API group besides the metrics ones stays DISCOVERY_PARTIAL, incomplete, and only the metrics APIs alone are METRICS_API_UNAVAILABLE
func TestDiscoveryPartialBesidesMetrics(t *testing.T) {
	down := apierrors.NewServiceUnavailable("the server is currently unable to handle the request")
	widgets := apiType{"shop.acme.io/v1", "widgets", "Widget", true}
	for name, c := range map[string]struct {
		down []string
		want string
	}{
		"metrics only":     {[]string{"metrics.k8s.io/v1beta1"}, collect.MetricsUnavailable},
		"metrics and acme": {[]string{"metrics.k8s.io/v1beta1", "shop.acme.io/v1"}, "DISCOVERY_PARTIAL"},
		"acme only":        {[]string{"shop.acme.io/v1"}, "DISCOVERY_PARTIAL"},
	} {
		fake, dyn := fakeCluster([]apiType{namespaceType, configMapType, podMetricsType, widgets}, owned("v1", "ConfigMap", "settings", "c1", nil))
		grant(dyn, "viewer", "")
		failed := map[string]error{}
		for _, gv := range c.down {
			failed[gv] = down
		}
		snap, err := pipeline.New(&collect.ClusterCollector{Discovery: downDiscovery{fake, failed}, Dynamic: dyn}).Run(context.Background(), raceMeta())
		if err != nil {
			t.Fatal(err)
		}
		got := codes(snap)
		other := map[string]string{collect.MetricsUnavailable: "DISCOVERY_PARTIAL", "DISCOVERY_PARTIAL": collect.MetricsUnavailable}[c.want]
		if _, ok := got[c.want]; !ok {
			t.Errorf("%s: codes %v, want %s", name, got, c.want)
		}
		if _, ok := got[other]; ok {
			t.Errorf("%s: codes %v, want no %s", name, got, other)
		}
		if isIncomplete := len(incomplete(snap)) > 0; isIncomplete != (c.want == "DISCOVERY_PARTIAL") {
			t.Errorf("%s: incomplete %v, codes %v", name, incomplete(snap), got)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

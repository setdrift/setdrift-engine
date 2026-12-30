// tests that only a refusal of core Secrets reads as a view-only role's, SECRETS_NOT_LISTED, and any other failure of them stays a failure the export lacks
// a timeout, a webhook's error or a 5xx is never masked as a refusal, and a CRD named secrets in another group is never taken for core Secrets

package collect_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	metadatafake "k8s.io/client-go/metadata/fake"
	clienttesting "k8s.io/client-go/testing"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/finding"
	"setdrift.io/setdrift-engine/pkg/pipeline"
	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// secretsGR is core Secrets, for the errors the fakes give back
var secretsGR = schema.GroupResource{Resource: "secrets"}

// the errors a list can fail with that arent a refusal, a timeout, a webhook's and a 5xx
func otherErrors() map[string]error {
	return map[string]error{
		"timeout": apierrors.NewTimeoutError("the list took too long", 1),
		"webhook": apierrors.NewInternalError(errors.New(`failed calling webhook "audit.acme.io": Post "https://audit.shop.svc:443/": context deadline exceeded`)),
		"5xx":     apierrors.NewServiceUnavailable("etcd is unavailable"),
	}
}

// twoNamespaces are the Namespace objects of the tests, shop and kube-system
func twoNamespaces() []*unstructured.Unstructured {
	return []*unstructured.Unstructured{owned("v1", "Namespace", "shop", "n1", nil), owned("v1", "Namespace", "kube-system", "n2", nil)}
}

// runRead reads the fake cluster through the pipeline and gives back the snapshot
func runRead(t *testing.T, c *collect.ClusterCollector) *snapshotv1alpha1.Snapshot {
	t.Helper()
	snap, err := pipeline.New(c).Run(context.Background(), raceMeta())
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

// incomplete gives back the codes of the snapshot's findings that make an export incomplete
func incomplete(snap *snapshotv1alpha1.Snapshot) []string {
	var out []string
	for code := range codes(snap) {
		if finding.Of(code).Class == finding.Incomplete {
			out = append(out, code)
		}
	}
	return out
}

// check that a Secrets list across the cluster that fails other than by refusal, a timeout or a webhook's error, is LIST_FAILED with its error, never SECRETS_NOT_LISTED
func TestSecretsOtherFailureAcross(t *testing.T) {
	for name, fail := range otherErrors() {
		disc, dyn := fakeCluster([]apiType{namespaceType, configMapType, secretType}, twoNamespaces()...)
		grant(dyn, "viewer", "")
		dyn.PrependReactor("list", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) { return true, nil, fail })
		snap := runRead(t, &collect.ClusterCollector{Discovery: disc, Dynamic: dyn})
		c := codes(snap)
		if _, masked := c[collect.SecretsNotListed]; masked {
			t.Errorf("%s: SECRETS_NOT_LISTED = %q, want the failure kept", name, c[collect.SecretsNotListed])
		}
		if !strings.Contains(c["LIST_FAILED"], "secrets") || finding.Of("LIST_FAILED").Class != finding.Incomplete {
			t.Errorf("%s: LIST_FAILED = %q", name, c["LIST_FAILED"])
		}
	}
}

// check that Secrets refused across the cluster, then failing other than by refusal in a namespace the review allows them in, are LIST_FAILED with that error
// before, the retry's error was dropped and the refusal across the cluster made it SECRETS_NOT_LISTED, exit 0, with those Secrets missing
func TestSecretsRetryFailureNotRefusal(t *testing.T) {
	for name, fail := range otherErrors() {
		// shop and kube-system both allow Secrets, so both are tried, kube-system refuses and shop fails
		for _, allowed := range [][]string{{"shop"}, {"shop", "kube-system"}} {
			disc, dyn := fakeCluster([]apiType{namespaceType, configMapType, secretType}, twoNamespaces()...)
			grant(dyn, "viewer", "")
			dyn.PrependReactor("list", "secrets", func(a clienttesting.Action) (bool, runtime.Object, error) {
				if a.GetNamespace() == "shop" {
					return true, nil, fail
				}
				return true, nil, apierrors.NewForbidden(secretsGR, "", errors.New("view-only"))
			})
			rules(dyn, "secrets", allowed...)
			snap := runRead(t, &collect.ClusterCollector{Discovery: disc, Dynamic: dyn})
			c := codes(snap)
			if _, masked := c[collect.SecretsNotListed]; masked {
				t.Errorf("%s in %v: SECRETS_NOT_LISTED = %q, want the retry's failure", name, allowed, c[collect.SecretsNotListed])
			}
			// invoking redact.ErrorText for what the snapshot keeps of the retry's error, its class and status, its defined in pkg/redact/errtext.go
			if msg := c["LIST_FAILED"]; !strings.Contains(msg, "secrets") || !strings.HasSuffix(msg, ": "+redact.ErrorText(fail)) {
				t.Errorf("%s in %v: LIST_FAILED = %q, want the retry's error %q", name, allowed, msg, fail)
			}
		}
	}
	// checking a refusal in every namespace tried is still SECRETS_NOT_LISTED
	disc, dyn := viewOnly([]apiType{namespaceType, configMapType, secretType}, twoNamespaces()...)
	rules(dyn, "secrets", "shop", "kube-system")
	snap := runRead(t, &collect.ClusterCollector{Discovery: disc, Dynamic: dyn})
	if c := codes(snap); !strings.HasPrefix(c[collect.SecretsNotListed], "Secrets weren't listed (") || len(incomplete(snap)) > 0 {
		t.Errorf("refused everywhere: %v", c)
	}
}

// check that a custom resource named secrets, secrets.acme.io, refused is LIST_FAILED, the export lacks it, as only core Secrets are a view-only role's to refuse
func TestCustomSecretsRefusedIncomplete(t *testing.T) {
	acmeSecrets := apiType{"acme.io/v1", "secrets", "Secret", true}
	disc, dyn := fakeCluster([]apiType{namespaceType, configMapType, acmeSecrets}, twoNamespaces()...)
	grant(dyn, "viewer", "")
	dyn.PrependReactor("list", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "acme.io", Resource: "secrets"}, "", errors.New("no"))
	})
	snap := runRead(t, &collect.ClusterCollector{Discovery: disc, Dynamic: dyn})
	c := codes(snap)
	if _, masked := c[collect.SecretsNotListed]; masked {
		t.Errorf("SECRETS_NOT_LISTED = %q for secrets.acme.io", c[collect.SecretsNotListed])
	}
	if !strings.Contains(c["LIST_FAILED"], "acme.io/v1, Resource=secrets") || len(incomplete(snap)) == 0 {
		t.Errorf("codes %v, want LIST_FAILED on secrets.acme.io, incomplete", c)
	}
}

// check that Secrets refused in some namespaces get SECRETS_NOT_LISTED naming them, no LIST_DENIED, and the scope records them unread there
func TestSecretsRefusedInSomeNamespaces(t *testing.T) {
	disc, dyn := fakeCluster([]apiType{namespaceType, configMapType, secretType}, twoNamespaces()...)
	grant(dyn, "viewer", "", "shop")
	dyn.PrependReactor("list", "secrets", func(a clienttesting.Action) (bool, runtime.Object, error) {
		if a.GetNamespace() == "shop" {
			return false, nil, nil
		}
		return true, nil, apierrors.NewForbidden(secretsGR, "", errors.New("view-only"))
	})
	rules(dyn, "secrets", "shop")
	snap := runRead(t, &collect.ClusterCollector{Discovery: disc, Dynamic: dyn})
	c := codes(snap)
	if want := "Secrets weren't listed in 1 namespace: kube-system (the cluster's role refuses it, as view-only roles like AmazonEKSViewPolicy do)"; c[collect.SecretsNotListed] != want {
		t.Errorf("SECRETS_NOT_LISTED = %q, want %q", c[collect.SecretsNotListed], want)
	}
	if _, denied := c[collect.ListDenied]; denied || len(incomplete(snap)) > 0 {
		t.Errorf("codes %v, want no LIST_DENIED and none incomplete", c)
	}
	found := false
	for _, u := range snap.GetScope().GetUnread() {
		found = found || (u.GetNamespace() == "kube-system" && u.GetKind() == "Secret")
	}
	if !found {
		t.Errorf("unread = %v, want kube-system's Secrets", snap.GetScope().GetUnread())
	}
}

// secretsByMetadata builds a collector that lists core Secrets metadata-only, with Secret db in shop and a Pod reading its password, so hydrate fetches db in full
func secretsByMetadata(t *testing.T) (*collect.ClusterCollector, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	db := owned("v1", "Secret", "db", "s1", nil)
	pod := owned("v1", "Pod", "web", "p1", nil)
	pod.Object["spec"] = map[string]any{"containers": []any{map[string]any{"name": "web", "image": "shop/web:1",
		"env": []any{map[string]any{"name": "DB_PASSWORD", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "db", "key": "password"}}}}}}}
	disc, dyn := fakeCluster([]apiType{namespaceType, podType, secretType}, owned("v1", "Namespace", "shop", "n1", nil), db, pod)
	grant(dyn, "viewer", "")
	scheme := metadatafake.NewTestScheme()
	if err := metav1.AddMetaToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	md := metadatafake.NewSimpleMetadataClient(scheme, partial(db))
	return &collect.ClusterCollector{Discovery: disc, Dynamic: dyn, Metadata: md,
		MetadataOnly: func(gr schema.GroupResource) bool { return gr == secretsGR }}, dyn
}

// check that Secrets listed metadata-only and refused in full are SECRETS_NOT_LISTED, unread in the scope so the Secrets the Pod names are found for RESTORE.md
// and that any other failure fetching them stays HYDRATE_FAILED
func TestSecretsHydrate(t *testing.T) {
	c, dyn := secretsByMetadata(t)
	dyn.PrependReactor("get", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(secretsGR, "db", errors.New("view-only"))
	})
	snap := runRead(t, c)
	got := codes(snap)
	if want := "Secrets weren't listed in full (the cluster's role refuses it, as view-only roles like AmazonEKSViewPolicy do)"; got[collect.SecretsNotListed] != want {
		t.Errorf("refused: SECRETS_NOT_LISTED = %q, want %q", got[collect.SecretsNotListed], want)
	}
	if _, failed := got["HYDRATE_FAILED"]; failed {
		t.Errorf("refused: HYDRATE_FAILED = %q", got["HYDRATE_FAILED"])
	}
	unread := false
	for _, u := range snap.GetScope().GetUnread() {
		unread = unread || (u.GetGroup() == "" && u.GetKind() == "Secret" && u.GetNamespace() == "")
	}
	refs := snap.GetInventory().GetSecretReferences()
	if !unread || len(refs) != 1 || refs[0].GetName() != "db" {
		t.Errorf("refused: unread %v, references %v, want Secrets unread and db named", snap.GetScope().GetUnread(), refs)
	}
	// checking a fetch failing another way is HYDRATE_FAILED, not a refusal
	for name, fail := range otherErrors() {
		c, dyn := secretsByMetadata(t)
		dyn.PrependReactor("get", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) { return true, nil, fail })
		got := codes(runRead(t, c))
		if _, masked := got[collect.SecretsNotListed]; masked {
			t.Errorf("%s: SECRETS_NOT_LISTED = %q", name, got[collect.SecretsNotListed])
		}
		if !strings.Contains(got["HYDRATE_FAILED"], "secrets") {
			t.Errorf("%s: HYDRATE_FAILED = %q", name, got["HYDRATE_FAILED"])
		}
	}
}

// secretLists gives back the namespaces the fake was asked to list core Secrets in, "" for across the cluster
func secretLists(dyn *dynamicfake.FakeDynamicClient) []string {
	var out []string
	for _, a := range dyn.Actions() {
		if a.GetVerb() == "list" && a.GetResource().Group == "" && a.GetResource().Resource == "secrets" {
			out = append(out, a.GetNamespace())
		}
	}
	return out
}

// check that the per-namespace retry of Secrets lists only where a rules review allows them, never where the review was incomplete, as EKS's webhook authorizer answers
// a view-only role refuses them everywhere, so each try would only be one more refusal in the audit log
func TestSecretsRetryOnlyWhereAllowed(t *testing.T) {
	disc, dyn := viewOnly([]apiType{namespaceType, configMapType, secretType}, twoNamespaces()...)
	// every review comes back incomplete, with no rules
	dyn.PrependReactor("create", "selfsubjectrulesreviews", func(a clienttesting.Action) (bool, runtime.Object, error) {
		out := a.(clienttesting.CreateAction).GetObject().(*unstructured.Unstructured).DeepCopy()
		_ = unstructured.SetNestedField(out.Object, true, "status", "incomplete")
		return true, out, nil
	})
	snap := runRead(t, &collect.ClusterCollector{Discovery: disc, Dynamic: dyn})
	if got := secretLists(dyn); len(got) != 1 || got[0] != "" {
		t.Errorf("incomplete reviews: Secrets listed in %q, want only across the cluster", got)
	}
	if c := codes(snap); !strings.HasPrefix(c[collect.SecretsNotListed], "Secrets weren't listed (") || len(incomplete(snap)) > 0 {
		t.Errorf("incomplete reviews: codes %v", c)
	}
	// checking a review that names shop has Secrets listed there alone
	disc, dyn = viewOnly([]apiType{namespaceType, configMapType, secretType}, twoNamespaces()...)
	rules(dyn, "secrets", "shop")
	runRead(t, &collect.ClusterCollector{Discovery: disc, Dynamic: dyn})
	if got := strings.Join(secretLists(dyn), ","); got != ",shop" {
		t.Errorf("review names shop: Secrets listed in %q, want across the cluster then shop", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

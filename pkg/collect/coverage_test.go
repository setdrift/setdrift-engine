// tests the coverage a capture records in its read scope: the types listed, the types left out on purpose and why, and the types that failed and why

package collect_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	clienttesting "k8s.io/client-go/testing"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/pipeline"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the types only these tests serve
var (
	leaseType      = apiType{"coordination.k8s.io/v1", "leases", "Lease", true}
	deploymentType = apiType{"apps/v1", "deployments", "Deployment", true}
	widgetType     = apiType{"shop.acme.io/v1", "widgets", "Widget", true}
	podMetricsType = apiType{"metrics.k8s.io/v1beta1", "pods", "PodMetrics", true}
	scaleType      = apiType{"autoscaling.acme.io/v1", "scales", "Scale", true}
)

// downDiscovery is a fake discovery whose group versions in down fail with their error, as an aggregated API whose server is down does
type downDiscovery struct {
	*fakediscovery.FakeDiscovery
	down map[string]error
}

// ServerResourcesForGroupVersionWithContext gives back the group version's error when its down, else the fake's answer
func (d downDiscovery) ServerResourcesForGroupVersionWithContext(ctx context.Context, gv string) (*metav1.APIResourceList, error) {
	// checking if this group version is down, if so it gives back its error
	if err, ok := d.down[gv]; ok {
		return nil, err
	}
	return d.FakeDiscovery.ServerResourcesForGroupVersionWithContext(ctx, gv)
}

// coverage gives back a read scope's listed, skipped and unread entries as sorted text, so a test can compare them in one line each
func coverage(sc *snapshotv1alpha1.ReadScope) (listed, skipped, unread string) {
	var l, s, u []string
	// adding each listed type as group/kind
	for _, t := range sc.GetListed() {
		l = append(l, t.GetGroup()+"/"+t.GetKind())
	}
	// adding each skipped type with its reason
	for _, t := range sc.GetSkipped() {
		s = append(s, fmt.Sprintf("%s/%s=%s", t.GetGroup(), t.GetKind(), t.GetReason()))
	}
	// adding each unread type with its namespace and reason
	for _, t := range sc.GetUnread() {
		u = append(u, fmt.Sprintf("%s:%s/%s=%s", t.GetNamespace(), t.GetGroup(), t.GetKind(), t.GetReason()))
	}
	return strings.Join(l, " "), strings.Join(s, " "), strings.Join(u, " ")
}

// check that a cluster capture records each type listed, the runtime state type it skipped, the Secrets it never reads by design, and each failed list with its reason
func TestCoverageOfClusterCapture(t *testing.T) {
	disc, dyn := fakeCluster([]apiType{namespaceType, configMapType, secretType, podType, jobType, replicaSetType, deploymentType, leaseType, clusterRole, widgetType},
		owned("v1", "Namespace", "shop", "n1", nil), owned("v1", "ConfigMap", "settings", "c1", nil))
	grant(dyn, "reader", "", "shop")
	// failing four lists, one refused, one gone from the API server, one with a server error and one whose API is unavailable
	fail := map[string]error{
		"widgets":     apierrors.NewServiceUnavailable("the server is currently unable to handle the request"),
		"jobs":        apierrors.NewForbidden(schema.GroupResource{Group: "batch", Resource: "jobs"}, "", errors.New("no")),
		"replicasets": apierrors.NewNotFound(schema.GroupResource{Group: "apps", Resource: "replicasets"}, ""),
		"deployments": apierrors.NewInternalError(errors.New("etcd timeout")),
	}
	dyn.PrependReactor("list", "*", func(a clienttesting.Action) (bool, runtime.Object, error) {
		// checking if this type fails, if so it gives back its error
		if err, ok := fail[a.GetResource().Resource]; ok {
			return true, nil, err
		}
		return false, nil, nil
	})
	c := &collect.ClusterCollector{Discovery: disc, Dynamic: dyn, Limits: collect.Limits{NoSecrets: true}}
	snap, err := pipeline.New(c).Run(context.Background(), raceMeta())
	if err != nil {
		t.Fatal(err)
	}
	listed, skipped, unread := coverage(snap.GetScope())
	// checking if the listed types are the ones that listed, in task order
	if want := "/ConfigMap /Namespace /Pod rbac.authorization.k8s.io/ClusterRole"; listed != want {
		t.Errorf("listed = %q, want %q", listed, want)
	}
	// checking if the Lease is skipped as runtime state
	if want := "coordination.k8s.io/Lease=SKIP_REASON_RUNTIME_STATE"; skipped != want {
		t.Errorf("skipped = %q, want %q", skipped, want)
	}
	// checking if each failed list has its reason, and the Secrets the agent never reads are left out by design
	if want := ":apps/Deployment=UNREAD_REASON_ERROR :apps/ReplicaSet=UNREAD_REASON_NOT_FOUND :batch/Job=UNREAD_REASON_FORBIDDEN :shop.acme.io/Widget=UNREAD_REASON_API_UNAVAILABLE :/Secret=UNREAD_REASON_BY_DESIGN"; unread != want {
		t.Errorf("unread = %q, want %q", unread, want)
	}
}

// check that a capture of some namespaces records the cluster-scoped types it skipped, but not Namespace, which it reads by name, and records a refusal in one namespace as forbidden
func TestCoverageOfNamespacesCapture(t *testing.T) {
	disc, dyn := fakeCluster([]apiType{namespaceType, configMapType, clusterRole},
		owned("v1", "Namespace", "shop", "n1", nil), owned("v1", "Namespace", "stage", "n2", nil),
		owned("v1", "ConfigMap", "in-shop", "c1", nil))
	grant(dyn, "mixed", "shop", "stage")
	// refusing ConfigMap lists in stage only
	dyn.PrependReactor("list", "configmaps", func(a clienttesting.Action) (bool, runtime.Object, error) {
		// checking if the list is in stage, if so its refused
		if a.GetNamespace() == "stage" {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "", errors.New("no"))
		}
		return false, nil, nil
	})
	c := &collect.ClusterCollector{Discovery: disc, Dynamic: dyn, Namespaces: []string{"shop", "stage"}, RequireNamespaces: true,
		Limits: collect.Limits{ExcludeNamespaces: []string{"kube-system"}}}
	snap, err := pipeline.New(c).Run(context.Background(), raceMeta())
	if err != nil {
		t.Fatal(err)
	}
	sc := snap.GetScope()
	// checking if the namespaces asked for are recorded
	if got := strings.Join(sc.GetNamespaces(), " "); sc.GetMode() != "namespaces" || got != "shop stage" {
		t.Errorf("mode %q namespaces %q", sc.GetMode(), got)
	}
	listed, skipped, unread := coverage(sc)
	if listed != "/ConfigMap" {
		t.Errorf("listed = %q", listed)
	}
	if want := "rbac.authorization.k8s.io/ClusterRole=SKIP_REASON_CLUSTER_SCOPED"; skipped != want {
		t.Errorf("skipped = %q, want %q", skipped, want)
	}
	if want := "stage:/ConfigMap=UNREAD_REASON_FORBIDDEN kube-system:/*=UNREAD_REASON_EXCLUDED"; unread != want {
		t.Errorf("unread = %q, want %q", unread, want)
	}
}

// check that Secrets are by design only when the settings say the capture never reads them: excluded by kind theyre excluded, and refused theyre forbidden
func TestCoverageOfSecrets(t *testing.T) {
	for _, tc := range []struct {
		name   string
		limits collect.Limits
		refuse bool
		want   string
	}{
		{"agent", collect.Limits{NoSecrets: true}, false, ":/Secret=UNREAD_REASON_BY_DESIGN"},
		{"agent and excluded", collect.Limits{NoSecrets: true, ExcludeKinds: []schema.GroupKind{{Kind: "Secret"}}}, false, ":/Secret=UNREAD_REASON_BY_DESIGN"},
		{"excluded", collect.Limits{ExcludeKinds: []schema.GroupKind{{Kind: "secret"}}}, false, ":/Secret=UNREAD_REASON_EXCLUDED"},
		{"refused", collect.Limits{}, true, ":/Secret=UNREAD_REASON_FORBIDDEN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			disc, dyn := fakeCluster([]apiType{namespaceType, configMapType, secretType}, owned("v1", "ConfigMap", "settings", "c1", nil))
			grant(dyn, "reader", "", "shop")
			// checking if the test refuses Secrets, as the API server does for credentials without access to them
			if tc.refuse {
				dyn.PrependReactor("list", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
					return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "", errors.New("no"))
				})
			}
			snap, err := pipeline.New(&collect.ClusterCollector{Discovery: disc, Dynamic: dyn, Limits: tc.limits}).Run(context.Background(), raceMeta())
			if err != nil {
				t.Fatal(err)
			}
			// checking if the Secret entry has the reason wanted
			if _, _, unread := coverage(snap.GetScope()); unread != tc.want {
				t.Errorf("unread = %q, want %q", unread, tc.want)
			}
		})
	}
}

// check that a group discovery couldnt read is recorded unread as a whole, kind empty, with the API unavailable for a 503, and that a group with another version read is not
func TestCoverageOfUnavailableAPI(t *testing.T) {
	fake, dyn := fakeCluster([]apiType{namespaceType, configMapType, podMetricsType, scaleType,
		{"autoscaling.acme.io/v2", "scales", "Scale", true}, {"policy.acme.io/v1", "rules", "Rule", true}},
		owned("v1", "ConfigMap", "settings", "c1", nil))
	grant(dyn, "reader", "", "shop")
	down := apierrors.NewServiceUnavailable("the server is currently unable to handle the request")
	disc := downDiscovery{fake, map[string]error{
		"metrics.k8s.io/v1beta1": down,
		"autoscaling.acme.io/v2": down,
		"policy.acme.io/v1":      apierrors.NewForbidden(schema.GroupResource{}, "", errors.New("no")),
	}}
	snap, err := pipeline.New(&collect.ClusterCollector{Discovery: disc, Dynamic: dyn}).Run(context.Background(), raceMeta())
	if err != nil {
		t.Fatal(err)
	}
	listed, _, unread := coverage(snap.GetScope())
	// checking if the group with a version read still lists its type
	if want := "/ConfigMap /Namespace autoscaling.acme.io/Scale"; listed != want {
		t.Errorf("listed = %q, want %q", listed, want)
	}
	// checking if each group none of whose versions were read is unread as a whole, with its reason
	if want := ":metrics.k8s.io/=UNREAD_REASON_API_UNAVAILABLE :policy.acme.io/=UNREAD_REASON_FORBIDDEN"; unread != want {
		t.Errorf("unread = %q, want %q", unread, want)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

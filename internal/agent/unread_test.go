// tests the agent's check of the API groups it can't read, against a fake discovery client and the fake API server of selfcheck_test.go,
// and the findings each snapshot carries: one UNREAD_GROUPS to fix, and an optional UNREAD_AGGREGATED_GROUP per aggregated API

package agent

import (
	"context"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	fakediscovery "k8s.io/client-go/discovery/fake"
	k8stesting "k8s.io/client-go/testing"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// readVerbs are the verbs discovery gives a type the capture lists
var readVerbs = metav1.Verbs{"get", "list", "watch"}

// fakeServed is a fake discovery client serving the acme cluster's groups: what the chart grants, what it never reads, runtime state, and a CRD group it doesn't grant
func fakeServed() *fakediscovery.FakeDiscovery {
	return &fakediscovery.FakeDiscovery{Fake: &k8stesting.Fake{Resources: []*metav1.APIResourceList{
		{GroupVersion: "v1", APIResources: []metav1.APIResource{
			{Name: "configmaps", Kind: "ConfigMap", Namespaced: true, Verbs: readVerbs},
			{Name: "secrets", Kind: "Secret", Namespaced: true, Verbs: readVerbs},
			{Name: "events", Kind: "Event", Namespaced: true, Verbs: readVerbs},
			{Name: "pods", Kind: "Pod", Namespaced: true, Verbs: readVerbs},
			{Name: "pods/exec", Kind: "PodExecOptions", Namespaced: true, Verbs: metav1.Verbs{"create", "get"}},
			{Name: "bindings", Kind: "Binding", Namespaced: true, Verbs: metav1.Verbs{"create"}},
		}},
		{GroupVersion: "apps/v1", APIResources: []metav1.APIResource{{Name: "deployments", Kind: "Deployment", Namespaced: true, Verbs: readVerbs}}},
		{GroupVersion: "coordination.k8s.io/v1", APIResources: []metav1.APIResource{{Name: "leases", Kind: "Lease", Namespaced: true, Verbs: readVerbs}}},
		{GroupVersion: "metrics.k8s.io/v1beta1", APIResources: []metav1.APIResource{{Name: "pods", Kind: "PodMetrics", Namespaced: true, Verbs: metav1.Verbs{"get", "list"}}}},
		{GroupVersion: "aks.clusterconfig.azure.com/v1beta1", APIResources: []metav1.APIResource{{Name: "extensionconfigs", Kind: "ExtensionConfig", Namespaced: true, Verbs: readVerbs}}},
		{GroupVersion: "cilium.io/v2", APIResources: []metav1.APIResource{{Name: "ciliumnetworkpolicies", Kind: "CiliumNetworkPolicy", Namespaced: true, Verbs: readVerbs}}},
		{GroupVersion: "shop.acme.example.com/v1", APIResources: []metav1.APIResource{
			{Name: "carts", Kind: "Cart", Namespaced: true, Verbs: readVerbs},
			{Name: "carts/status", Kind: "Cart", Namespaced: true, Verbs: metav1.Verbs{"get"}},
			{Name: "orders", Kind: "Order", Namespaced: true, Verbs: readVerbs},
		}},
	}}}
}

// chartGrants are the grants the chart's ClusterRole gives the acme cluster, CRD groups and all, but for shop.acme.example.com, installed after it
var chartGrants = []grant{
	{group: "apps", resource: "*", verb: "list"},
	{group: "cilium.io", resource: "*", verb: "list"},
}

// check that the check finds the CRD group the ClusterRole doesn't grant, with its kinds, and nothing expected: Secrets, runtime state, computed metrics or aks.clusterconfig.azure.com
func TestUnreadGroups(t *testing.T) {
	f := newFakeAuthz(chartGrants)
	c := f.check()
	c.Discovery = fakeServed()
	unread, granted, err := c.Unread(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []UnreadGroup{{Group: "shop.acme.example.com", Kinds: []string{"Cart", "Order"}}}
	if !slices.EqualFunc(unread, want, sameUnread) {
		t.Fatalf("unread %+v, want %+v", unread, want)
	}
	if !slices.Equal(granted, []string{"cilium.io"}) {
		t.Fatalf("granted %v, want cilium.io", granted)
	}
	// the types the rules don't allow are asked about in every namespace, as a webhook authorizer can allow what rules don't list
	var asked []string
	for _, a := range f.access {
		asked = append(asked, a.Group+"/"+a.Resource)
		if a.Namespace != "" || a.Verb != "list" {
			t.Errorf("asked %s %s/%s in namespace %q, want list in every namespace", a.Verb, a.Group, a.Resource, a.Namespace)
		}
	}
	slices.Sort(asked)
	if !slices.Equal(asked, []string{"shop.acme.example.com/carts", "shop.acme.example.com/orders"}) {
		t.Fatalf("access reviews asked %v, want only the two types the rules don't allow", asked)
	}
}

// check that a type an access review allows, as EKS access policies do outside RBAC's rules, isn't a gap
func TestUnreadGroupsWebhookAllows(t *testing.T) {
	f := newFakeAuthz(append(slices.Clone(chartGrants), grant{group: "shop.acme.example.com", resource: "carts", verb: "list", accessOnly: true},
		grant{group: "shop.acme.example.com", resource: "orders", verb: "list", accessOnly: true}))
	c := f.check()
	c.Discovery = fakeServed()
	unread, _, err := c.Unread(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(unread) != 0 {
		t.Fatalf("unread %+v, want none when access reviews allow every type", unread)
	}
}

// check that without discovery theres no check, as in tests and outside a cluster
func TestUnreadGroupsWithoutDiscovery(t *testing.T) {
	unread, granted, err := newFakeAuthz(nil).check().Unread(context.Background())
	if err != nil || unread != nil || granted != nil {
		t.Fatalf("got %v %v %v, want nothing", unread, granted, err)
	}
}

// unreadSnapshot is a snapshot of the acme cluster with a CRD for shop.acme.example.com and cilium.io, an aggregated API for subresources.kubevirt.io,
// and the types the capture was refused everywhere
func unreadSnapshot() *snapshotv1alpha1.Snapshot {
	forbidden := snapshotv1alpha1.UnreadReason_UNREAD_REASON_FORBIDDEN
	return &snapshotv1alpha1.Snapshot{
		Resources: []*snapshotv1alpha1.Resource{
			{ApiVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "carts.shop.acme.example.com",
				ManifestJson: `{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","spec":{"group":"shop.acme.example.com","names":{"kind":"Cart"}}}`},
			{ApiVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "ciliumnetworkpolicies.cilium.io",
				ManifestJson: `{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","spec":{"group":"cilium.io"}}`},
			{ApiVersion: "apiregistration.k8s.io/v1", Kind: "APIService", Name: "v1.subresources.kubevirt.io",
				ManifestJson: `{"apiVersion":"apiregistration.k8s.io/v1","kind":"APIService","spec":{"group":"subresources.kubevirt.io","service":{"namespace":"kubevirt","name":"virt-api"}}}`},
			{ApiVersion: "apiregistration.k8s.io/v1", Kind: "APIService", Name: "v1.apps",
				ManifestJson: `{"apiVersion":"apiregistration.k8s.io/v1","kind":"APIService","spec":{"group":"apps"}}`},
		},
		Scope: &snapshotv1alpha1.ReadScope{Unread: []*snapshotv1alpha1.Unread{
			// the capture was refused a type the check didn't find, a type in one namespace only, and ones it never reads
			{Group: "billing.acme.example.com", Kind: "Invoice", Reason: forbidden},
			{Group: "shop.acme.example.com", Kind: "Order", Reason: forbidden},
			{Group: "subresources.kubevirt.io", Kind: "VirtualMachineInstance", Reason: forbidden},
			{Group: "returns.acme.example.com", Kind: "Return", Namespace: "shop", Reason: forbidden},
			{Group: "aks.clusterconfig.azure.com", Kind: "ExtensionConfig", Reason: forbidden},
			{Group: "metrics.k8s.io", Kind: "PodMetrics", Reason: forbidden},
			{Kind: "Secret", Reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_BY_DESIGN},
		}},
	}
}

// findingsWith gives back the snapshot's findings with the code
func findingsWith(s *snapshotv1alpha1.Snapshot, code string) []*snapshotv1alpha1.Finding {
	var out []*snapshotv1alpha1.Finding
	for _, f := range s.GetFindings() {
		if f.GetCode() == code {
			out = append(out, f)
		}
	}
	return out
}

// check that the snapshot names every group to fix in one finding with the exact helm upgrade, and each aggregated API apart, as optional, with its opt-in line
func TestUnreadFinding(t *testing.T) {
	a, _ := newTestAgent(t, &fakeDest{outcome: Delivered})
	a.SelfCheck = &SelfCheck{Namespace: "setdrift", ServiceAccount: "setdrift-agent"}
	a.Version = "v0.7.0"
	s := unreadSnapshot()
	a.unreadFinding(s, []UnreadGroup{{Group: "shop.acme.example.com", Kinds: []string{"Cart"}}}, []string{"cilium.io", "acme.example.com"})
	fix := findingsWith(s, snapshot.UnreadGroups)
	if len(fix) != 1 {
		t.Fatalf("%d UNREAD_GROUPS findings, want 1: %v", len(fix), s.GetFindings())
	}
	f := fix[0]
	if f.GetSeverity() != snapshotv1alpha1.Severity_SEVERITY_WARNING || !slices.Equal(f.GetNames(), []string{"billing.acme.example.com", "shop.acme.example.com"}) ||
		!slices.Equal(f.GetKinds(), []string{"Cart", "Invoice", "Order"}) || f.GetCount() != 2 {
		t.Fatalf("finding %v", f)
	}
	// billing has no CRD in the snapshot, so it goes in rbac.extraApiGroups with the group the ClusterRole grants that isn't a CRD's
	for _, want := range []string{
		"the agent can't read 2 API groups, so their objects aren't in this snapshot: billing.acme.example.com (Invoice), shop.acme.example.com (Cart, Order).",
		`run helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.7.0 -n setdrift --reuse-values --set-json 'rbac.extraApiGroups=["acme.example.com","billing.acme.example.com"]'.`,
		"rbac.extraApiGroups: [billing.acme.example.com, shop.acme.example.com]",
	} {
		if !strings.Contains(f.GetMessage(), want) {
			t.Errorf("the finding doesn't say %q:\n%s", want, f.GetMessage())
		}
	}
	for _, never := range []string{"aks.clusterconfig.azure.com", "metrics.k8s.io", "returns.acme.example.com", "Secret", "kubevirt"} {
		if strings.Contains(f.GetMessage(), never) {
			t.Errorf("the finding names %s:\n%s", never, f.GetMessage())
		}
	}
	opt := findingsWith(s, snapshot.UnreadAggregatedGroup)
	if len(opt) != 1 {
		t.Fatalf("%d UNREAD_AGGREGATED_GROUP findings, want 1: %v", len(opt), s.GetFindings())
	}
	// the gatekeeper's contract checks every finding's text for credentials, and these must pass it
	for _, f := range s.GetFindings() {
		if rule := contract.Detect(f.GetMessage()); rule != "" {
			t.Errorf("the gatekeeper's contract takes the finding for a credential (%s):\n%s", rule, f.GetMessage())
		}
	}
	o := opt[0]
	if o.GetSeverity() != snapshotv1alpha1.Severity_SEVERITY_INFO || !slices.Equal(o.GetNames(), []string{"subresources.kubevirt.io"}) {
		t.Fatalf("aggregated finding %v", o)
	}
	for _, want := range []string{
		"optional: subresources.kubevirt.io (VirtualMachineInstance) is an aggregated API, served by the Service kubevirt/virt-api",
		"like a VM's console",
		`--set-json 'rbac.extraApiGroups=["acme.example.com","subresources.kubevirt.io"]'`,
		"rbac.extraApiGroups: [subresources.kubevirt.io]",
	} {
		if !strings.Contains(o.GetMessage(), want) {
			t.Errorf("the aggregated finding doesn't say %q:\n%s", want, o.GetMessage())
		}
	}
}

// check that only CRD groups to fix get the plain helm upgrade, which looks every CRD's group up again, and a dev build names no chart version
func TestUnreadFindingCRDsOnly(t *testing.T) {
	a, _ := newTestAgent(t, &fakeDest{outcome: Delivered})
	a.Version = "v0.7.0-3-gabcdef0"
	s := &snapshotv1alpha1.Snapshot{Resources: unreadSnapshot().GetResources()[:1]}
	a.unreadFinding(s, []UnreadGroup{{Group: "shop.acme.example.com", Kinds: []string{"Cart"}}}, nil)
	fix := findingsWith(s, snapshot.UnreadGroups)
	if len(fix) != 1 || !strings.Contains(fix[0].GetMessage(), "run helm upgrade <release> <chart> -n <namespace> --reuse-values. With Argo CD or helm template, add it to your values") {
		t.Fatalf("findings %v", s.GetFindings())
	}
}

// check that a snapshot carries nothing when the agent reads every group
func TestUnreadFindingNone(t *testing.T) {
	a, _ := newTestAgent(t, &fakeDest{outcome: Delivered})
	s := &snapshotv1alpha1.Snapshot{Scope: &snapshotv1alpha1.ReadScope{Unread: []*snapshotv1alpha1.Unread{
		{Kind: "Secret", Reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_BY_DESIGN},
		{Group: "aks.clusterconfig.azure.com", Kind: "ExtensionConfig", Reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_FORBIDDEN},
	}}}
	a.unreadFinding(s, nil, nil)
	if len(s.GetFindings()) != 0 {
		t.Fatalf("findings %v, want none", s.GetFindings())
	}
}

// check that the agent checks its groups with its permissions, reports them with its health, and each snapshot it sends carries the finding
func TestAgentReportsUnreadGroups(t *testing.T) {
	d := &fakeDest{outcome: Delivered}
	a, _ := newTestAgent(t, d)
	f := newFakeAuthz(chartGrants)
	a.SelfCheck = f.check()
	a.SelfCheck.Discovery = fakeServed()
	ctx := context.Background()
	if err := a.CheckPermissions(ctx); err != nil {
		t.Fatal(err)
	}
	if got := unreadOf(a.permissions); len(got) != 1 || got[0].Group != "shop.acme.example.com" {
		t.Fatalf("the health report's unread groups are %+v", got)
	}
	a.Snapshot(ctx, true)
	a.Drain(ctx)
	if len(d.got) != 1 {
		t.Fatalf("sent %d snapshots, want 1", len(d.got))
	}
	body, err := snapshot.Decompress(d.got[0].Body)
	if err != nil {
		t.Fatal(err)
	}
	s, err := snapshot.Unmarshal(body)
	if err != nil {
		t.Fatal(err)
	}
	fix := findingsWith(s, snapshot.UnreadGroups)
	if len(fix) != 1 || !slices.Equal(fix[0].GetNames(), []string{"shop.acme.example.com"}) {
		t.Fatalf("the snapshot's findings are %v", s.GetFindings())
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests the agent's check of the API groups it can't read, against a fake discovery client and the fake API server of selfcheck_test.go,
// and the findings each snapshot carries: one UNREAD_GROUPS to fix, and an optional UNREAD_AGGREGATED_GROUP per aggregated API

package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	authorizationv1 "k8s.io/api/authorization/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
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
	unread, plurals, err := c.Unread(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []UnreadGroup{{Group: "shop.acme.example.com", Kinds: []string{"Cart", "Order"}}}
	if !slices.EqualFunc(unread, want, sameUnread) {
		t.Fatalf("unread %+v, want %+v", unread, want)
	}
	if plurals[schema.GroupKind{Group: "shop.acme.example.com", Kind: "Cart"}] == "" || len(plurals) != 2 {
		t.Fatalf("plurals %v, want the two unread kinds'", plurals)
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
	unread, plurals, err := newFakeAuthz(nil).check().Unread(context.Background())
	if err != nil || unread != nil || plurals != nil {
		t.Fatalf("got %v %v %v, want nothing", unread, plurals, err)
	}
}

// check that a rule limited to names doesn't count, since the capture lists every object of a type
func TestUnreadGroupsNamedRule(t *testing.T) {
	f := newFakeAuthz(append(slices.Clone(chartGrants), grant{group: "shop.acme.example.com", resource: "carts", verb: "list", names: []string{"acme-cart"}},
		grant{group: "shop.acme.example.com", resource: "orders", verb: "list"}))
	c := f.check()
	c.Discovery = fakeServed()
	unread, _, err := c.Unread(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []UnreadGroup{{Group: "shop.acme.example.com", Kinds: []string{"Cart"}}}
	if !slices.EqualFunc(unread, want, sameUnread) {
		t.Fatalf("unread %+v, want %+v", unread, want)
	}
}

// check that a RoleBinding in the agent's own namespace, whose rules show in the rules review there, isn't taken for a grant across the cluster
func TestUnreadGroupsNamespaceGrant(t *testing.T) {
	sa := rbacv1.Subject{Kind: rbacv1.ServiceAccountKind, Name: "setdrift-agent", Namespace: "setdrift"}
	f := newFakeAuthz(append(slices.Clone(chartGrants), grant{group: "", resource: "configmaps", verb: "list"}, grant{group: "", resource: "pods", verb: "list"},
		grant{ns: "setdrift", group: "shop.acme.example.com", resource: "carts", verb: "list"},
		grant{ns: "setdrift", group: "shop.acme.example.com", resource: "orders", verb: "list"}), roleBinding("setdrift", "acme-shop-reader", sa))
	c := f.check()
	c.Discovery = fakeServed()
	unread, _, err := c.Unread(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []UnreadGroup{{Group: "shop.acme.example.com", Kinds: []string{"Cart", "Order"}}}
	if !slices.EqualFunc(unread, want, sameUnread) {
		t.Fatalf("unread %+v, want %+v", unread, want)
	}
}

// check that the access reviews' answers are kept until the agent's ClusterRole changes
func TestUnreadGroupsCache(t *testing.T) {
	role := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "setdrift-agent", ResourceVersion: "1"}}
	f := newFakeAuthz(chartGrants, role)
	c := f.check()
	c.Discovery = fakeServed()
	ctx := context.Background()
	asked := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.access)
	}
	for range 2 {
		if _, _, err := c.Unread(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := asked(); n != 2 {
		t.Fatalf("asked %d access reviews over two checks, want the 2 of the first", n)
	}
	role.ResourceVersion = "2"
	if _, err := f.RbacV1().ClusterRoles().Update(ctx, role, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	unread, _, err := c.Unread(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := asked(); n != 4 || len(unread) != 1 {
		t.Fatalf("after a helm upgrade asked %d access reviews in all, want 4, and found %+v", n, unread)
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

// lookupAgent gives back a test agent for the release setdrift-agent in setdrift at v0.7.0, its chart looking CRD groups up at install
func lookupAgent(t *testing.T) *Agent {
	t.Helper()
	a, _ := newTestAgent(t, &fakeDest{outcome: Delivered})
	a.SelfCheck = &SelfCheck{Namespace: "setdrift", ServiceAccount: "setdrift-agent"}
	a.Version = "v0.7.0"
	a.RBACMode = RBACLookup
	return a
}

// mustSay fails the test for each part the message lacks
func mustSay(t *testing.T, msg string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(msg, p) {
			t.Errorf("the message doesn't say %q:\n%s", p, msg)
		}
	}
}

// mustNotSay fails the test for each part the message has
func mustNotSay(t *testing.T, msg string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if strings.Contains(msg, p) {
			t.Errorf("the message says %q:\n%s", p, msg)
		}
	}
}

// testPlurals are the resource names discovery gives the check for the kinds in unreadSnapshot
var testPlurals = map[schema.GroupKind]string{
	{Group: "billing.acme.example.com", Kind: "Invoice"}:                "invoices",
	{Group: "shop.acme.example.com", Kind: "Cart"}:                      "carts",
	{Group: "shop.acme.example.com", Kind: "Order"}:                     "orders",
	{Group: "subresources.kubevirt.io", Kind: "VirtualMachineInstance"}: "virtualmachineinstances",
	{Group: "metrics.acme.example.com", Kind: "Usage"}:                  "usages",
	{Group: "batch", Kind: "Job"}:                                       "jobs",
}

// usageOptIn is a resource rbac.extraApiResources opts in, which every command must keep
var usageOptIn = []APIResource{{Group: "usage.acme.example.com", Resource: "usages"}}

// check that the snapshot names every group to fix in one finding with the exact helm upgrade, and each aggregated resource apart, as optional, with its opt-in command
func TestUnreadFinding(t *testing.T) {
	a := lookupAgent(t)
	a.ExtraResources = usageOptIn
	s := unreadSnapshot()
	a.unreadFinding(s, unreadState{checked: []UnreadGroup{{Group: "shop.acme.example.com", Kinds: []string{"Cart"}}}, plurals: testPlurals, apiServices: true})
	fix := findingsWith(s, snapshot.UnreadGroups)
	if len(fix) != 1 {
		t.Fatalf("%d UNREAD_GROUPS findings, want 1: %v", len(fix), s.GetFindings())
	}
	f := fix[0]
	if f.GetSeverity() != snapshotv1alpha1.Severity_SEVERITY_WARNING || !slices.Equal(f.GetNames(), []string{"billing.acme.example.com", "shop.acme.example.com"}) ||
		!slices.Equal(f.GetKinds(), []string{"Cart", "Invoice", "Order"}) || f.GetCount() != 2 {
		t.Fatalf("finding %v", f)
	}
	// billing has no CRD in the snapshot, so its resource goes in rbac.extraApiResources beside the opt-in there now; the CRD group comes back with the lookup
	mustSay(t, f.GetMessage(),
		"the agent can't read 2 API groups, so their objects aren't in this snapshot: billing.acme.example.com (Invoice), shop.acme.example.com (Cart, Order).",
		`run helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.7.0 -n setdrift --reset-then-reuse-values --set-json 'rbac.extraApiResources=[{"group":"billing.acme.example.com","resource":"invoices"},{"group":"usage.acme.example.com","resource":"usages"}]'.`,
		"set rbac.extraApiResources in your values to [{group: billing.acme.example.com, resource: invoices}, {group: usage.acme.example.com, resource: usages}].")
	mustNotSay(t, f.GetMessage(), "aks.clusterconfig.azure.com", "metrics.k8s.io", "returns.acme.example.com", "Secret", "kubevirt", "cilium.io", "carts", "extraApiGroups")
	opt := findingsWith(s, snapshot.UnreadAggregatedResource)
	if len(opt) != 1 {
		t.Fatalf("%d UNREAD_AGGREGATED_RESOURCE findings, want 1: %v", len(opt), s.GetFindings())
	}
	o := opt[0]
	if o.GetSeverity() != snapshotv1alpha1.Severity_SEVERITY_INFO || !slices.Equal(o.GetNames(), []string{"subresources.kubevirt.io/virtualmachineinstances"}) ||
		!slices.Equal(o.GetKinds(), []string{"VirtualMachineInstance"}) {
		t.Fatalf("aggregated finding %v", o)
	}
	// its command grants the fix's resources too, so running both, in either order, leaves nothing out
	mustSay(t, o.GetMessage(),
		"optional: virtualmachineinstances in subresources.kubevirt.io (VirtualMachineInstance) is served by an aggregated API, the Service kubevirt/virt-api",
		"like a VM's console", "never a whole group or a subresource",
		`--set-json 'rbac.extraApiResources=[{"group":"billing.acme.example.com","resource":"invoices"},{"group":"subresources.kubevirt.io","resource":"virtualmachineinstances"},{"group":"usage.acme.example.com","resource":"usages"}]'`,
		"also grants any resources the UNREAD_GROUPS finding names", "run one, then take the next from the following snapshot's findings")
	// the gatekeeper's contract checks every finding's text for credentials, and these must pass it
	for _, f := range s.GetFindings() {
		if rule := contract.Detect(f.GetMessage()); rule != "" {
			t.Errorf("the gatekeeper's contract takes the finding for a credential (%s):\n%s", rule, f.GetMessage())
		}
	}
}

// check that each resource of an aggregated group is its own optional finding with its own opt-in, and that one whose name the agent couldn't tell gets kubectl api-resources
func TestUnreadFindingAggregatedEach(t *testing.T) {
	a := lookupAgent(t)
	s := &snapshotv1alpha1.Snapshot{}
	a.unreadFinding(s, unreadState{checked: []UnreadGroup{{Group: "metrics.acme.example.com", Kinds: []string{"Sample", "Usage", "Window"}}}, apiServices: true,
		plurals: map[schema.GroupKind]string{
			{Group: "metrics.acme.example.com", Kind: "Usage"}:  "usages",
			{Group: "metrics.acme.example.com", Kind: "Sample"}: "samples",
		},
		aggregated: map[string]string{"metrics.acme.example.com": "the Service acme/metrics-api"}})
	opt := findingsWith(s, snapshot.UnreadAggregatedResource)
	if len(opt) != 3 || len(findingsWith(s, snapshot.UnreadGroups)) != 0 {
		t.Fatalf("findings %v", s.GetFindings())
	}
	if !slices.Equal(opt[0].GetNames(), []string{"metrics.acme.example.com/samples"}) || !slices.Equal(opt[1].GetNames(), []string{"metrics.acme.example.com/usages"}) {
		t.Fatalf("each resource isn't its own finding: %v", opt)
	}
	mustSay(t, opt[0].GetMessage(), `'rbac.extraApiResources=[{"group":"metrics.acme.example.com","resource":"samples"}]'`)
	mustNotSay(t, opt[0].GetMessage(), "usages")
	mustSay(t, opt[1].GetMessage(), `'rbac.extraApiResources=[{"group":"metrics.acme.example.com","resource":"usages"}]'`)
	if !slices.Equal(opt[2].GetNames(), []string{"metrics.acme.example.com"}) || !slices.Equal(opt[2].GetKinds(), []string{"Window"}) {
		t.Fatalf("the kind without a name isn't held apart: %v", opt[2])
	}
	mustSay(t, opt[2].GetMessage(), "kubectl api-resources --api-group=metrics.acme.example.com -o name", "{group: metrics.acme.example.com, resource: NAME}")
	mustNotSay(t, opt[2].GetMessage(), "helm upgrade")
}

// check the command follows the chart's rbac mode: off and rendered need every resource in rbac.extraApiResources, CRD groups' too, and keep the opt-ins there now;
// rendered gives only the values line, and manual the rules to add
func TestUnreadFindingModes(t *testing.T) {
	both := `[{"group":"billing.acme.example.com","resource":"invoices"},{"group":"shop.acme.example.com","resource":"carts"},{"group":"shop.acme.example.com","resource":"orders"},{"group":"usage.acme.example.com","resource":"usages"}]`
	for _, c := range []struct {
		mode     string
		say, not []string
	}{
		{RBACOff, []string{`--set-json 'rbac.extraApiResources=` + both + `'`, "With Argo CD"}, nil},
		{RBACRendered, []string{"rendered without a cluster", "{group: shop.acme.example.com, resource: orders}"}, []string{"helm upgrade"}},
		{"", []string{`--set-json 'rbac.extraApiResources=[{"group":"billing.acme.example.com","resource":"invoices"},{"group":"usage.acme.example.com","resource":"usages"}]'`, "With Argo CD"}, nil},
		{RBACManual, []string{"rbac.create=false", "billing.acme.example.com: invoices; shop.acme.example.com: carts, orders; usage.acme.example.com: usages."}, []string{"helm upgrade", "rbac.extraApiResources"}},
	} {
		a := lookupAgent(t)
		a.RBACMode = c.mode
		a.ExtraResources = usageOptIn
		s := unreadSnapshot()
		a.unreadFinding(s, unreadState{checked: []UnreadGroup{{Group: "shop.acme.example.com", Kinds: []string{"Cart"}}}, plurals: testPlurals, apiServices: true})
		msg := findingsWith(s, snapshot.UnreadGroups)[0].GetMessage()
		mustSay(t, msg, c.say...)
		mustNotSay(t, msg, c.not...)
	}
}

// check that only CRD groups to fix get the plain helm upgrade, which looks every CRD's group up again, and a dev build names no chart version, with placeholders in capitals
func TestUnreadFindingCRDsOnly(t *testing.T) {
	a, _ := newTestAgent(t, &fakeDest{outcome: Delivered})
	a.Version = "v0.7.0-3-gabcdef0"
	a.RBACMode = RBACLookup
	s := &snapshotv1alpha1.Snapshot{Resources: unreadSnapshot().GetResources()[:1]}
	a.unreadFinding(s, unreadState{checked: []UnreadGroup{{Group: "shop.acme.example.com", Kinds: []string{"Cart"}}}, apiServices: true})
	fix := findingsWith(s, snapshot.UnreadGroups)
	if len(fix) != 1 {
		t.Fatalf("findings %v", s.GetFindings())
	}
	mustSay(t, fix[0].GetMessage(), "run helm upgrade RELEASE CHART -n NAMESPACE --reset-then-reuse-values.")
	mustNotSay(t, fix[0].GetMessage(), "--set-json", "<", "Argo CD")
}

// check that the command never holds a resource the chart refuses, or a name that could end the shell's quote, whatever RBAC_EXTRA_RESOURCES holds
func TestUnreadFindingCommandResources(t *testing.T) {
	a := lookupAgent(t)
	r := func(g, res string) APIResource { return APIResource{Group: g, Resource: res} }
	a.ExtraResources = []APIResource{r("aks.clusterconfig.azure.com", "things"), r("", "configmaps"), r("acme.example.com", "secrets"), r("acme.example.com", "a/b"),
		r("Bad_Group'; rm -rf /", "x"), r("acme.example.com", "widgets")}
	s := unreadSnapshot()
	a.unreadFinding(s, unreadState{plurals: testPlurals, apiServices: true})
	msg := findingsWith(s, snapshot.UnreadGroups)[0].GetMessage()
	mustSay(t, msg, `'rbac.extraApiResources=[{"group":"acme.example.com","resource":"widgets"},{"group":"billing.acme.example.com","resource":"invoices"}]'`)
	mustNotSay(t, msg, "aks.clusterconfig", "configmaps", "secrets", "a/b", "Bad_Group", "rm -rf")
}

// check that a kind whose resource the agent couldn't tell is left out of the command, with kubectl api-resources to find it
func TestUnreadFindingUnnamed(t *testing.T) {
	a := lookupAgent(t)
	s := unreadSnapshot()
	a.unreadFinding(s, unreadState{apiServices: true})
	msg := findingsWith(s, snapshot.UnreadGroups)[0].GetMessage()
	// the helm upgrade still grants the CRD group, the lookup finds it
	mustSay(t, msg, "run helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.7.0 -n setdrift --reset-then-reuse-values.",
		"couldn't tell the resource names of billing.acme.example.com (Invoice)", "kubectl api-resources --api-group=billing.acme.example.com -o name")
	mustNotSay(t, msg, "--set-json")
	// without the lookup there's no command to give
	a.RBACMode = RBACOff
	s = &snapshotv1alpha1.Snapshot{Scope: unreadSnapshot().GetScope()}
	a.unreadFinding(s, unreadState{apiServices: true})
	msg = findingsWith(s, snapshot.UnreadGroups)[0].GetMessage()
	mustSay(t, msg, "add their resources to rbac.extraApiResources.", "kubectl api-resources --api-group=shop.acme.example.com -o name")
	mustNotSay(t, msg, "helm upgrade")
}

// check that the core group, which rbac.extraApiResources can't add to, and a group named oddly, are left to LIST_FAILED, and a type the capture listed is no gap
func TestUnreadFindingLeftOut(t *testing.T) {
	a := lookupAgent(t)
	forbidden := snapshotv1alpha1.UnreadReason_UNREAD_REASON_FORBIDDEN
	s := &snapshotv1alpha1.Snapshot{Scope: &snapshotv1alpha1.ReadScope{
		Unread: []*snapshotv1alpha1.Unread{
			{Kind: "Secret", Reason: forbidden},
			{Kind: "ConfigMap", Reason: forbidden},
			{Group: "Shop_Acme", Kind: "Cart", Reason: forbidden},
		},
		Listed: []*snapshotv1alpha1.ListedType{{Group: "shop.acme.example.com", Kind: "Cart"}},
	}}
	// the check's answer kept from before says Cart can't be read, but this capture listed it
	a.unreadFinding(s, unreadState{checked: []UnreadGroup{{Group: "shop.acme.example.com", Kinds: []string{"Cart"}}}, apiServices: true})
	if len(s.GetFindings()) != 0 {
		t.Fatalf("findings %v, want none", s.GetFindings())
	}
}

// check that split topology's command passes the ServiceAccount keys, as every upgrade of it must
func TestUnreadFindingSplit(t *testing.T) {
	a := lookupAgent(t)
	a.Collector = true
	s := unreadSnapshot()
	a.unreadFinding(s, unreadState{plurals: testPlurals, apiServices: true})
	mustSay(t, findingsWith(s, snapshot.UnreadGroups)[0].GetMessage(), "--set-file gatekeeper.serviceAccountKeys=keys.json.", "kubectl get --raw /openid/v1/jwks")
}

// check that a cluster with more groups and kinds than fit keeps every finding well inside what the gatekeeper's contract takes in a string,
// with the lists cut short and counted, and a command too long to show turned into the values file to edit
func TestUnreadFindingSize(t *testing.T) {
	a := lookupAgent(t)
	a.Collector = true
	var kinds []string
	for i := range 150 {
		kinds = append(kinds, fmt.Sprintf("Kind%03d%s", i, strings.Repeat("X", 55)))
	}
	var checked []UnreadGroup
	var extra []APIResource
	plurals := map[schema.GroupKind]string{}
	name := func(prefix string, i int) string {
		return fmt.Sprintf("%s%03d.%s.%s.%s.example.com", prefix, i, strings.Repeat("x", 60), strings.Repeat("y", 60), strings.Repeat("z", 60))
	}
	for i := range 200 {
		checked = append(checked, UnreadGroup{Group: name("g", i), Kinds: kinds})
		extra = append(extra, APIResource{Group: name("h", i), Resource: "things"})
		for _, k := range kinds {
			plurals[schema.GroupKind{Group: name("g", i), Kind: k}] = strings.ToLower(k)
		}
	}
	s := &snapshotv1alpha1.Snapshot{}
	for i := range 5 {
		g := name("agg", i)
		checked = append(checked, UnreadGroup{Group: g, Kinds: kinds})
		for _, k := range kinds {
			plurals[schema.GroupKind{Group: g, Kind: k}] = strings.ToLower(k)
		}
		s.Resources = append(s.Resources, &snapshotv1alpha1.Resource{ApiVersion: "apiregistration.k8s.io/v1", Kind: "APIService",
			ManifestJson: `{"spec":{"group":"` + g + `","service":{"namespace":"acme","name":"api"}}}`})
	}
	a.ExtraResources = extra
	a.unreadFinding(s, unreadState{checked: checked, plurals: plurals, apiServices: true})
	// 750 aggregated resources, cut to the most findings one snapshot holds
	if len(findingsWith(s, snapshot.UnreadGroups)) != 1 || len(findingsWith(s, snapshot.UnreadAggregatedResource)) != maxAggregatedFindings {
		t.Fatalf("findings %d", len(s.GetFindings()))
	}
	for _, f := range s.GetFindings() {
		if len(f.GetMessage()) > maxFindingText || len(f.GetMessage()) > contract.MaxString {
			t.Errorf("%s is %d bytes, past %d", f.GetCode(), len(f.GetMessage()), maxFindingText)
		}
		if rule := contract.Detect(f.GetMessage()); rule != "" {
			t.Errorf("the contract takes %s for a credential (%s)", f.GetCode(), rule)
		}
		for _, n := range append(slices.Clone(f.GetNames()), f.GetKinds()...) {
			if len(n) > contract.MaxString {
				t.Errorf("%s names a string of %d bytes", f.GetCode(), len(n))
			}
		}
		mustSay(t, f.GetMessage(), "-f VALUES", "too long to set on the command line", oneAtATime)
		// the shares keep the real message inside maxFindingText, so capText never cuts it
		if strings.HasSuffix(f.GetMessage(), "...") {
			t.Errorf("%s was cut short", f.GetCode())
		}
		mustNotSay(t, f.GetMessage(), "--set-json")
	}
	fix := findingsWith(s, snapshot.UnreadGroups)[0]
	mustSay(t, fix.GetMessage(), "and 19", "more kinds", "the resources of this finding's names")
	if len(fix.GetNames()) != 200 {
		t.Errorf("the finding's names hold %d groups, want all 200", len(fix.GetNames()))
	}
}

// check that a snapshot carries nothing when the agent reads every group
func TestUnreadFindingNone(t *testing.T) {
	a, _ := newTestAgent(t, &fakeDest{outcome: Delivered})
	s := &snapshotv1alpha1.Snapshot{Scope: &snapshotv1alpha1.ReadScope{Unread: []*snapshotv1alpha1.Unread{
		{Kind: "Secret", Reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_BY_DESIGN},
		{Group: "aks.clusterconfig.azure.com", Kind: "ExtensionConfig", Reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_FORBIDDEN},
	}}}
	a.unreadFinding(s, unreadState{plurals: testPlurals, apiServices: true})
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
	a.SelfCheck.Dynamic = fakeAPIServices()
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

// fakeAPIServices is a fake dynamic client serving the APIServices given
func fakeAPIServices(objs ...runtime.Object) *dynamicfake.FakeDynamicClient {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{apiServicesGVR: "APIServiceList"}, objs...)
}

// apiService is an APIService for the group, handed to the Service when one is given, the API server's own when it isn't
func apiService(group string, service ...string) *unstructured.Unstructured {
	spec := map[string]any{"group": group, "version": "v1"}
	if len(service) == 2 {
		spec["service"] = map[string]any{"namespace": service[0], "name": service[1]}
	}
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apiregistration.k8s.io/v1", "kind": "APIService",
		"metadata": map[string]any{"name": "v1." + group}, "spec": spec}}
}

// check that the check reads the aggregated APIs from the APIServices, a Service named only when its name is one Kubernetes allows, and says when it can't
func TestSelfCheckAggregated(t *testing.T) {
	ctx := context.Background()
	c := &SelfCheck{Dynamic: fakeAPIServices(apiService("apps"), apiService("metrics.acme.example.com", "acme", "metrics-api"),
		apiService("odd.acme.example.com", "acme", "Bad_Name"))}
	got, ok := c.Aggregated(ctx)
	want := map[string]string{"metrics.acme.example.com": "the Service acme/metrics-api", "odd.acme.example.com": "a Service"}
	if !ok || !maps.Equal(got, want) {
		t.Fatalf("aggregated %v %v, want %v", got, ok, want)
	}
	if _, ok := (&SelfCheck{}).Aggregated(ctx); ok {
		t.Error("a check without a dynamic client says it read the APIServices")
	}
	refused := fakeAPIServices()
	refused.PrependReactor("list", "apiservices", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("apiservices.apiregistration.k8s.io is forbidden")
	})
	if _, ok := (&SelfCheck{Dynamic: refused}).Aggregated(ctx); ok {
		t.Error("a refused list says it read the APIServices")
	}
}

// check that the check's APIServices make a group optional when the snapshot holds none of them
func TestUnreadFindingCheckedAggregated(t *testing.T) {
	a := lookupAgent(t)
	s := &snapshotv1alpha1.Snapshot{}
	a.unreadFinding(s, unreadState{checked: []UnreadGroup{{Group: "metrics.acme.example.com", Kinds: []string{"Usage"}}}, apiServices: true,
		aggregated: map[string]string{"metrics.acme.example.com": "the Service acme/metrics-api"}})
	opt := findingsWith(s, snapshot.UnreadAggregatedResource)
	if len(opt) != 1 || len(findingsWith(s, snapshot.UnreadGroups)) != 0 {
		t.Fatalf("findings %v", s.GetFindings())
	}
	mustSay(t, opt[0].GetMessage(), "is served by an aggregated API, the Service acme/metrics-api", "imagestreams/secrets", "never a whole group")
}

// check that a group a CRD has and an aggregated API serves is optional, never in the fix's command, since the APIService takes its version
func TestUnreadFindingCRDAndAggregated(t *testing.T) {
	a := lookupAgent(t)
	s := unreadSnapshot()
	a.unreadFinding(s, unreadState{checked: []UnreadGroup{{Group: "shop.acme.example.com", Kinds: []string{"Cart"}}}, apiServices: true,
		aggregated: map[string]string{"shop.acme.example.com": "the Service acme/shop-api"}})
	for _, f := range findingsWith(s, snapshot.UnreadGroups) {
		if slices.Contains(f.GetNames(), "shop.acme.example.com") {
			t.Fatalf("the fix names the aggregated group: %v", f)
		}
		mustNotSay(t, f.GetMessage(), "shop.acme.example.com")
	}
	var names []string
	for _, f := range findingsWith(s, snapshot.UnreadAggregatedResource) {
		names = append(names, f.GetNames()...)
	}
	if !slices.Contains(names, "shop.acme.example.com") {
		t.Fatalf("the aggregated group isn't optional: %v", s.GetFindings())
	}
}

// check that when neither the check nor the snapshot read the APIServices, a group that isn't built in, a CRD's too, is held back as optional, never in the fix's command,
// since the chart's lookup leaves out a CRD group an aggregated API serves, and a built-in one is still fixed
func TestUnreadFindingUnknownAggregated(t *testing.T) {
	a := lookupAgent(t)
	s := &snapshotv1alpha1.Snapshot{Resources: unreadSnapshot().GetResources()[:1]}
	a.unreadFinding(s, unreadState{checked: []UnreadGroup{
		{Group: "shop.acme.example.com", Kinds: []string{"Cart"}},
		{Group: "metrics.acme.example.com", Kinds: []string{"Usage"}},
		{Group: "batch", Kinds: []string{"Job"}},
	}})
	fix := findingsWith(s, snapshot.UnreadGroups)
	if len(fix) != 1 || !slices.Equal(fix[0].GetNames(), []string{"batch"}) {
		t.Fatalf("fix findings %v", s.GetFindings())
	}
	mustNotSay(t, fix[0].GetMessage(), "metrics.acme.example.com", "shop.acme.example.com")
	opt := findingsWith(s, snapshot.UnreadAggregatedResource)
	if len(opt) != 2 || !slices.Equal(opt[0].GetNames(), []string{"metrics.acme.example.com"}) || !slices.Equal(opt[1].GetNames(), []string{"shop.acme.example.com"}) {
		t.Fatalf("optional findings %v", s.GetFindings())
	}
	mustSay(t, opt[0].GetMessage(), "couldn't read the cluster's APIServices, so it can't tell if metrics.acme.example.com (Usage) is served by an aggregated API")
	mustSay(t, opt[1].GetMessage(), "couldn't read the cluster's APIServices, so it can't tell if shop.acme.example.com (Cart) is served by an aggregated API")
	// a snapshot that listed the APIServices tells, so the group is fixed
	s = &snapshotv1alpha1.Snapshot{Scope: &snapshotv1alpha1.ReadScope{Listed: []*snapshotv1alpha1.ListedType{{Group: "apiregistration.k8s.io", Kind: "APIService"}}}}
	a.unreadFinding(s, unreadState{checked: []UnreadGroup{{Group: "metrics.acme.example.com", Kinds: []string{"Usage"}}}})
	if len(findingsWith(s, snapshot.UnreadGroups)) != 1 || len(findingsWith(s, snapshot.UnreadAggregatedResource)) != 0 {
		t.Fatalf("findings with the APIServices listed %v", s.GetFindings())
	}
}

// check that capText leaves a message inside maxFindingText as it is and cuts a longer one to fit, on a whole character
func TestCapText(t *testing.T) {
	short := strings.Repeat("a", maxFindingText)
	if capText(short) != short {
		t.Error("capText changed a message that fits")
	}
	got := capText(strings.Repeat("é", maxFindingText))
	if len(got) > maxFindingText || !strings.HasSuffix(got, "...") || !utf8.ValidString(got) {
		t.Errorf("capText gave back %d bytes, valid %v", len(got), utf8.ValidString(got))
	}
}

// check that the health report holds at most its share of groups and kinds
func TestHealthUnread(t *testing.T) {
	var groups []UnreadGroup
	for i := range maxHealthGroups + 5 {
		groups = append(groups, UnreadGroup{Group: fmt.Sprintf("g%03d.acme.example.com", i), Kinds: make([]string, maxHealthKinds+5)})
	}
	got := healthUnread(groups)
	if len(got) != maxHealthGroups || len(got[0].Kinds) != maxHealthKinds {
		t.Fatalf("health holds %d groups of %d kinds", len(got), len(got[0].Kinds))
	}
	if healthUnread(nil) != nil {
		t.Error("no groups gave back a list")
	}
}

func TestUnreadCheckErrorLeftOut(t *testing.T) {
	a, _ := newTestAgent(t, &fakeDest{outcome: Delivered})
	var logs bytes.Buffer
	a.Log = slog.New(slog.NewTextHandler(&logs, nil))
	f := newFakeAuthz(chartGrants)
	token := "ghp_" + strings.Repeat("a1B2", 9)
	f.PrependReactor("create", "selfsubjectaccessreviews", func(act k8stesting.Action) (bool, runtime.Object, error) {
		r := act.(k8stesting.CreateAction).GetObject().(*authorizationv1.SelfSubjectAccessReview)
		if r.Spec.ResourceAttributes.Group != "shop.acme.example.com" {
			return false, nil, nil
		}
		return true, nil, errors.New("denied for " + token)
	})
	a.SelfCheck = f.check()
	a.SelfCheck.Discovery = fakeServed()
	_ = a.CheckPermissions(context.Background())
	if !strings.Contains(logs.String(), "couldn't check which API groups it can read") {
		t.Fatalf("the failed check was not logged:\n%s", logs.String())
	}
	if strings.Contains(logs.String(), token) {
		t.Fatalf("the log holds the token:\n%s", logs.String())
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

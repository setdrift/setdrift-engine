// tests what the agent does with the chart's role syncer: the fix it gives for an unread CRD group, the groups its named rules grant,
// and the RBAC_POLICY_MISSING finding while the admission policy that bounds the syncer isn't in force

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"os"
	"slices"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
	"setdrift.io/setdrift-engine/internal/rolesync"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// syncAgent gives back a test agent whose chart runs the role syncer
func syncAgent(t *testing.T) *Agent {
	t.Helper()
	a := lookupAgent(t)
	a.RBACMode = RBACSync
	return a
}

// check that a CRD group the agent can't read yet gets the wait for the syncer, not a helm upgrade, and a group that isn't a CRD's still gets the command
func TestUnreadFindingSync(t *testing.T) {
	a := syncAgent(t)
	s := &snapshotv1alpha1.Snapshot{Resources: unreadSnapshot().GetResources()[:1]}
	a.unreadFinding(s, unreadState{checked: []UnreadGroup{{Group: "shop.acme.example.com", Kinds: []string{"Cart"}}}, apiServices: true})
	fix := findingsWith(s, snapshot.UnreadGroups)
	if len(fix) != 1 {
		t.Fatalf("findings %v", s.GetFindings())
	}
	mustSay(t, fix[0].GetMessage(), "wait for the role syncer, the CronJob setdrift-agent-roles in setdrift", "at its next hourly run",
		"kubectl -n setdrift get jobs -l app.kubernetes.io/name=setdrift-role-syncer", "RBAC_POLICY_MISSING")
	mustNotSay(t, fix[0].GetMessage(), "helm upgrade", "rbac.extraApiResources")

	// a group without a CRD goes through rbac.extraApiResources, beside the opt-ins there now
	s = unreadSnapshot()
	a.ExtraResources = usageOptIn
	a.unreadFinding(s, unreadState{plurals: testPlurals, apiServices: true})
	msg := findingsWith(s, snapshot.UnreadGroups)[0].GetMessage()
	mustSay(t, msg, `--set-json 'rbac.extraApiResources=[{"group":"billing.acme.example.com","resource":"invoices"},{"group":"usage.acme.example.com","resource":"usages"}]'`, "With Argo CD")
	mustNotSay(t, msg, "cilium.io", "carts")
	for _, f := range s.GetFindings() {
		if rule := contract.Detect(f.GetMessage()); rule != "" {
			t.Errorf("the gatekeeper's contract takes the finding for a credential (%s):\n%s", rule, f.GetMessage())
		}
	}
}

// check that the check of the policy runs with the self-check, its failure becomes an error finding on the next snapshot, and its return clears it
func TestPolicyFinding(t *testing.T) {
	d := &fakeDest{outcome: Delivered}
	a, _ := newTestAgent(t, d)
	f := newFakeAuthz(chartGrants)
	a.SelfCheck = f.check()
	a.RBACMode = RBACSync
	missing := errors.New("the admission policy that bounds the agent's roles isn't in force: the ValidatingAdmissionPolicy setdrift-agent-rbac is missing")
	var policyErr error = missing
	a.SelfCheck.Policy = func(context.Context) error { return policyErr }
	ctx := context.Background()
	if err := a.CheckPermissions(ctx); err != nil {
		t.Fatal(err)
	}
	s := &snapshotv1alpha1.Snapshot{}
	a.policyFinding(s, a.unread)
	got := findingsWith(s, snapshot.RBACPolicyMissing)
	if len(got) != 1 || got[0].GetSeverity() != snapshotv1alpha1.Severity_SEVERITY_ERROR || !slices.Equal(got[0].GetNames(), []string{"setdrift-agent-rbac"}) {
		t.Fatalf("findings %v", s.GetFindings())
	}
	mustSay(t, got[0].GetMessage(), "ValidatingAdmissionPolicy setdrift-agent-rbac is missing", "the CronJob setdrift-agent-roles in setdrift, writes nothing",
		"setdrift-agent-crds", "helm upgrade", "audit log")
	if rule := contract.Detect(got[0].GetMessage()); rule != "" {
		t.Errorf("the gatekeeper's contract takes the finding for a credential (%s)", rule)
	}
	// and the snapshot the agent sends carries it
	a.Snapshot(ctx, true)
	a.Drain(ctx)
	body, err := snapshot.Decompress(d.got[0].Body)
	if err != nil {
		t.Fatal(err)
	}
	sent, err := snapshot.Unmarshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(findingsWith(sent, snapshot.RBACPolicyMissing)) != 1 {
		t.Errorf("the sent snapshot's findings are %v", sent.GetFindings())
	}
	policyErr = nil
	if err := a.CheckPermissions(ctx); err != nil {
		t.Fatal(err)
	}
	s = &snapshotv1alpha1.Snapshot{}
	a.policyFinding(s, a.unread)
	if len(s.GetFindings()) != 0 {
		t.Errorf("with the policy back the findings are %v", s.GetFindings())
	}
}

// check that a built-in group's kind the agent can't read, one a newer Kubernetes added, gets a newer chart, never rbac.extraApiResources, which refuses built-in groups
func TestUnreadFindingBuiltin(t *testing.T) {
	a := syncAgent(t)
	s := &snapshotv1alpha1.Snapshot{}
	a.unreadFinding(s, unreadState{checked: []UnreadGroup{{Group: "apps", Kinds: []string{"Rollout"}}}, apiServices: true,
		plurals: map[schema.GroupKind]string{{Group: "apps", Kind: "Rollout"}: "rollouts"}})
	fix := findingsWith(s, snapshot.UnreadGroups)
	if len(fix) != 1 {
		t.Fatalf("findings %v", s.GetFindings())
	}
	mustSay(t, fix[0].GetMessage(), "upgrade to a newer chart", "apps (Rollout)")
	mustNotSay(t, fix[0].GetMessage(), "rbac.extraApiResources", "helm upgrade")
}

// check that the syncer's check failing becomes an RBAC_SYNC_FAILED error on the next snapshot, naming the role
func TestSyncerFinding(t *testing.T) {
	a := syncAgent(t)
	s := &snapshotv1alpha1.Snapshot{}
	a.syncerFinding(s, unreadState{syncer: "the ClusterRole setdrift-agent-crds isn't only the role syncer's, it's being deleted, held by acme.example.com/hold"})
	f := findingsWith(s, snapshot.RBACSyncFailed)
	if len(f) != 1 || f[0].GetSeverity() != snapshotv1alpha1.Severity_SEVERITY_ERROR || !slices.Equal(f[0].GetNames(), []string{"setdrift-agent-crds"}) {
		t.Fatalf("findings %v", s.GetFindings())
	}
	a.syncerFinding(s, unreadState{})
	if len(findingsWith(s, snapshot.RBACSyncFailed)) != 1 {
		t.Error("a passing check added a finding")
	}
}

// check that the wait names the syncer's next run, by the minute the chart set, the next hour's once this one's has passed
func TestUnreadFindingNextSync(t *testing.T) {
	a := syncAgent(t)
	m := 55
	a.SyncMinute = &m
	for now, want := range map[string]string{"2026-12-29T14:20:00Z": "at 14:55 UTC", "2026-12-29T14:55:00Z": "at 15:55 UTC", "2026-12-29T23:58:00Z": "at 00:55 UTC"} {
		at, _ := time.Parse(time.RFC3339, now)
		a.Now = func() time.Time { return at }
		s := &snapshotv1alpha1.Snapshot{Resources: unreadSnapshot().GetResources()[:1]}
		a.unreadFinding(s, unreadState{checked: []UnreadGroup{{Group: "shop.acme.example.com", Kinds: []string{"Cart"}}}, apiServices: true})
		mustSay(t, findingsWith(s, snapshot.UnreadGroups)[0].GetMessage(), "grants a new CRD at its next run, "+want+", and then at minute 55 of each hour")
	}
}

// crdWith gives back a CRD of shop.acme.example.com, kind and plural, whose served v1's spec is spec
func crdWith(kind, plural, spec string) *snapshotv1alpha1.Resource {
	return &snapshotv1alpha1.Resource{ApiVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: plural + ".shop.acme.example.com",
		ManifestJson: `{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","spec":{"group":"shop.acme.example.com","names":{"kind":"` + kind + `","plural":"` + plural + `"},` +
			`"versions":[{"name":"v1","served":true,"schema":{"openAPIV3Schema":{"type":"object","properties":{"spec":` + spec + `}}}}]}}`}
}

// check that a CRD the syncer doesn't grant on its own gets its own opt-in finding, naming group/plural, its kind and why, with the command that opts it in,
// a clean CRD beside it the wait, and that once it's opted in it's the wait too, as the next run grants it
func TestUnreadFindingCRDNeedsOptIn(t *testing.T) {
	a := syncAgent(t)
	s := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{
		crdWith("Cart", "carts", `{"type":"object","properties":{"sku":{"type":"string"}}}`),
		crdWith("Payment", "payments", `{"type":"object","properties":{"auth":{"type":"object","properties":{"password":{"type":"string"}}}}}`),
		crdWith("Release", "releases", `{"type":"object","x-kubernetes-preserve-unknown-fields":true}`),
	}}
	a.unreadFinding(s, unreadState{checked: []UnreadGroup{{Group: "shop.acme.example.com", Kinds: []string{"Cart", "Payment", "Release"}}}, apiServices: true})
	opt := findingsWith(s, snapshot.UnreadCRDNeedsOptIn)
	if len(opt) != 2 {
		t.Fatalf("findings %v", s.GetFindings())
	}
	if !slices.Equal(opt[0].GetNames(), []string{"shop.acme.example.com/payments"}) || !slices.Equal(opt[0].GetKinds(), []string{"Payment"}) ||
		!slices.Equal(opt[1].GetNames(), []string{"shop.acme.example.com/releases"}) || !slices.Equal(opt[1].GetKinds(), []string{"Release"}) ||
		opt[0].GetSeverity() != snapshotv1alpha1.Severity_SEVERITY_INFO || opt[0].GetCount() != 1 {
		t.Fatalf("the opt-ins are %v", opt)
	}
	mustSay(t, opt[0].GetMessage(), "opt-in: payments in shop.acme.example.com (Payment) isn't read unless you opt in, since its CRD's schema has a field named like a credential, spec.auth.password in v1",
		`--set-json 'rbac.extraApiResources=[{"group":"shop.acme.example.com","resource":"payments"}]'`)
	mustSay(t, opt[1].GetMessage(), "its CRD's schema isn't fully structural: it keeps unknown fields at spec in v1")
	fix := findingsWith(s, snapshot.UnreadGroups)
	if len(fix) != 1 || !slices.Equal(fix[0].GetKinds(), []string{"Cart"}) {
		t.Fatalf("the clean CRD's finding is %v", fix)
	}
	a.ExtraResources = []APIResource{{Group: "shop.acme.example.com", Resource: "payments"}}
	s.Findings = nil
	a.unreadFinding(s, unreadState{checked: []UnreadGroup{{Group: "shop.acme.example.com", Kinds: []string{"Payment"}}}, apiServices: true})
	if len(findingsWith(s, snapshot.UnreadCRDNeedsOptIn)) != 0 || len(findingsWith(s, snapshot.UnreadGroups)) != 1 {
		t.Errorf("an opted-in CRD still needs an opt-in: %v", s.GetFindings())
	}
	// with the install-time lookup a CRD's group is granted whole, so there's no opt-in
	a.RBACMode = RBACLookup
	a.ExtraResources = nil
	s.Findings = nil
	a.unreadFinding(s, unreadState{checked: []UnreadGroup{{Group: "shop.acme.example.com", Kinds: []string{"Payment"}}}, apiServices: true})
	if len(findingsWith(s, snapshot.UnreadCRDNeedsOptIn)) != 0 {
		t.Errorf("the lookup mode asked for an opt-in: %v", s.GetFindings())
	}
}

// check that a CRD shaped like a pod template, which the syncer grants with the built-in types, is the wait for the syncer when the agent has them too,
// and an opt-in without them, as both judge it the same way
func TestUnreadFindingCRDBuiltins(t *testing.T) {
	raw, err := os.ReadFile("../rolesync/testdata/builtins-v1.30.json")
	if err != nil {
		t.Fatal(err)
	}
	var saved rolesync.Builtins
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	b := rolesync.NewBuiltins(saved.Schemas, saved.Roots)
	a := syncAgent(t)
	s := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{
		crdWith("Runner", "runners", `{"type":"object","properties":{"template":{"type":"object","properties":{"metadata":{"type":"object","properties":{`+
			`"labels":{"type":"object","additionalProperties":{"type":"string"}}}}}}}}`),
	}}
	unread := unreadState{checked: []UnreadGroup{{Group: "shop.acme.example.com", Kinds: []string{"Runner"}}}, apiServices: true}
	a.unreadFinding(s, unread)
	if len(findingsWith(s, snapshot.UnreadCRDNeedsOptIn)) != 1 {
		t.Fatalf("without the built-in types the template wasn't an opt-in: %v", s.GetFindings())
	}
	a.Builtins = func() *rolesync.Builtins { return b }
	s.Findings = nil
	a.unreadFinding(s, unread)
	if len(findingsWith(s, snapshot.UnreadCRDNeedsOptIn)) != 0 || len(findingsWith(s, snapshot.UnreadGroups)) != 1 {
		t.Errorf("with the built-in types the template still needs an opt-in: %v", s.GetFindings())
	}
}

// check that the snapshot records the opt-ins the chart started the agent with, sorted, an empty list as empty, and nothing when the chart didn't say
func TestOptedIn(t *testing.T) {
	a := syncAgent(t)
	s := &snapshotv1alpha1.Snapshot{}
	a.optedIn(s)
	if s.GetScope().GetOptedIn() != nil {
		t.Fatal("an agent the chart didn't tell recorded opt-ins")
	}
	a.ExtraResourcesKnown = true
	a.optedIn(s)
	if o := s.GetScope().GetOptedIn(); o == nil || len(o.GetResources()) != 0 {
		t.Fatalf("an empty list recorded %v", o)
	}
	a.ExtraResources = []APIResource{{Group: "usage.acme.example.com", Resource: "usages"}, {Group: "shop.acme.example.com", Resource: "payments"}}
	a.optedIn(s)
	got := s.GetScope().GetOptedIn().GetResources()
	if len(got) != 2 || got[0].GetGroup() != "shop.acme.example.com" || got[0].GetResource() != "payments" || got[1].GetResource() != "usages" {
		t.Errorf("recorded %v", got)
	}
	// one the chart wouldn't take, as an edited Deployment's could hold, is left out, since a command is built from it
	a.ExtraResources = append(a.ExtraResources, APIResource{Group: "shop.acme.example.com; rm -rf /", Resource: "x"}, APIResource{Group: "shop.acme.example.com", Resource: "$(id)"},
		APIResource{Group: "", Resource: "secrets"}, APIResource{Group: "tap.linkerd.io", Resource: "taps"}, APIResource{Group: "apps", Resource: "deployments"},
		APIResource{Group: "shop.acme.example.com", Resource: "orders/status"})
	a.optedIn(s)
	if got := s.GetScope().GetOptedIn().GetResources(); len(got) != 2 {
		t.Errorf("recorded %v", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

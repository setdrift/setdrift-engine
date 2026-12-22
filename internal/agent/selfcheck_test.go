// tests the agent's check of its own permissions against a fake API server that answers access and rules reviews from a list of grants

package agent

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
)

// grant is one thing the fake API server allows, in ns or every namespace when empty, with the reason RBAC would give
type grant struct {
	ns, group, resource, verb, reason string
}

// fakeAuthz is a fake clientset whose reviews answer from grants, and counts the reviews asked
type fakeAuthz struct {
	*fake.Clientset
	mu       sync.Mutex
	access   []authorizationv1.ResourceAttributes
	rulesIn  []string
	failRule bool
}

// newFakeAuthz takes the grants and objects and gives back the fake, answering SelfSubjectAccessReviews and SelfSubjectRulesReviews as RBAC would
func newFakeAuthz(grants []grant, objs ...runtime.Object) *fakeAuthz {
	f := &fakeAuthz{Clientset: fake.NewClientset(objs...)}
	f.PrependReactor("create", "selfsubjectaccessreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		r := a.(k8stesting.CreateAction).GetObject().(*authorizationv1.SelfSubjectAccessReview)
		ra := *r.Spec.ResourceAttributes
		f.mu.Lock()
		f.access = append(f.access, ra)
		f.mu.Unlock()
		res := ra.Resource
		if ra.Subresource != "" {
			res += "/" + ra.Subresource
		}
		for _, g := range grants {
			// a grant in every namespace answers in any, a namespace's only there
			if g.group == ra.Group && g.resource == res && (g.verb == ra.Verb || g.verb == "*") && (g.ns == "" || g.ns == ra.Namespace) {
				r.Status = authorizationv1.SubjectAccessReviewStatus{Allowed: true, Reason: g.reason}
				return true, r, nil
			}
		}
		return true, r, nil
	})
	f.PrependReactor("create", "selfsubjectrulesreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		r := a.(k8stesting.CreateAction).GetObject().(*authorizationv1.SelfSubjectRulesReview)
		f.mu.Lock()
		f.rulesIn = append(f.rulesIn, r.Spec.Namespace)
		fail := f.failRule
		f.mu.Unlock()
		if fail {
			return true, nil, errors.New("the API server is unavailable")
		}
		// the agent's own reads, and what every authenticated user may
		rules := []authorizationv1.ResourceRule{
			{Verbs: []string{"get", "list", "watch"}, APIGroups: []string{""}, Resources: []string{"configmaps", "pods", "namespaces"}},
			{Verbs: []string{"create"}, APIGroups: []string{"authorization.k8s.io"}, Resources: []string{"selfsubjectaccessreviews", "selfsubjectrulesreviews"}},
		}
		for _, g := range grants {
			if g.ns == "" || g.ns == r.Spec.Namespace {
				rules = append(rules, authorizationv1.ResourceRule{Verbs: []string{g.verb}, APIGroups: []string{g.group}, Resources: []string{g.resource}})
			}
		}
		r.Status = authorizationv1.SubjectRulesReviewStatus{ResourceRules: rules}
		return true, r, nil
	})
	return f
}

// check returns a SelfCheck on the fake for the agent's ServiceAccount setdrift/setdrift-agent
func (f *fakeAuthz) check() *SelfCheck {
	return &SelfCheck{Authorization: f.AuthorizationV1(), RBAC: f.RbacV1(), Namespaces: f.CoreV1().Namespaces(), Namespace: "setdrift", ServiceAccount: "setdrift-agent"}
}

// roleBinding gives back a RoleBinding in ns to the subjects
func roleBinding(ns, name string, subjects ...rbacv1.Subject) *rbacv1.RoleBinding {
	return &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Subjects: subjects,
		RoleRef: rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "edit"}}
}

// check that an agent with only its reads passes, asking about every permission in every namespace and a rules review in its own
func TestSelfCheckClean(t *testing.T) {
	f := newFakeAuthz(nil)
	excess, err := f.check().Check(context.Background())
	if err != nil || len(excess) != 0 {
		t.Fatalf("a clean agent gave %v, %v", excess, err)
	}
	verbs := 0
	for _, p := range excessPermissions {
		verbs += len(p.verbs)
	}
	if len(f.access) != verbs {
		t.Fatalf("%d access reviews, want one per permission and verb, %d", len(f.access), verbs)
	}
	for _, ra := range f.access {
		if ra.Namespace != "" {
			t.Fatalf("a clean agent asked an access review in namespace %s", ra.Namespace)
		}
	}
	if len(f.rulesIn) != 1 || f.rulesIn[0] != "setdrift" {
		t.Fatalf("rules reviews in %v, want only the agent's namespace", f.rulesIn)
	}
	// Secrets are checked for every read verb
	for _, v := range []string{"get", "list", "watch"} {
		found := false
		for _, ra := range f.access {
			found = found || (ra.Resource == "secrets" && ra.Verb == v && ra.Subresource == "")
		}
		if !found {
			t.Errorf("no access review for %s secrets", v)
		}
	}
}

// check that cluster-admin bound to the agent is found, every permission it gives is named once, held everywhere, and the message names the binding to delete
func TestSelfCheckClusterAdmin(t *testing.T) {
	reason := `RBAC: allowed by ClusterRoleBinding "acme-admin" of ClusterRole "cluster-admin" to ServiceAccount "setdrift-agent/setdrift"`
	var grants []grant
	for _, p := range excessPermissions {
		grants = append(grants, grant{group: p.group, resource: resourceName(p), verb: "*", reason: reason})
	}
	f := newFakeAuthz(grants)
	excess, err := f.check().Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	verbs := 0
	for _, p := range excessPermissions {
		verbs += len(p.verbs)
	}
	if len(excess) != verbs {
		t.Fatalf("%d excess permissions, want %d, one per permission and verb, none again per namespace: %v", len(excess), verbs, excess)
	}
	for _, e := range excess {
		if e.Namespace != "" || e.GrantedBy != `ClusterRoleBinding "acme-admin" of ClusterRole "cluster-admin"` {
			t.Fatalf("excess permission %+v", e)
		}
	}
	msg := (&ExcessPermissionError{Namespace: "setdrift", ServiceAccount: "setdrift-agent", Excess: excess}).Error()
	for _, want := range []string{"refusing to run", "ServiceAccount setdrift/setdrift-agent", "kubectl delete clusterrolebinding acme-admin", "in every namespace: get list watch secrets;", "create get pods/exec"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the message doesn't say %q: %s", want, msg)
		}
	}
	if len(msg) > maxMessage {
		t.Errorf("the message is %d bytes, over the termination message's room", len(msg))
	}
}

// check that a RoleBinding in another namespace is found by a rules review there, and named by an access review in that namespace
// and that a namespace whose RoleBindings don't name the agent is never asked about
func TestSelfCheckRoleBinding(t *testing.T) {
	reason := `RBAC: allowed by RoleBinding "shop-reader/shop" of ClusterRole "secret-reader" to ServiceAccount "setdrift-agent/setdrift"`
	f := newFakeAuthz([]grant{{ns: "shop", resource: "secrets", verb: "list", reason: reason}},
		roleBinding("shop", "shop-reader", rbacv1.Subject{Kind: "ServiceAccount", Name: "setdrift-agent", Namespace: "setdrift"}),
		roleBinding("billing", "billing-team", rbacv1.Subject{Kind: "Group", Name: "acme:billing"}),
		roleBinding("web", "all-sa", rbacv1.Subject{Kind: "Group", Name: "system:serviceaccounts"}))
	excess, err := f.check().Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(excess) != 1 || excess[0].Namespace != "shop" || excess[0].Verb != "list" || excess[0].Resource != "secrets" {
		t.Fatalf("excess %v, want list secrets in shop", excess)
	}
	if strings.Join(sortedCopy(f.rulesIn), ",") != "setdrift,shop,web" {
		t.Fatalf("rules reviews in %v, want the agent's namespace and the two whose RoleBindings could name it", f.rulesIn)
	}
	msg := (&ExcessPermissionError{Namespace: "setdrift", ServiceAccount: "setdrift-agent", Excess: excess}).Error()
	if !strings.Contains(msg, "kubectl -n shop delete rolebinding shop-reader") || !strings.Contains(msg, "in namespace shop: list secrets") {
		t.Fatalf("the message doesn't name the RoleBinding: %s", msg)
	}
}

// check that a rule granting Secrets by a wildcard, a subresource wildcard or only some names counts, and reads of other things don't
func TestRuleAllows(t *testing.T) {
	secrets := permission{"", "secrets", "", []string{"get"}}
	exec := permission{"", "pods", "exec", []string{"create"}}
	rule := func(groups, resources, verbs []string, names ...string) authorizationv1.ResourceRule {
		return authorizationv1.ResourceRule{APIGroups: groups, Resources: resources, Verbs: verbs, ResourceNames: names}
	}
	cases := []struct {
		name string
		rule authorizationv1.ResourceRule
		p    permission
		want bool
	}{
		{"named", rule([]string{""}, []string{"secrets"}, []string{"get"}), secrets, true},
		{"every verb", rule([]string{""}, []string{"secrets"}, []string{"*"}), secrets, true},
		{"every group and resource", rule([]string{"*"}, []string{"*"}, []string{"get"}), secrets, true},
		{"only some names", rule([]string{""}, []string{"secrets"}, []string{"get"}, "db"), secrets, true},
		{"another resource", rule([]string{""}, []string{"configmaps"}, []string{"get"}), secrets, false},
		{"another group", rule([]string{"apps"}, []string{"secrets"}, []string{"get"}), secrets, false},
		{"another verb", rule([]string{""}, []string{"secrets"}, []string{"create"}), secrets, false},
		{"every subresource of pods", rule([]string{""}, []string{"pods/*"}, []string{"create"}), exec, true},
		{"exec of anything", rule([]string{""}, []string{"*/exec"}, []string{"create"}), exec, true},
		{"pods but not exec", rule([]string{""}, []string{"pods"}, []string{"create"}), exec, false},
	}
	for _, c := range cases {
		if got := ruleAllows(c.rule, c.p, c.p.verbs[0]); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// check that the agent stops on start with excess permissions before it captures anything, reports the refusal in its health,
// and that a check that fails on start stops it too
func TestAgentRefusesExcessPermissions(t *testing.T) {
	reason := `RBAC: allowed by ClusterRoleBinding "acme-admin" of ClusterRole "cluster-admin" to ServiceAccount "setdrift-agent/setdrift"`
	f := newFakeAuthz([]grant{{resource: "secrets", verb: "get", reason: reason}})
	dest := &healthDest{}
	a := &Agent{Capturer: &Capturer{}, Store: &MemoryStore{}, Buffer: testBuffer(t), Dest: dest, SelfCheck: f.check(), Settle: time.Minute, Interval: time.Hour,
		Log: slog.New(slog.DiscardHandler)}
	err := a.Run(context.Background())
	var refusal *ExcessPermissionError
	if !errors.As(err, &refusal) || len(refusal.Excess) != 1 {
		t.Fatalf("Run gave %v, want a refusal", err)
	}
	if len(dest.reports) != 1 || dest.reports[0].Permissions == nil || dest.reports[0].Permissions.Status != agentprotocol.PermissionsRefused ||
		dest.reports[0].Permissions.Excess[0].Resource != "secrets" {
		t.Fatalf("the refusal wasn't reported in the health: %+v", dest.reports)
	}
	// a check that can't run on start stops the agent too, it never reads unchecked
	f = newFakeAuthz(nil)
	f.failRule = true
	a = &Agent{Capturer: &Capturer{}, Store: &MemoryStore{}, Buffer: testBuffer(t), Dest: &healthDest{}, SelfCheck: f.check(), Settle: time.Minute, Interval: time.Hour,
		Log: slog.New(slog.DiscardHandler)}
	if err := a.Run(context.Background()); err == nil || errors.As(err, &refusal) {
		t.Fatalf("a failed check on start gave %v, want its error", err)
	}
}

// check that a clean check is reported as ok in the health, and a binding added later stops the agent at its next capture
func TestAgentRefusesAtNextCapture(t *testing.T) {
	f := newFakeAuthz(nil)
	dest := &healthDest{}
	a := &Agent{Capturer: &Capturer{}, Store: &MemoryStore{}, Buffer: testBuffer(t), Dest: dest, SelfCheck: f.check(), Log: slog.New(slog.DiscardHandler)}
	ctx := context.Background()
	if err := a.CheckPermissions(ctx); err != nil {
		t.Fatal(err)
	}
	if h := a.Health(); h.Permissions == nil || h.Permissions.Status != agentprotocol.PermissionsOK || h.Permissions.CheckedAt == "" {
		t.Fatalf("a clean check reported %+v", h.Permissions)
	}
	// a binding added since, the next capture refuses before reading
	a.SelfCheck = newFakeAuthz([]grant{{resource: "pods/exec", verb: "create", reason: `RBAC: allowed by ClusterRoleBinding "debug"`}}).check()
	var refusal *ExcessPermissionError
	if err := a.capture(ctx, true); !errors.As(err, &refusal) {
		t.Fatalf("capture gave %v, want a refusal", err)
	}
}

// healthDest is a destination that is never ready and keeps each health report
type healthDest struct {
	mu      sync.Mutex
	reports []Health
}

func (*healthDest) Name() string { return "test" }
func (*healthDest) Ready() bool  { return false }
func (*healthDest) Send(context.Context, Entry) (Outcome, error) {
	return Retry, errors.New("never ready")
}
func (d *healthDest) ReportHealth(_ context.Context, h Health) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reports = append(d.reports, h)
	return nil
}

// testBuffer gives back an empty open buffer in a temporary directory
func testBuffer(t *testing.T) *Buffer {
	t.Helper()
	buf := &Buffer{Dir: t.TempDir(), MaxBytes: 200 << 20, MaxAge: 24 * time.Hour}
	if err := buf.Open(); err != nil {
		t.Fatal(err)
	}
	return buf
}

// sortedCopy gives back a sorted copy of s
func sortedCopy(s []string) []string {
	set := map[string]bool{}
	for _, x := range s {
		set[x] = true
	}
	return sortedKeys(set)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

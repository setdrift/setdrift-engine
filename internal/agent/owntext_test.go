package agent

import (
	"context"
	"strings"
	"testing"
)

// check the excess permission refusal says its words are SetDrift's own, so the log keeps the permissions and how to take them away, not its type
func TestExcessPermissionOwnText(t *testing.T) {
	e := &ExcessPermissionError{Namespace: "setdrift", ServiceAccount: "agent", Excess: []ExcessPermission{}}
	if got := errorText(e); got != e.Error() {
		t.Errorf("errorText = %q, want %q", got, e.Error())
	}
}

// check the refusal's names, which a role's author picked, are kept only when plain with no credential's shape, and an authorizer's free-text reason is never kept, each value made up
func TestExcessPermissionNames(t *testing.T) {
	hex := "3f9a0c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7b"
	e := &ExcessPermissionError{Namespace: "setdrift", ServiceAccount: "agent", Excess: []ExcessPermission{
		{Verb: "get", Resource: hex, Namespace: "hunter2-password-fake", GrantedBy: grantedBy(`RBAC: allowed by RoleBinding "made=up/shop" of Role "` + hex + `" to ServiceAccount "x"`)},
		{Verb: "*", Group: "shop.acme.io", Resource: "widgets", GrantedBy: grantedBy("webhook said token=made-up-x1")},
		{Verb: hex[:30] + "a=b", Resource: "configmaps", GrantedBy: ""},
	}}
	msg := e.Error()
	for _, leak := range []string{hex[:30], "made=up", "made-up-x1"} {
		if strings.Contains(msg, leak) {
			t.Errorf("kept %q: %s", leak, msg)
		}
	}
	// a namespace with a word like password in it is a name, kept
	if !strings.Contains(msg, "* shop.acme.io/widgets") || !strings.Contains(msg, "(a name, left out)") || !strings.Contains(msg, "Something other than an RBAC binding grants it") || !strings.Contains(msg, "in namespace hunter2-password-fake") {
		t.Errorf("want the plain names and the left-out ones said: %s", msg)
	}
	if got := grantedBy(`RBAC: allowed by ClusterRoleBinding "acme-admin" of ClusterRole "cluster-admin" to ServiceAccount "setdrift/agent"`); got != `ClusterRoleBinding "acme-admin" of ClusterRole "cluster-admin"` {
		t.Errorf("grantedBy = %q", got)
	}
}

// check the self-check always says how to remove a grant with a command someone can run, a name Kubernetes defines or one with a word like token kept and removed by name, and a binding whose name is left out found by the ServiceAccount it binds
func TestExcessPermissionRemedy(t *testing.T) {
	hex := "3f9a0c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7b"
	for name, c := range map[string]struct {
		sa, reason, want string
	}{
		"built-in": {"agent", `RBAC: allowed by ClusterRoleBinding "system:controller:token-cleaner" of ClusterRole "system:controller:token-cleaner" to ServiceAccount "x"`,
			"(kubectl delete clusterrolebinding system:controller:token-cleaner, if nothing else needs it)"},
		"token word": {"agent", `RBAC: allowed by ClusterRoleBinding "vault-token-reviewer" of ClusterRole "system:auth-delegator" to ServiceAccount "x"`,
			"(kubectl delete clusterrolebinding vault-token-reviewer, if nothing else needs it)"},
		"secret word": {"agent", `RBAC: allowed by RoleBinding "my-app-tls-secret/shop" of Role "secret-reader" to ServiceAccount "x"`,
			"(kubectl -n shop delete rolebinding my-app-tls-secret, if nothing else needs it)"},
		"cluster left out": {"agent", `RBAC: allowed by ClusterRoleBinding "` + hex + `" of ClusterRole "view" to ServiceAccount "x"`,
			"find it with kubectl get clusterrolebindings -o wide | grep -w setdrift/agent, then run kubectl delete clusterrolebinding <name>"},
		"role left out": {"agent", `RBAC: allowed by RoleBinding "` + hex + `/shop" of Role "view" to ServiceAccount "x"`,
			"find it with kubectl -n shop get rolebindings -o wide | grep -w setdrift/agent, then run kubectl -n shop delete rolebinding <name>"},
		"both left out": {"agent", `RBAC: allowed by RoleBinding "` + hex + `/` + hex + `" of Role "view" to ServiceAccount "x"`,
			"find it with kubectl get rolebindings -o wide -A | grep -w setdrift/agent, then run kubectl delete rolebinding <name>"},
		"no account": {"", `RBAC: allowed by ClusterRoleBinding "` + hex + `" of ClusterRole "view" to User "x"`,
			"find it with kubectl get clusterrolebindings -o wide, then run kubectl delete clusterrolebinding <name>"},
	} {
		e := &ExcessPermissionError{Namespace: "setdrift", ServiceAccount: c.sa, Excess: []ExcessPermission{{Verb: "create", Resource: "serviceaccounts/token", GrantedBy: grantedBy(c.reason)}}}
		msg := e.Error()
		if !strings.Contains(msg, c.want) || strings.Contains(msg, hex) || !strings.Contains(msg, "create serviceaccounts/token") || strings.Contains(msg, "delete clusterrolebinding (a name") || strings.Contains(msg, "delete rolebinding (a name") {
			t.Errorf("%s: %s", name, msg)
		}
	}
}

// check the names a rule is limited to are kept only when plain, a token-shaped one is left out, the value made up
func TestExcessPermissionRuleNames(t *testing.T) {
	hex := "3f9a0c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7b"
	f := newFakeAuthz([]grant{{resource: "secrets", verb: "get", names: []string{hex}, rulesOnly: true}})
	excess, err := f.check().Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(excess) != 1 || strings.Contains(excess[0].GrantedBy, hex) || !strings.Contains(excess[0].GrantedBy, "(a name, left out)") {
		t.Fatalf("excess %+v", excess)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

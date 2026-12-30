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
	for _, leak := range []string{hex[:30], "hunter2", "made=up", "made-up-x1"} {
		if strings.Contains(msg, leak) {
			t.Errorf("kept %q: %s", leak, msg)
		}
	}
	if !strings.Contains(msg, "* shop.acme.io/widgets") || !strings.Contains(msg, "(a name, left out)") || !strings.Contains(msg, "Something other than an RBAC binding grants it") {
		t.Errorf("want the plain names and the left-out ones said: %s", msg)
	}
	if got := grantedBy(`RBAC: allowed by ClusterRoleBinding "acme-admin" of ClusterRole "cluster-admin" to ServiceAccount "setdrift/agent"`); got != `ClusterRoleBinding "acme-admin" of ClusterRole "cluster-admin"` {
		t.Errorf("grantedBy = %q", got)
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

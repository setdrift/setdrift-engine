// tests that a finding or a type read that names a kind, group, namespace or name holding a credential shows its stand-in instead

package redact_test

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that Findings hides each field holding a credential and its place in the message, and a word of the message holding one, and keeps a plain finding as it is
func TestFindingsHidden(t *testing.T) {
	f := &snapshotv1alpha1.Finding{Code: "SCOPE_UNKNOWN", Message: "1 object is of a kind (AKIAIOSFODNN7EXAMPLE) in " + slackToken + " named web",
		Kinds: []string{"AKIAIOSFODNN7EXAMPLE", "Widget"}, Namespace: slackToken, Names: []string{"web"}}
	plain := &snapshotv1alpha1.Finding{Code: "SCOPE_UNKNOWN", Message: "1 object is of a kind (Widget) named worker.181c3a2b4d5e6f70", Kinds: []string{"Widget"}, Namespace: "acme"}
	word := &snapshotv1alpha1.Finding{Code: "LIST_FAILED", Message: "acme.io/v1, Resource=" + slackToken + ": forbidden"}
	redact.Findings([]*snapshotv1alpha1.Finding{f, plain, word})
	// checking if the values are gone and the stand-ins in their place
	if f.Kinds[0] != "(kind hidden)" || f.Kinds[1] != "Widget" || f.Namespace != "(namespace hidden)" || f.Names[0] != "web" {
		t.Errorf("fields = %v %s %v", f.Kinds, f.Namespace, f.Names)
	}
	if strings.Contains(f.Message, "AKIA") || strings.Contains(f.Message, "xoxb-") || !strings.Contains(f.Message, "(kind hidden)") {
		t.Errorf("message = %s", f.Message)
	}
	if strings.Contains(word.Message, "xoxb-") {
		t.Errorf("message = %s", word.Message)
	}
	// checking if the plain finding was kept, a name of a bootstrap token's shape is a name
	if plain.Message != "1 object is of a kind (Widget) named worker.181c3a2b4d5e6f70" || plain.Kinds[0] != "Widget" || plain.Namespace != "acme" {
		t.Errorf("plain finding changed: %v", plain)
	}
}

// check that Scope hides a listed, skipped or unread type's group and kind, and an unread namespace, holding a credential
func TestScopeHidden(t *testing.T) {
	sc := &snapshotv1alpha1.ReadScope{
		Listed:  []*snapshotv1alpha1.ListedType{{Group: "acme.io", Kind: "AKIAIOSFODNN7EXAMPLE"}, {Group: "apps", Kind: "Deployment"}},
		Skipped: []*snapshotv1alpha1.SkippedType{{Group: slackToken + ".io", Kind: "Widget"}},
		Unread:  []*snapshotv1alpha1.Unread{{Namespace: slackToken, Kind: "*"}},
	}
	redact.Scope(sc)
	if sc.Listed[0].Kind != "(kind hidden)" || sc.Listed[1].Kind != "Deployment" || sc.Skipped[0].Group != "(group hidden)" ||
		sc.Unread[0].Namespace != "(namespace hidden)" || sc.Unread[0].Kind != "*" {
		t.Errorf("scope = %v", sc)
	}
	redact.Scope(nil)
}

// check that Scope hides a namespace read or not readable holding a credential, and a service account's namespace or name in the identity part by part, and keeps the plain ones
func TestScopeNamespacesIdentity(t *testing.T) {
	sc := &snapshotv1alpha1.ReadScope{Namespaces: []string{"shop", slackToken}, Unreadable: []string{slackToken + "-old", "billing"}, Identity: "system:serviceaccount:" + slackToken + ":reader"}
	redact.Scope(sc)
	if strings.Join(sc.Namespaces, ",") != "shop,(namespace hidden)" || strings.Join(sc.Unreadable, ",") != "(namespace hidden),billing" {
		t.Errorf("namespaces = %v, unreadable = %v", sc.Namespaces, sc.Unreadable)
	}
	if sc.Identity != "system:serviceaccount:(namespace hidden):reader" {
		t.Errorf("identity = %q", sc.Identity)
	}
	// checking a service account's name, a user holding one, and a plain identity
	for in, want := range map[string]string{
		"system:serviceaccount:shop:" + slackToken: "system:serviceaccount:shop:(name hidden)",
		slackToken + "@acme.io":                    "(identity hidden)",
		"system:serviceaccount:shop:reader":        "system:serviceaccount:shop:reader",
		"deploy@acme.io":                           "deploy@acme.io",
	} {
		sc := &snapshotv1alpha1.ReadScope{Identity: in}
		if redact.Scope(sc); sc.Identity != want {
			t.Errorf("identity %q = %q, want %q", in, sc.Identity, want)
		}
	}
}

// check that a stand-in in a message reads cleanly, a value shown in parentheses is not shown in two, and a word holding a credential keeps its punctuation
func TestFindingsPunctuation(t *testing.T) {
	kind := &snapshotv1alpha1.Finding{Code: "SCOPE_UNKNOWN", Message: "1 object is of a kind with no CustomResourceDefinition (AKIAIOSFODNN7EXAMPLE), so it's cluster-scoped", Kinds: []string{"AKIAIOSFODNN7EXAMPLE"}}
	word := &snapshotv1alpha1.Finding{Code: "NAMESPACE_READABLE_ONLY", Message: "the 2 namespaces were exported (shop, " + slackToken + "), and others were not; as \"" + slackToken + "\"."}
	redact.Findings([]*snapshotv1alpha1.Finding{kind, word})
	if want := "1 object is of a kind with no CustomResourceDefinition (kind hidden), so it's cluster-scoped"; kind.Message != want {
		t.Errorf("message = %q, want %q", kind.Message, want)
	}
	if want := "the 2 namespaces were exported (shop, (hidden)), and others were not; as \"(hidden)\"."; word.Message != want {
		t.Errorf("message = %q, want %q", word.Message, want)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

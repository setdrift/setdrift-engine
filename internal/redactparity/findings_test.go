// tests that a finding's message the collector redacts passes the gatekeeper, a URL password holding a space the gatekeeper doesnt split on included

package redactparity_test

import (
	"testing"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that a URL password holding U+00A0, \v, U+0085, U+2028 or U+3000 is hidden, so the gatekeeper finds nothing in the message, and a plain message keeps its spacing
func TestFindingsOtherSpaces(t *testing.T) {
	// going through each space and message
	for _, sp := range []string{"\u00a0", "\v", "\u0085", "\u2028", "\u3000"} {
		for _, m := range []string{"dial redis://:hunter" + sp + "two@redis:6379 failed", "Get https://admin:pass" + sp + "word@db.example.com/x"} {
			f := &snapshotv1alpha1.Finding{Code: "LIST_FAILED", Message: m}
			// checking if the gatekeeper finds the password before, so the case is real
			if contract.Detect(m) == "" {
				t.Fatalf("gatekeeper finds nothing in %q", m)
			}
			redact.Findings([]*snapshotv1alpha1.Finding{f})
			if why := contract.Detect(f.Message); why != "" {
				t.Errorf("space %U: message %q still holds %s", []rune(sp)[0], f.Message, why)
			}
		}
	}
	plain := &snapshotv1alpha1.Finding{Code: "LIST_FAILED", Message: "list acme.io/v1\twidgets  in shop:\nforbidden"}
	redact.Findings([]*snapshotv1alpha1.Finding{plain})
	if want := "list acme.io/v1\twidgets  in shop:\nforbidden"; plain.Message != want {
		t.Errorf("message = %q, want %q", plain.Message, want)
	}
}

// TestFindingsAssignedMessages checks that a message reading like a setting, like password: must be set, is kept, and one with a credential after the key keeps the key
func TestFindingsAssignedMessages(t *testing.T) {
	// going through each message and what it should read
	for _, c := range []struct{ in, want string }{
		{`admission webhook "validate.example.com" denied the request: spec.password: Invalid value: must be at least 8 characters`, ""},
		{"password: must be at least 8 characters", ""},
		{"token: must be set", ""},
		{"token: expired", ""},
		{"secret: expired", ""},
		{"password: ghp_aBcDeFgHiJkLmNoPqRsTuVwXyZ0123456789", "password: (hidden)"},
	} {
		want := c.want
		if want == "" {
			want = c.in
		}
		f := &snapshotv1alpha1.Finding{Code: "LIST_FAILED", Message: c.in}
		redact.Findings([]*snapshotv1alpha1.Finding{f})
		if f.Message != want {
			t.Errorf("message %q = %q, want %q", c.in, f.Message, want)
		}
		// checking if the gatekeeper finds nothing left
		if why := contract.Detect(f.Message); c.want != "" && why != "" {
			t.Errorf("message %q still holds %s", f.Message, why)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests the round-8 review's probes and the identifier rule's break pass, ids every error keeps and credentials shaped like ids, or escaped at any depth, every judge hides

package redact

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// check that Scrub keeps each cloud id in an error, and Scrub and Key hide each credential near or shaped like one, and HideMarkdown hides a block or span never closed
func TestIdentifierProbes(t *testing.T) {
	uid := "0f8e2c4a-1b3d-4e5f-8a9b-0c1d2e3f4a5b"
	sha := strings.Repeat("9f86d081884c7d65", 4)
	keep := []string{
		"instance i-0123456789abcdef0 eni-0123456789abcdef0 sg-0a1b2c3d subnet-0123456789abcdef0",
		"/subscriptions/" + uid + "/resourceGroups/MC_shop/providers/Microsoft.Compute/disks/pvc-" + uid,
		"sha256-" + sha, "arn:aws:iam::123456789012:role/shop", "subscription " + uid,
	}
	for _, k := range keep {
		got := Scrub(fmt.Errorf("reading %s: %w", k, errors.New("boom")))
		if !strings.Contains(got, k) {
			t.Errorf("KEEP lost %q: %q", k, got)
		}
	}
	// a UUID outside an ARM ID, an ARN or an id field names nothing error text can vouch for, so its hidden (errorUUIDs in identifier.go)
	for _, k := range []string{"disk-" + uid, "snapshot-" + uid, "data-" + uid} {
		if got := Scrub(fmt.Errorf("reading %s: %w", k, errors.New("boom"))); strings.Contains(got, uid) {
			t.Errorf("KEPT %q: %q", k, got)
		}
	}
	hide := map[string]string{
		"client_secret=" + uid: uid, "token: " + uid: uid, "AccountKey=" + uid: uid, "password " + uid: uid,
		"api_digest=" + strings.Repeat("9f86d081", 4):                             strings.Repeat("9f86d081", 4),
		`acme.com\\/shop\\/hvqmsiLdETQwRpZk\\/XyBnaJcUfoTrGWe+HsMLlDvqY`:          "XyBnaJcUfoTrGWe",
		`acme.com\\\\/shop\\\\/hvqmsiLdETQwRpZk\\\\/XyBnaJcUfoTrGWe+HsMLlDvqY`:    "XyBnaJcUfoTrGWe",
		`acme.com\u002fshop\u002fhvqmsiLdETQwRpZk\u002fXyBnaJcUfoTrGWe+HsMLlDvqY`: "XyBnaJcUfoTrGWe",
		"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY":                                "bPxRfiCYEXAMPLEKEY",
		"sg-0a1b2c3d/wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY":                    "bPxRfiCYEXAMPLEKEY",
		uid + "/wJalrXUtnFEMI+K7MDENG+bPxRfiCYEXAMPLEKEY":                         "bPxRfiCYEXAMPLEKEY",
	}
	for in, secret := range hide {
		got := Scrub(fmt.Errorf("reading %s: %w", in, errors.New("boom")))
		if strings.Contains(got, secret) {
			t.Errorf("SCRUB LEAK %q: %q", in, got)
		}
		var l Labeler
		if s := l.Key(in); strings.Contains(s, secret) {
			t.Errorf("KEY LEAK %q: %q", in, s)
		}
	}
	h := NewKeyHider("s")
	k := "hvqmsiLdETQwRpZk/XyBnaJcUfoTrGWe+HsMLlDvqY"
	h.AddKey(k)
	if got := h.HideMarkdown("x\n```\n" + k + "\nno close " + k); strings.Contains(got, k) {
		t.Errorf("unclosed fence leak %q", got)
	}
	if got := h.HideMarkdown("see `" + k + " and " + k); strings.Count(got, k) != 0 {
		t.Errorf("unclosed tick leak %q", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

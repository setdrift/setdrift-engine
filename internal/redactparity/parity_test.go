// tests that what the collector stops redacting the gatekeeper stops flagging, for a URL whose user is an account name, so a name kept in a snapshot doesnt block it
// the two detectors share no code, this package imports both to compare them

package redactparity_test

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
	"setdrift.io/setdrift-engine/internal/testnames"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// maxOtherGaps is the most realistic names in mixed case or with separators the collector keeps and the gatekeeper flags, 659 are
// they come from camel-case names the collector reads better than the gatekeeper, like GkeShopWorkerProductionStg, which predates the run-on check
const maxOtherGaps = 659

// check that for every name in the collector's corpora that it keeps as a URL's user, the gatekeeper finds no credential in the URL either
// every kept name and every lower-case name with no separator must pass, the run-on check both have, the others no more than maxOtherGaps
func TestKeptUsersPassGatekeeper(t *testing.T) {
	strict := map[string]bool{}
	for _, u := range testnames.Kept {
		strict[u] = true
	}
	users := append(append([]string{}, testnames.Kept...), testnames.Realistic(20000)...)
	kept, other := 0, 0
	// going through the users, comparing the two detectors on each URL the collector keeps
	for _, u := range users {
		url := "https://" + u + "@git.acme.io/acme/shop.git"
		// invoking CredentialKind and Detect, theyre defined in pkg/redact and internal/gatekeeper/contract
		if redact.CredentialKind(url) != "" {
			continue
		}
		kept++
		rule := contract.Detect(url)
		if rule == "" {
			continue
		}
		// checking if its a kept name or lower case with no separator, if so the gatekeeper must keep it too
		if strict[u] || (strings.ToLower(u) == u && !strings.ContainsAny(u, "-_.~")) {
			t.Errorf("collector keeps %q but the gatekeeper flags it as %s", u, rule)
			continue
		}
		other++
	}
	t.Logf("parity: %d of %d users kept by the collector, %d others flagged by the gatekeeper", kept, len(users), other)
	if other > maxOtherGaps {
		t.Errorf("the gatekeeper flags %d names the collector keeps, want at most %d", other, maxOtherGaps)
	}
}

// check that the collector and the gatekeeper answer alike for a run beside a run-on name, plain English words and random letters, so their side checks match
func TestSideRunsParity(t *testing.T) {
	users := testnames.EnglishSides(2000)
	for _, size := range []int{12, 14, 16} {
		users = append(users, testnames.LetterSides(2000, size)...)
	}
	kept := 0
	// going through the users, comparing what the two detectors say of each URL
	for _, u := range users {
		url := "https://" + u + "@git.acme.io/acme/shop.git"
		collector, gatekeeper := redact.CredentialKind(url) != "", contract.Detect(url) != ""
		if !collector {
			kept++
		}
		if collector != gatekeeper {
			t.Errorf("for %q the collector finds a credential %v, the gatekeeper %v", u, collector, gatekeeper)
		}
	}
	t.Logf("side runs: %d of %d kept by both", kept, len(users))
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

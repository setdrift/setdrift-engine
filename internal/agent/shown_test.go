// tests that a value a client chose is logged only when it holds no credential, with fake values only

package agent

import (
	"testing"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// check that a field manager holding a credential is replaced and a plain one kept
func TestShown(t *testing.T) {
	if got := shown("glpat" + "-" + "acmeshopfakefake0123"); got != redact.Placeholder {
		t.Errorf("a credential-shaped manager was kept")
	}
	if got := shown("kubectl-edit"); got != "kubectl-edit" {
		t.Errorf("shown(kubectl-edit) = %q", got)
	}
}

// check that each name is shown the way shown gives it
func TestShownAll(t *testing.T) {
	got := shownAll([]string{"glpat" + "-" + "acmeshopfakefake0123", "shop.acme.io"})
	if len(got) != 2 || got[0] != redact.Placeholder || got[1] != "shop.acme.io" {
		t.Errorf("shownAll = %v", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

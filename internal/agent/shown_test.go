// tests that a value a client chose is logged only when it holds no credential, with fake values only

package agent

import (
	"bytes"
	"log/slog"
	"strings"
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

// check that a fallback's log line shows an object's names as shown gives them
func TestFallbackLogShown(t *testing.T) {
	cred := "glpat" + "-" + "acmeshopfakefake0123"
	var b bytes.Buffer
	logFallbacks(slog.New(slog.NewTextHandler(&b, nil)), []redact.Fallback{{Kind: "ConfigMap", Namespace: cred, Name: cred, Path: redact.WholeObjectPath, Reason: redact.FallbackMarkUnverifiable}})
	if strings.Contains(b.String(), cred) || !strings.Contains(b.String(), "kind=ConfigMap") {
		t.Errorf("log line: %s", b.String())
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

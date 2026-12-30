// tests that shellmd registers its table cell form with redact, so a KeyHider hides a key written in a Markdown table

package redact_test

import (
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/internal/shellmd"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// setting TableCell for keyhider_test.go, which cant import shellmd
func init() { redact.TableCell = shellmd.TextCell }

// TestTableCellFormRegistered checks that shellmd registered TextCell as a form a KeyHider hides, giving the form a table cell shows a key in
func TestTableCellFormRegistered(t *testing.T) {
	const key = "www.acme.com/Zq8xT2vLm9Rk4Wc7Np3Hs6Jd"
	// checking the key is one TextCell changes, or the test proves nothing
	if shellmd.TextCell(key) == key {
		t.Fatalf("TextCell kept %q as it is, pick a key it changes", key)
	}
	if !slices.ContainsFunc(redact.KeyForms, func(f func(string) string) bool { return f(key) == shellmd.TextCell(key) }) {
		t.Fatalf("redact.KeyForms has no form giving TextCell's %q", shellmd.TextCell(key))
	}
	h := redact.NewKeyHider("salt")
	h.AddObject(map[string]any{"metadata": map[string]any{"annotations": map[string]any{key: "v"}}})
	// checking the cell shows the stand-in
	if got := h.Hide("| " + shellmd.TextCell(key) + " |"); strings.Contains(got, "Zq8xT2vLm9Rk4Wc7") {
		t.Errorf("table cell shows the key: %q", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

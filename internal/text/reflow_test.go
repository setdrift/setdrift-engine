// tests Reflow, which refills generated Markdown's prose and leaves everything else as it is

package text

import "testing"

// check that a paragraph broken at odd places is refilled, and headings, lists, tables, code and hard breaks are left alone
func TestReflow(t *testing.T) {
	in := "# Shop\n\n" +
		"**Applied by hand: 13 resources.** No GitOps tool, Helm or operator manages these,\n" +
		"so this export is the only record of them.\n\n" +
		"- a list item that is long enough to pass the width the paragraph is refilled to, kept\n" +
		"  with its indented next line\n" +
		"| a | table row that is long enough to pass the width the paragraph is refilled to |\n\n" +
		"    kubectl apply --server-side -k clusters/shop/platform/cloud/azure/aks\n\n" +
		"```\nsetdrift export --cloud\nmore\n```\n" +
		"A line ending in a hard break  \n" +
		"stays.\n" +
		"1. a numbered item\n"
	want := "# Shop\n\n" +
		"**Applied by hand: 13 resources.** No GitOps tool, Helm or operator manages\n" +
		"these, so this export is the only record of them.\n\n" +
		"- a list item that is long enough to pass the width the paragraph is refilled to, kept\n" +
		"  with its indented next line\n" +
		"| a | table row that is long enough to pass the width the paragraph is refilled to |\n\n" +
		"    kubectl apply --server-side -k clusters/shop/platform/cloud/azure/aks\n\n" +
		"```\nsetdrift export --cloud\nmore\n```\n" +
		"A line ending in a hard break  \n" +
		"stays.\n" +
		"1. a numbered item\n"
	if got := Reflow(in, 80); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	// checking a word longer than the width gets a line of its own
	if got := Reflow("see https://example.com/a/very/long/path/that/is/longer/than/the/width ok", 20); got != "see\nhttps://example.com/a/very/long/path/that/is/longer/than/the/width\nok" {
		t.Errorf("long word: %q", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests the lines verify prints about a target's CRDs at other versions and its namespaces the export doesnt have

package main

import (
	"bytes"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/verify"
)

// check that each CRD at other versions is named with both, the advice follows, and the other namespaces get one line, and that a report with neither prints nothing
func TestTargetLines(t *testing.T) {
	r := verify.Report{
		CRDVersions: []verify.CRDVersions{
			{Name: "widgets.acme.io", Cluster: []string{"v1beta1"}, Export: []string{"v1"}},
			{Name: "gadgets.acme.io", Export: []string{"v1"}},
		},
		Unrelated: []string{"billing", "payments"},
	}
	got := strings.Join(targetLines(r), "\n")
	want := "CRDs here at other versions than the export's (2):\n" +
		"  widgets.acme.io serves v1beta1 here, the export v1\n" +
		"  gadgets.acme.io serves none here, the export v1\n" +
		crdVersionAdvice + "\n" +
		"Here and not in the export, so applying it leaves them as they are (2 namespaces): billing, payments"
	if got != want {
		t.Fatalf("targetLines =\n%s\nwant\n%s", got, want)
	}
	if got := targetLines(verify.Report{Unrelated: []string{"billing"}}); len(got) != 1 || !strings.Contains(got[0], "(1 namespace): billing") {
		t.Fatalf("one namespace gave %q", got)
	}
	if lines := targetLines(verify.Report{}); lines != nil {
		t.Fatalf("a report with neither gave %q", lines)
	}
	// the Markdown report carries the same lines
	var b bytes.Buffer
	sectionsOutside(&b, r)
	if !strings.Contains(b.String(), "widgets.acme.io serves v1beta1 here") || !strings.Contains(b.String(), "billing, payments") {
		t.Fatalf("the Markdown report left them out:\n%s", b.String())
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

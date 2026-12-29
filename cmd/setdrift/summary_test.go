// tests that the export summary keeps control and bidi characters from the snapshot off the terminal

package main

import (
	"bytes"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that an ESC sequence or a bidi override in the platform classification, a name, a namespace, an identity or a finding's message prints as spaces
func TestSummaryHidesControlCharacters(t *testing.T) {
	esc, bidi := "\x1b]0;owned\x07", "\u202e"
	s := &snapshotv1alpha1.Snapshot{
		Cluster: &snapshotv1alpha1.Cluster{Name: "acme" + esc + "prod", Classification: &snapshotv1alpha1.Platform{
			Distribution: "kubeadm", Infrastructure: "aws\x1b[31m", InfraConfidence: "high", Region: "us-east-1" + esc, Confidence: "high" + bidi}},
		Scope: &snapshotv1alpha1.ReadScope{Mode: snapshot.ScopeReadableNamespaces, Identity: "shop" + bidi + "admin",
			Namespaces: []string{"shop" + esc}, Unreadable: []string{"acme" + bidi}},
		Findings: []*snapshotv1alpha1.Finding{
			{Code: collect.ListDenied, Message: "namespace shop" + esc + "x: forbidden"},
			{Code: kustomize.CleanupCodes[0], Message: "shop" + bidi + ": clean up"},
		},
		Resources: []*snapshotv1alpha1.Resource{
			{ApiVersion: "rbac.authorization.k8s.io/v1", Kind: "Role", Namespace: "shop" + bidi, Name: "orders" + esc + "reader",
				Provenance: &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED}},
		},
	}
	var out bytes.Buffer
	// invoking printSummary, its defined in summary.go
	printSummary(&out, s, "out", false, false)
	got := out.String()
	// checking if an ESC, a BEL or the bidi override got through
	if strings.ContainsAny(got, "\x1b\x07"+bidi) {
		t.Errorf("summary prints a control or bidi character:\n%q", got)
	}
	// checking that the names are still there, the hidden characters made spaces
	for _, want := range []string{"Platform: kubeadm on  (us-east-1 ]0;owned ), high  confidence. The export is generic (any cluster); platform/aws [31m/vm/ is the set", "Role orders ]0;owned reader", "shop admin", "shop : clean up", "Namespace shop ]0;owned x: forbidden"} {
		if !strings.Contains(got, want) {
			t.Errorf("summary lacks %q:\n%s", want, got)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

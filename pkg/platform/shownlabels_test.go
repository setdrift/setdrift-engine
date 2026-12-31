// tests that a node label holding a credential never reaches a signal, with fake values only

package platform

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// check that a label key holding a credential is left out and a value holding one is replaced, the rest kept
func TestShownLabels(t *testing.T) {
	fake := "glpat" + "-" + "acmeshopfakefake0123"
	got := shownLabels(map[string]string{"eks.amazonaws.com/" + fake: "x", "topology.kubernetes.io/region": fake, "eks.amazonaws.com/nodegroup": "general"})
	signals := FromNodes([]Node{{Name: "n1", ProviderID: "aws:///us-east-1a/i-0abc", Labels: got}})
	for _, s := range signals {
		if strings.Contains(s.Detail+s.Region, fake) {
			t.Errorf("a signal holds the credential")
		}
	}
	if len(got) != 2 || got["topology.kubernetes.io/region"] != redact.Placeholder || got["eks.amazonaws.com/nodegroup"] != "general" {
		t.Errorf("labels shown = %d", len(got))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

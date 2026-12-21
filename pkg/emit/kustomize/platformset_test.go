// tests the platform set's README, how it names what the platform was identified by

package kustomize

import (
	"fmt"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that the README names the first few matching node labels and counts the rest, and names every other piece of evidence
func TestEvidenceCapsNodeLabels(t *testing.T) {
	cls := &platform.Classification{Distribution: platform.AKS, Infrastructure: platform.Azure}
	cls.Evidence = append(cls.Evidence, platform.Signal{Detail: "server host shop-abc.hcp.eastus.azmk8s.io"})
	// thirty node labels, as an AKS node carries
	for i := range 30 {
		cls.Evidence = append(cls.Evidence, platform.Signal{Detail: fmt.Sprintf("node label kubernetes.azure.com/label-%02d", i)})
	}
	got := evidence(cls)
	for _, want := range []string{"server host shop-abc.hcp.eastus.azmk8s.io", "kubernetes.azure.com/label-04", "; and 25 more node labels"} {
		// checking if the part is missing
		if !strings.Contains(got, want) {
			t.Errorf("evidence lacks %q: %s", want, got)
		}
	}
	// checking if a label past the cap is named
	if strings.Contains(got, "label-05") {
		t.Errorf("evidence names a label past the cap: %s", got)
	}
	// with no more labels than the cap, none are counted as left out
	cls.Evidence = cls.Evidence[:1+maxNodeLabels]
	if got := evidence(cls); strings.Contains(got, "more node label") {
		t.Errorf("evidence counts labels left out when none were: %s", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

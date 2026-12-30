package collect_test

import (
	"fmt"
	"testing"

	"setdrift.io/setdrift-engine/internal/errclass"
	"setdrift.io/setdrift-engine/pkg/collect"
)

// check the access and Kustomize errors say their words are SetDrift's own, so the terminal prints them as they are, not as their type
func TestOwnTextKept(t *testing.T) {
	for _, err := range []error{
		&collect.NamespaceError{Missing: []string{"shop"}},
		&collect.ReadNothingError{Namespaces: 3},
		&collect.KustomizeError{Dir: "overlays/shop", Reason: "it renders a Helm chart"},
	} {
		if got, want := errclass.Replace(fmt.Errorf("export: %w", err), errclass.Network), "export: "+err.Error(); got != want {
			t.Errorf("%T: Replace = %q, want %q", err, got, want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

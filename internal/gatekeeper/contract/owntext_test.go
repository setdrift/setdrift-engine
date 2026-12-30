package contract

import (
	"testing"

	"setdrift.io/setdrift-engine/internal/errclass"
)

// check a violation says its words are SetDrift's own, so the gatekeeper logs its rule and where, not its type
func TestViolationOwnText(t *testing.T) {
	v := &Violation{Rule: "unknown-field", Where: "ConfigMap shop/web .data"}
	if got := errclass.Replace(v, errclass.Network); got != v.Error() {
		t.Errorf("Replace = %q, want %q", got, v.Error())
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

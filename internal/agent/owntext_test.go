package agent

import (
	"testing"
)

// check the excess permission refusal says its words are SetDrift's own, so the log keeps the permissions and how to take them away, not its type
func TestExcessPermissionOwnText(t *testing.T) {
	e := &ExcessPermissionError{Namespace: "setdrift", ServiceAccount: "agent", Excess: []ExcessPermission{}}
	if got := errorText(e); got != e.Error() {
		t.Errorf("errorText = %q, want %q", got, e.Error())
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

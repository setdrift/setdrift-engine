package kbuild

import (
	"testing"

	"setdrift.io/setdrift-engine/internal/errclass"
)

// check the offline error says its words are SetDrift's own, so a refused fetch prints as its sentence, not its type
func TestOfflineOwnText(t *testing.T) {
	if got, want := errclass.Replace(offlineError{}, errclass.Network), (offlineError{}).Error(); got != want {
		t.Errorf("Replace = %q, want %q", got, want)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

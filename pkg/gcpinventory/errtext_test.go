package gcpinventory

import (
	"fmt"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// check a Google API error prints as its status alone, never the message Google sent, the value made up
func TestErrorPrintsNoMessage(t *testing.T) {
	got := redact.Scrub(fmt.Errorf("listing: %w", &Error{Code: 403, Status: "PERMISSION_DENIED", Message: "token=made-up-g1"}))
	if want := "listing: Google Cloud returned HTTP 403 PERMISSION_DENIED"; got != want || strings.Contains(got, "made-up") {
		t.Errorf("Scrub = %q, want %q", got, want)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

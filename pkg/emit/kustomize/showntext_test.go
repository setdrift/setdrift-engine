package kustomize

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// check that shownText replaces a credential in a cluster's error, alone, quoted or after a key, and keeps the rest
func TestShownText(t *testing.T) {
	// fake values, put together so no scanner reads them as real ones
	token, key := "ghp_"+"A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q7r8", "AKIA"+"QX4TZ7NMB2LK9WPD"
	got := shownText(`conversion webhook failed: token=` + token + ` key "` + key + `", ok`)
	if strings.Contains(got, token) || strings.Contains(got, key) || strings.Count(got, redact.Placeholder) != 2 || !strings.HasPrefix(got, "conversion webhook failed:") {
		t.Errorf("shownText = %q", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

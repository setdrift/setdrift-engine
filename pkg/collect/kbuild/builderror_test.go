package kbuild

import (
	"errors"
	"strings"
	"testing"
)

// check a build's error names the kind of failure alone, never kustomize's text
func TestBuildErrorTakesNoText(t *testing.T) {
	for _, msg := range []string{"a patch failed: password=hunter2-x9", "hunter2-x9", "file doesn't exist: hunter2-x9", "enable-helm 'hunter2-x9'"} {
		if got := BuildError("shop", errors.New(msg), "").Error(); strings.Contains(got, "hunter2") || !strings.HasPrefix(got, "shop: kustomize can't build it (") {
			t.Errorf("%q gives %q", msg, got)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

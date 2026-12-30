// tests that the shapes a group left alone is judged by name only kinds valuePatterns has, so a renamed pattern cant drop out of it unseen

package redact

import "testing"

// check that every kind in shapeKinds is a pattern in shapeSet, and that shapeSet holds nothing else
func TestShapeKindsExist(t *testing.T) {
	got := map[string]bool{}
	for _, p := range shapeSet.patterns {
		got[p.what] = true
		if !shapeKinds[p.what] {
			t.Errorf("shapeSet holds %q, which isnt in shapeKinds", p.what)
		}
	}
	for k := range shapeKinds {
		if !got[k] {
			t.Errorf("shapeKinds names %q, which no pattern in valuePatterns is", k)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

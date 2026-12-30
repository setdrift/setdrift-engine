// tests that writePrivate writes a file whatever the length of its name

package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// check that writePrivate writes a name of every length a file system takes, and replaces it, its new file's name isnt longer for it
func TestWritePrivateLongName(t *testing.T) {
	dir := t.TempDir()
	for length := 4; length <= 255; length++ {
		p := filepath.Join(dir, strings.Repeat("a", length-3)+".pb")
		for range 2 {
			// invoking writePrivate, its defined in export.go
			if err := writePrivate(p, []byte("shop")); err != nil {
				t.Fatalf("%d bytes: %v", length, err)
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

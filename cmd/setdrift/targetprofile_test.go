// tests setdrift target-profile, writing a profile of an export that translate then reads

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// runTargetProfile runs setdrift target-profile with the arguments, and gives back what it printed and its error
func runTargetProfile(args ...string) (string, error) {
	cmd := newTargetProfileCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

// check that the profile of an export names its platform, loads in translate, and goes to a file with --output
func TestTargetProfileWrites(t *testing.T) {
	root := miniExport(t, false)
	out, err := runTargetProfile(root, "--name", "shop-prod")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "platform: eks") || !strings.Contains(out, "name: shop-prod") {
		t.Errorf("profile:\n%s", out)
	}
	file := filepath.Join(t.TempDir(), "shop-prod.yaml")
	if msg, err := runTargetProfile(root, "--name", "shop-prod", "-o", file); err != nil || !strings.Contains(msg, "Wrote "+file) {
		t.Fatalf("%v\n%s", err, msg)
	}
	if b, _ := os.ReadFile(file); string(b) != out {
		t.Errorf("the file differs from standard output:\n%s", b)
	}
	// checking translate reads it, an EKS profile on an EKS export is a translation within one cloud
	if msg, _, err := runTranslate(root, "--target-profile", file, "--unmatched", "leave-out"); err != nil {
		t.Errorf("translate with the profile: %v\n%s", err, msg)
	}
}

// check that --platform names a platform, and a path that isnt an export is said plainly
func TestTargetProfileRefuses(t *testing.T) {
	root := miniExport(t, false)
	if _, err := runTargetProfile(root, "--platform", "openshift"); err == nil || !strings.Contains(err.Error(), "--platform") {
		t.Errorf("platform: %v", err)
	}
	if _, err := runTargetProfile(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Error("a missing export was accepted")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

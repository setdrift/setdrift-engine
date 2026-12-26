// tests that a flag given without the flag it needs, or with one it cant be used with, is refused before the command reads anything

package main

import (
	"fmt"
	"strings"
	"testing"
)

// check that each relation is refused with a message naming both flags, and that a flag given with its parent is not
func TestCheckFlags(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"export", "--yes"}, "--yes (-y) is for --force, so it cannot be used without it"},
		{[]string{"export", "--from-dir", corpusInput, "-n", "shop"}, "--namespace (-n) applies to reading a cluster, so it cannot be used with --from-dir"},
		{[]string{"export", "--from-dir", corpusInput, "--no-snapshot", "--snapshot-json", "x.json"}, "--no-snapshot writes no snapshot, so it cannot be used with --snapshot-json"},
		{[]string{"verify", "--no-report", "-o", "reports", "."}, "--output (-o) names where to write the report, so it cannot be used with --no-report"},
	} {
		// invoking runCmd for each case, its defined in cmd_test.go
		_, _, err := runCmd(t, c.args...)
		if err == nil || err.Error() != c.want {
			t.Errorf("%v: got %v, want %q", c.args, err, c.want)
		}
	}
	// checking if --yes with its parent --force passes the flag checks, the missing kubeconfig fails later
	_, _, err := runCmd(t, "export", "--force", "--yes", "--kubeconfig", "/nonexistent/kubeconfig")
	if err != nil && strings.Contains(err.Error(), "cannot be used") {
		t.Errorf("--yes with --force refused: %v", err)
	}
}

// check that an empty -n value is refused on every command with -n, since an empty namespace would read every namespace
func TestEmptyNamespaceValue(t *testing.T) {
	want := "--namespace (-n) has an empty value (check for a trailing comma)"
	for _, args := range [][]string{
		{"export", "--kubeconfig", "/nonexistent/kubeconfig", "-n", "shop,"},
		{"export", "--kubeconfig", "/nonexistent/kubeconfig", "-n", ""},
		{"export", "--kubeconfig", "/nonexistent/kubeconfig", "-n", "shop,,stage"},
		{"export", "--kubeconfig", "/nonexistent/kubeconfig", "-n", "shop", "-n", " "},
		{"export", "--kubeconfig", "/nonexistent/kubeconfig", "-n", "shop", "-n", ""},
		{"diff", "--kubeconfig", "/nonexistent/kubeconfig", "a", "b", "-n", "shop", "-n", ""},
		{"verify", "--kubeconfig", "/nonexistent/kubeconfig", "-n", "shop", "-n", "", "."},
		{"diff", "--kubeconfig", "/nonexistent/kubeconfig", "a", "b", "-n", "shop,"},
		{"verify", "--kubeconfig", "/nonexistent/kubeconfig", "-n", "shop,", "."},
	} {
		// invoking runCmd for each case, its defined in cmd_test.go
		_, _, err := runCmd(t, args...)
		if err == nil || err.Error() != want {
			t.Errorf("%v: got %v, want %q", args, err, want)
		}
	}
	// checking if namespaces with no empty value pass the flag checks, the missing kubeconfig fails later
	_, _, err := runCmd(t, "export", "--kubeconfig", "/nonexistent/kubeconfig", "-n", "shop,stage")
	if err != nil && strings.Contains(err.Error(), "empty value") {
		t.Errorf("-n shop,stage refused: %v", err)
	}
}

// check that a -n value that isnt a namespace name is refused at flag time with a short hint, rather than failing later as a namespace that doesnt exist
func TestBadNamespaceValue(t *testing.T) {
	notName := `--namespace (-n) %q is not a namespace name (use lowercase letters, digits and '-')`
	space := `--namespace (-n) %q has a space (check for a space after a comma)`
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"export", "--kubeconfig", "/nonexistent/kubeconfig", "-n", "Shop"}, fmt.Sprintf(notName, "Shop")},
		{[]string{"export", "--kubeconfig", "/nonexistent/kubeconfig", "-n", "shop,stage_1"}, fmt.Sprintf(notName, "stage_1")},
		{[]string{"export", "--kubeconfig", "/nonexistent/kubeconfig", "-n", " shop"}, fmt.Sprintf(space, " shop")},
		{[]string{"export", "--kubeconfig", "/nonexistent/kubeconfig", "-n", "shop, billing"}, fmt.Sprintf(space, " billing")},
		{[]string{"diff", "--kubeconfig", "/nonexistent/kubeconfig", "a", "b", "-n", "Shop"}, fmt.Sprintf(notName, "Shop")},
		{[]string{"diff", "--kubeconfig", "/nonexistent/kubeconfig", "a", "b", "-n", "shop, billing"}, fmt.Sprintf(space, " billing")},
		{[]string{"verify", "--kubeconfig", "/nonexistent/kubeconfig", "-n", "Shop", "."}, fmt.Sprintf(notName, "Shop")},
		{[]string{"verify", "--kubeconfig", "/nonexistent/kubeconfig", "-n", "shop, billing", "."}, fmt.Sprintf(space, " billing")},
	} {
		// invoking runCmd for each case, its defined in cmd_test.go
		_, _, err := runCmd(t, c.args...)
		if err == nil || err.Error() != c.want {
			t.Errorf("%v: got %v, want %q", c.args, err, c.want)
		}
	}
	// checking if namespace names pass the flag checks on every command with -n, the missing kubeconfig fails later
	for _, args := range [][]string{
		{"export", "--kubeconfig", "/nonexistent/kubeconfig", "-n", "shop,stage-1"},
		{"diff", "--kubeconfig", "/nonexistent/kubeconfig", "a", "b", "-n", "shop,stage-1"},
		{"verify", "--kubeconfig", "/nonexistent/kubeconfig", "-n", "shop", "-n", "stage-1", "."},
	} {
		_, _, err := runCmd(t, args...)
		if err != nil && strings.Contains(err.Error(), "--namespace (-n)") {
			t.Errorf("%v refused: %v", args, err)
		}
	}
}

// check that a flag that turns its parent on does, so --cloud-project alone reads the cloud, and that the parent's conflicts still apply
func TestTurnsOn(t *testing.T) {
	for _, c := range []struct{ flag, parent string }{
		{"cloud-cluster", "cloud"}, {"cloud-location", "cloud"}, {"cloud-project", "cloud"}, {"cloud-resource-group", "cloud"},
		{"aws-cluster", "aws"}, {"aws-region", "aws"},
	} {
		// parsing the flag alone on a fresh export command, then checking it passes and its parent is on
		cmd := newExportCmd()
		if err := cmd.ParseFlags([]string{"--" + c.flag, "x"}); err != nil {
			t.Fatal(err)
		}
		if err := checkFlags(cmd); err != nil {
			t.Errorf("--%s: %v", c.flag, err)
		}
		if v := cmd.Flags().Lookup(c.parent).Value.String(); v != "true" {
			t.Errorf("--%s left --%s %s, want true", c.flag, c.parent, v)
		}
	}
	// checking if a turned on parent still conflicts with --from-dir
	_, _, err := runCmd(t, "export", "--from-dir", corpusInput, "--cloud-project", "acme-prod")
	if err == nil || !strings.Contains(err.Error(), "--from-dir") {
		t.Errorf("--cloud-project with --from-dir: got %v, want a conflict", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

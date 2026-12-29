// tests the root command's --version and the flag lines every --help prints

package main

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/internal/version"
)

// check that setdrift --version prints the same line as setdrift version
func TestVersionFlag(t *testing.T) {
	flag, _, err := runCmd(t, "--version")
	if err != nil {
		t.Fatal(err)
	}
	cmd, _, err := runCmd(t, "version")
	if err != nil {
		t.Fatal(err)
	}
	if flag != cmd || !strings.HasPrefix(flag, "setdrift "+version.Version+" ") {
		t.Errorf("--version printed %q, version printed %q", flag, cmd)
	}
}

// check that no --help shows a bool flag with [=true|false] after it, and that a bool flag still takes =false
func TestBoolFlagUsage(t *testing.T) {
	var walk func(args []string)
	walk = func(args []string) {
		out, _, err := runCmd(t, append(args, "--help")...)
		if err != nil {
			t.Fatalf("%v --help: %v", args, err)
		}
		if strings.Contains(out, "[=true|false]") {
			t.Errorf("%v --help shows [=true|false]:\n%s", args, out)
		}
		if !strings.Contains(out, "  -h, --help ") {
			t.Errorf("%v --help has no plain -h, --help line:\n%s", args, out)
		}
	}
	walk(nil)
	for _, c := range newRootCmd().Commands() {
		walk([]string{c.Name()})
	}
	// checking a bool flag still parses a value after =
	if _, _, err := runCmd(t, "export", "--unmanaged-only=false", "--from-dir", corpusInput, "-o", t.TempDir()); err != nil {
		t.Errorf("--unmanaged-only=false: %v", err)
	}
}

// check that --argocd-instance-label shows no default, as Argo CD's own default is never read
func TestArgoInstanceLabelNoDefault(t *testing.T) {
	out, _, err := runCmd(t, "export", "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "--argocd-instance-label") && (strings.Contains(line, "(default") || !strings.Contains(line, "application.instanceLabelKey")) {
			t.Errorf("flag line: %s", line)
		}
	}
}

// check that export --from-dir with a path that isnt there says what to give, not the raw lstat error
func TestFromDirMissing(t *testing.T) {
	_, _, err := runCmd(t, "export", "--from-dir", "./nope", "-o", t.TempDir())
	if err == nil || err.Error() != "./nope doesn't exist: give --from-dir a directory of manifests or a manifest file" {
		t.Errorf("got %v", err)
	}
}

// check that a list too long for its line names as many items as fit and how many more, never cutting a name
func TestFitList(t *testing.T) {
	join := func(s []string) string { return strings.Join(s, "; ") }
	items := []string{"ConfigMap web-config", "Deployment web", "Job seed", "PersistentVolumeClaim orders-data", "Secret db", "Service web"}
	if got := fitList(items, join, 200); got != join(items) {
		t.Errorf("fits: %q", got)
	}
	if got, want := fitList(items, join, 60), "ConfigMap web-config; Deployment web; Job seed, and 3 more"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := fitList([]string{strings.Repeat("x", 50), "y"}, join, 20); len([]rune(got)) > 20 || !strings.HasSuffix(got, ", and 1 more") {
		t.Errorf("one long item: %q", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

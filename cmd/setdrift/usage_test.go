// tests the root command's --version and the flag lines every --help prints

package main

import (
	"io/fs"
	"os"
	"path/filepath"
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

// check that --help still prints the help, not the version, and a subcommand's --version is refused, the version line is the root's only
func TestVersionFlagRootOnly(t *testing.T) {
	out, _, err := runCmd(t, "--help")
	if err != nil || strings.HasPrefix(out, "setdrift "+version.Version) || !strings.Contains(out, "Available Commands:") {
		t.Errorf("--help: %v %q", err, out)
	}
	if _, _, err := runCmd(t, "export", "--version"); err == nil || !strings.Contains(err.Error(), "unknown flag: --version") {
		t.Errorf("export --version: %v", err)
	}
}

// check that no code built into the binary sets a cobra template or runs a text/template
// running one makes the Go linker keep every exported method, which about doubled the binary (27 to 54 MiB on darwin/amd64), so usage and --version are written in Go
func TestNoTemplates(t *testing.T) {
	banned := []string{"SetUsageTemplate(", "SetHelpTemplate(", "SetVersionTemplate(", "AddTemplateFunc(", "UsageTemplate()", "HelpTemplate()", `"text/template"`, `"html/template"`}
	for _, dir := range []string{".", "../../pkg", "../../internal"} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, x := range banned {
				if strings.Contains(string(b), x) {
					t.Errorf("%s has %s", path, x)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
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

// check that help for a command there isn't is the same error as running it, and help for one there is still prints it
func TestHelpUnknownCommand(t *testing.T) {
	out, _, err := runCmd(t, "help", "nosuch")
	if err == nil || err.Error() != `unknown command "nosuch" for "setdrift"` || out != "" {
		t.Errorf("help nosuch: %v %q", err, out)
	}
	if out, _, err := runCmd(t, "help", "export"); err != nil || !strings.Contains(out, "--unmanaged-only") {
		t.Errorf("help export: %v %q", err, out)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// postrenderScript is the script Helm 3 runs as --post-renderer and Helm 4's plugin runs through sh
const postrenderScript = "../../contrib/helm/setdrift-chart-repo/postrender.sh"

// fakeSetDrift writes a stand-in for setdrift or kubectl-setdrift into dir
// it records its name and arguments in calls, copies stdin to stdout and exits with code
func fakeSetDrift(t *testing.T, dir, name, calls string, code int) {
	t.Helper()
	body := "#!/bin/sh\n" +
		"echo \"" + name + " $*\" >> '" + calls + "'\n" +
		"cat\n" +
		"exit " + strconv.Itoa(code) + "\n"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// runPostrender runs postrender.sh as Helm does, directly for Helm 3 or through sh for Helm 4, with only bin and the system folders on PATH
func runPostrender(t *testing.T, viaSh bool, bin, stdin string, args ...string) (string, string, int) {
	t.Helper()
	script, err := filepath.Abs(postrenderScript)
	if err != nil {
		t.Fatal(err)
	}
	var cmd *exec.Cmd
	if viaSh {
		cmd = exec.Command("sh", append([]string{script}, args...)...)
	} else {
		cmd = exec.Command(script, args...)
	}
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin"}
	cmd.Stdin = strings.NewReader(stdin)
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	code := 0
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return out.String(), errOut.String(), code
}

// TestPostrenderScriptExecutable checks the script keeps its executable bit, since Helm 3's --post-renderer refuses a file it cant run
func TestPostrenderScriptExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("postrender.sh is for macOS and Linux")
	}
	info, err := os.Stat(postrenderScript)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("%s is mode %v, Helm 3 needs it executable", postrenderScript, info.Mode().Perm())
	}
}

// TestPostrenderScript runs postrender.sh with stand-ins for setdrift and kubectl-setdrift on PATH, as Helm 3 and Helm 4 run it
func TestPostrenderScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("postrender.sh is for macOS and Linux")
	}
	const manifests = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: shop-config\n"
	const repo = "--chart-repo=oci://registry.example.com/charts"
	for _, viaSh := range []bool{false, true} {
		helm := "helm 3"
		if viaSh {
			helm = "helm 4"
		}
		t.Run(helm+"/kubectl-setdrift only", func(t *testing.T) {
			bin := t.TempDir()
			calls := filepath.Join(t.TempDir(), "calls")
			fakeSetDrift(t, bin, "kubectl-setdrift", calls, 0)
			out, errOut, code := runPostrender(t, viaSh, bin, manifests, repo)
			if code != 0 {
				t.Fatalf("exit %d, stderr %q", code, errOut)
			}
			if out != manifests {
				t.Errorf("stdout %q, want the manifests passed through", out)
			}
			got, _ := os.ReadFile(calls)
			if want := "kubectl-setdrift helm-postrender " + repo + "\n"; string(got) != want {
				t.Errorf("ran %q, want %q", got, want)
			}
		})
		t.Run(helm+"/setdrift first", func(t *testing.T) {
			bin := t.TempDir()
			calls := filepath.Join(t.TempDir(), "calls")
			fakeSetDrift(t, bin, "setdrift", calls, 0)
			fakeSetDrift(t, bin, "kubectl-setdrift", calls, 0)
			if _, errOut, code := runPostrender(t, viaSh, bin, manifests, repo); code != 0 {
				t.Fatalf("exit %d, stderr %q", code, errOut)
			}
			got, _ := os.ReadFile(calls)
			if want := "setdrift helm-postrender " + repo + "\n"; string(got) != want {
				t.Errorf("ran %q, want %q", got, want)
			}
		})
		t.Run(helm+"/exit code passed on", func(t *testing.T) {
			bin := t.TempDir()
			fakeSetDrift(t, bin, "kubectl-setdrift", filepath.Join(t.TempDir(), "calls"), 1)
			if _, _, code := runPostrender(t, viaSh, bin, manifests, repo); code != 1 {
				t.Errorf("exit %d, want 1 from kubectl-setdrift", code)
			}
		})
		t.Run(helm+"/neither on PATH", func(t *testing.T) {
			_, errOut, code := runPostrender(t, viaSh, t.TempDir(), manifests, repo)
			if code != 127 {
				t.Errorf("exit %d, want 127", code)
			}
			if !strings.Contains(errOut, "neither setdrift nor kubectl-setdrift is on PATH") {
				t.Errorf("stderr %q, want the missing SetDrift message", errOut)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

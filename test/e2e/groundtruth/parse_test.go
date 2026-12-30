// checks every ground-truth script parses under the oldest bash the suite supports, the 3.2 macOS ships, whose parser is stricter than 4's and 5's

package groundtruth_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// oldBash gives back a bash 3.x to parse with, GT_OLD_BASH if set, else /bin/bash when it is 3.x, as on macOS, else ""
func oldBash(t *testing.T) string {
	t.Helper()
	for _, b := range []string{os.Getenv("GT_OLD_BASH"), "/bin/bash"} {
		if b == "" {
			continue
		}
		out, err := exec.Command(b, "-c", "echo ${BASH_VERSINFO[0]}").Output() //#nosec G204 -- a bash the test names
		if err == nil && strings.TrimSpace(string(out)) == "3" {
			return b
		}
	}
	return ""
}

// groundtruthScripts gives back every .sh under the suite, so a new script is parsed without being listed here
func groundtruthScripts(t *testing.T) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(".", func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(p, ".sh") {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("found no scripts")
	}
	return files
}

func TestScriptsParseOnBash32(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the e2e scripts run on macOS and Linux")
	}
	b := oldBash(t)
	if b == "" {
		t.Skip("no bash 3.x here, set GT_OLD_BASH, CI parses with the bash:3.2 image")
	}
	for _, f := range groundtruthScripts(t) {
		if out, err := exec.Command(b, "-n", f).CombinedOutput(); err != nil { //#nosec G204 -- the suite's own scripts
			t.Errorf("%s doesnt parse under bash 3.2: %v\n%s", f, err, out)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

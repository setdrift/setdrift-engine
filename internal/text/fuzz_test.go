// fuzzes ShellQuote against a real POSIX shell

package text

import (
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

// check that a POSIX shell reads ShellQuote's word back as exactly the input, and as one word
func FuzzShellQuote(f *testing.F) {
	// checking if this is Windows, if so the fuzz is skipped since theres no POSIX shell
	if runtime.GOOS == "windows" {
		f.Skip("needs a POSIX shell")
	}
	// finding sh on PATH, the fuzz is skipped without one
	sh, err := exec.LookPath("sh")
	if err != nil {
		f.Skip("no sh")
	}
	// seeding with words that need quoting in different ways
	for _, s := range []string{"", "plain", "a b", "it's", "$(id)", "`id`", "a\nb", "'\"\\", "-n", "*"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		// checking if the input holds a NUL, if so its skipped since a shell word cant hold one
		if strings.ContainsRune(s, 0) {
			t.Skip("a shell word can't hold NUL")
		}
		// printing the quoted word back and then the count of words left over, which should be 0
		out, err := exec.Command(sh, "-c", "printf %s "+ShellQuote(s)+"; printf '|%d' $#", "sh").Output()
		if err != nil {
			t.Fatal(err)
		}
		// checking if the shell read back other than the input as one word
		if want := s + "|0"; string(out) != want {
			t.Fatalf("ShellQuote(%q) = %s, read back as %q", s, ShellQuote(s), out)
		}
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

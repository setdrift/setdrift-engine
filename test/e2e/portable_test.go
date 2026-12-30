// checks the e2e scripts, and the bash in their Go tests, call each command the same way on macOS, GNU coreutils and uutils coreutils

package e2e

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// a rule takes a line and says why it isnt portable, or "" when it is
type rule func(line string) string

var (
	bsdStat  = regexp.MustCompile(`\bstat\s+(-[A-Za-z]+\s+)*-[A-Za-z]*f\b`)
	gnuStat  = regexp.MustCompile(`\bstat\s+(-[A-Za-z]+\s+)*(-[A-Za-z]*c\b|--format|--printf)`)
	bsdDate  = regexp.MustCompile(`\bdate\s+(-[A-Za-z]+\s+)*-[A-Za-z]*[vjr]`)
	gnuDate  = regexp.MustCompile(`\bdate\s+(-[A-Za-z]+\s+)*(-[A-Za-z]*d\b|--date)`)
	bareSedI = regexp.MustCompile(`\bsed\s+([^|;&]*\s)?(-[A-Za-z]*i(\s|$|['"])|--in-place(\s|$))`)
	gnuLink  = regexp.MustCompile(`\breadlink\s+(-[A-Za-z]+\s+)*-[A-Za-z]*[em]`)
	mktempT  = regexp.MustCompile(`\bmktemp\s+(-[A-Za-z]+\s+)*-[A-Za-z]*t`)
)

// gnuFirst gives a rule that a line using the BSD form of a command also has the GNU form, and before it,
// since GNU and uutils take some BSD flags with another meaning, stat -f prints the file system, while macOS refuses the GNU ones, stat -c and date -d
func gnuFirst(what string, bsd, gnu *regexp.Regexp) rule {
	return func(line string) string {
		b := bsd.FindStringIndex(line)
		if b == nil {
			return ""
		}
		if g := gnu.FindStringIndex(line); g == nil || g[0] > b[0] {
			return what + " has its BSD form without the GNU form first"
		}
		return ""
	}
}

// never gives a rule that a line never matches re
func never(re *regexp.Regexp, why string) rule {
	return func(line string) string {
		if re.MatchString(line) {
			return why
		}
		return ""
	}
}

var portable = []rule{
	gnuFirst("stat", bsdStat, gnuStat),
	gnuFirst("date", bsdDate, gnuDate),
	never(bareSedI, "sed -i needs a suffix joined to it, like -i.bak, since macOS takes the next word as the suffix"),
	never(gnuLink, "readlink -e and -m are GNU's alone"),
	never(mktempT, "mktemp -t takes a prefix on macOS and a template on GNU, give a template ending XXXXXX instead"),
}

// why takes a line and says why it isnt portable, or "" when it is
func why(line string) string {
	for _, r := range portable {
		if w := r(line); w != "" {
			return w
		}
	}
	return ""
}

// check the rules catch each form that breaks one platform and pass each that works on all three
func TestPortableRules(t *testing.T) {
	for line, bad := range map[string]bool{
		`echo "KEPT $(stat -f %Lp "$f" 2>/dev/null || stat -c %a "$f")"`:                          true,
		`echo "KEPT $(stat -c %a "$f" 2>/dev/null || stat -f %Lp "$f")"`:                          false,
		`mt=$(stat -L -f %m "$1")`:                                                                true,
		`mt=$(stat -c %Y "$1" 2>/dev/null || stat -f %m "$1" 2>/dev/null || true)`:                false,
		`ago() { date -v-"$1"S +%Y%m%d%H%M.%S 2>/dev/null || date -d "-$1 sec" +%Y%m%d%H%M.%S; }`: true,
		`ago() { date -d "-$1 sec" +%Y%m%d%H%M.%S 2>/dev/null || date -v-"$1"S +%Y%m%d%H%M.%S; }`: false,
		`ends=$(date -j -u -f %Y-%m-%dT%H:%M:%S "$x" +%s)`:                                        true,
		`ends=$(date -u -d "$x" +%s 2>/dev/null || date -j -u -f %Y-%m-%dT%H:%M:%S "$x" +%s)`:     false,
		`date -r "$f" +%s`:             true,
		`date -u +%Y-%m-%dT%H:%M:%SZ`:  false,
		`sed -i 's#a#b#' "$f"`:         true,
		`sed -i '' 's#a#b#' "$f"`:      true,
		`sed -E -i 's#a#b#' "$f"`:      true,
		`sed --in-place 's#a#b#' "$f"`: true,
		`sed -i.bak 's#repository: nginx#repository: public.ecr.aws/nginx/nginx#' "$chart/values.yaml"`: false,
		`sed -n '/^--ids$/{n;p;}'`:                        false,
		`readlink -e "$f"`:                                true,
		`readlink -f "$f"`:                                false,
		`work=$(mktemp -t shop)`:                          true,
		`work=$(mktemp -d -t shop)`:                       true,
		`work=$(mktemp -d "${TMPDIR:-/tmp}/shop.XXXXXX")`: false,
		`work=$(mktemp -d)`:                               false,
	} {
		if got := why(line) != ""; got != bad {
			t.Errorf("%s: flagged %v, want %v", line, got, bad)
		}
	}
}

// check every e2e script, the article harness's too, and the bash in their Go tests, call stat, date, sed -i, readlink and mktemp the same way everywhere
func TestScriptsArePortable(t *testing.T) {
	for _, root := range []string{".", "../article2"} {
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			ext := filepath.Ext(path)
			if (ext != ".sh" && ext != ".go") || filepath.Base(path) == "portable_test.go" {
				return nil
			}
			f, err := os.Open(path) //#nosec G304 -- a file of the repo's own
			if err != nil {
				return err
			}
			defer func() { _ = f.Close() }()
			s := bufio.NewScanner(f)
			s.Buffer(make([]byte, 1<<20), 1<<20)
			for n := 1; s.Scan(); n++ {
				line := strings.TrimSpace(s.Text())
				if strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
					continue
				}
				if w := why(line); w != "" {
					t.Errorf("%s:%d: %s: %s", path, n, w, line)
				}
			}
			return s.Err()
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// check every e2e script, and the article harness's, parses under the bash 3.2 macOS ships as /bin/bash, which refuses some forms bash 5 reads,
// like a case pattern without its ( inside $( ), the e2e-local workflow checks the same in a bash 3.2 container on Linux
func TestScriptsParseUnderBash32(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the e2e scripts run on macOS and Linux")
	}
	v, err := exec.Command("/bin/bash", "-c", "echo ${BASH_VERSINFO[0]}").Output()
	if err != nil || strings.TrimSpace(string(v)) != "3" {
		t.Skip("/bin/bash isnt bash 3, the e2e-local workflow checks this in a bash 3.2 container")
	}
	for _, root := range []string{".", "../article2"} {
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Ext(path) != ".sh" {
				return err
			}
			if out, err := exec.Command("/bin/bash", "-n", path).CombinedOutput(); err != nil { //#nosec G204 -- a script of the repo's own
				t.Errorf("%s doesnt parse under bash 3.2: %s", path, out)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

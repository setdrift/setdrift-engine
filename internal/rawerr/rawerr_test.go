package rawerr

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// root gives the module's root, where go list runs
func root(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Dir(strings.TrimSpace(string(out)))
}

// want is the comment marking a line rawerr must find
var want = regexp.MustCompile(`// want (\d+) `)

// check rawerr finds each way of turning an error into text in testdata/shapes, a line each, and nothing on the lines that keep an error an error
func TestShapes(t *testing.T) {
	r := root(t)
	found, err := Check(r, "./internal/rawerr/testdata/shapes")
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(r, "internal/rawerr/testdata/shapes/shapes.go"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	wanted := map[int]string{}
	sc := bufio.NewScanner(f)
	// going through the file's lines for each want comment
	for line := 1; sc.Scan(); line++ {
		if m := want.FindStringSubmatch(sc.Text()); m != nil {
			wanted[line] = m[1]
		}
	}
	if len(wanted) < 14 {
		t.Fatalf("testdata has %d shapes, want at least 14", len(wanted))
	}
	got := map[int]bool{}
	for _, fd := range found {
		got[fd.Line] = true
		if _, ok := wanted[fd.Line]; !ok {
			t.Errorf("found where nothing is printed: %s", fd)
		}
	}
	for line, n := range wanted {
		if !got[line] {
			t.Errorf("shape %s at line %d not found", n, line)
		}
	}
}

// allowed are the places that may turn an error into text, by file, function and what was found, each with why
// each is checked to still be found, so one that no longer is gets taken off
var allowed = map[string]string{
	// pflag's error for a flag the code names that doesnt exist, a mistake in the code that panics in every test, it holds the flag's name alone
	"cmd/setdrift/flagrules.go belongsUnder: an error given to panic":  "pflag's error for a missing flag, a code mistake, panics in tests",
	"cmd/setdrift/flagrules.go turnsOn: an error given to panic":       "pflag's error for a missing flag, a code mistake, panics in tests",
	"cmd/setdrift/flagrules.go cannotUseWith: an error given to panic": "pflag's error for a missing flag, a code mistake, panics in tests",
	// reads client-go's text to take the file's name and the parser's message apart, gives back the name and the message in redact.ParseError's form, never the text
	"cmd/setdrift/kubeconfig.go hiddenKubeconfig: Error() of an error": "takes client-go's text apart, gives back its parts redacted",
	// takes the request's URL out of the text, the error it gives unwraps to the one it came from, and Scrub, which prints it, finds its text changed so keeps only the form of what it wraps
	"cmd/setdrift/kubeconfig.go hideRequestURL: Error() of an error": "takes the URL out, Scrub keeps only the forms of what it wraps",
	// the text is only searched for client-go's fixed words, credentials, refused and certificate, each error given back wraps the error with %w for Scrub
	"cmd/setdrift/kubeconfig.go explainUnreachable: Error() of an error": "only searched for fixed words, never given back",
	// reads the line number the YAML parser's text starts with, only the number is given back
	"cmd/setdrift/snapshotscan.go parseLine: Error() of an error": "reads the line number alone",
}

// check no non-test file of the binaries, the agent, the gatekeeper or the uplink turns an error into text as it is
// each error printed, logged, written or sent goes through redact.Scrub, redact.ErrorText or errclass.Replace, so what an API server, a webhook or the network sent never reaches stdout, stderr, a log or a file
func TestNoRawErrorText(t *testing.T) {
	found, err := Check(root(t), "./cmd/...", "./internal/agent/...", "./internal/gatekeeper/...", "./internal/uplink/...")
	if err != nil {
		t.Fatal(err)
	}
	raw, stale := sortOut(found, allowed)
	for _, f := range raw {
		t.Errorf("an error turned into text as it is: %s", f)
	}
	for _, key := range stale {
		t.Errorf("allowed %s is no longer found, take it off", strconv.Quote(key))
	}
}

// sortOut takes what Check found and the allowed places, and gives back what isnt allowed and each allowed place no longer found
func sortOut(found []Finding, allowed map[string]string) ([]Finding, []string) {
	var raw []Finding
	seen := map[string]bool{}
	for _, f := range found {
		key := f.File + " " + f.Func + ": " + f.What
		if _, ok := allowed[key]; ok {
			seen[key] = true
			continue
		}
		raw = append(raw, f)
	}
	var stale []string
	for key := range allowed {
		if !seen[key] {
			stale = append(stale, key)
		}
	}
	return raw, stale
}

// check sortOut lets an allowed place through, keeps another rule in the same function, and names an allowed place no longer found
func TestSortOut(t *testing.T) {
	found := []Finding{{File: "a.go", Func: "f", What: "Error() of an error"}, {File: "a.go", Func: "f", What: "an error given to panic"}}
	raw, stale := sortOut(found, map[string]string{"a.go f: Error() of an error": "why", "b.go g: Error() of an error": "why"})
	if len(raw) != 1 || raw[0].What != "an error given to panic" || len(stale) != 1 || stale[0] != "b.go g: Error() of an error" {
		t.Errorf("raw %v, stale %v", raw, stale)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// measures the redaction against the true positives of an outside rule set, gitleaks' rule fixtures, fetched by scripts/redact-gate.sh when it runs and never kept in the repository
// the corpus in testdata/credentials.txt is a regression check, this is the miss rate on shapes SetDrift didnt write

package redact_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// fixture is one true positive from the outside rule set, the rule that finds it, the line its in and the secret in that line
type fixture struct {
	Rule   string `json:"rule"`
	Line   string `json:"line"`
	Secret string `json:"secret"`
}

// check how many of the outside rule set's secrets the redactor misses, on their own under a neutral key and in their line of code
// it runs only when SETDRIFT_UPSTREAM names the fixtures file, and fails when the share missed is over testdata/upstream-floor.txt
// the output names rules and counts, never a value, and SETDRIFT_UPSTREAM_REPORT names a file to write the stated miss rate to
func TestUpstreamFixtures(t *testing.T) {
	path := os.Getenv("SETDRIFT_UPSTREAM")
	// checking if a fixtures file was given, if not the test is skipped, scripts/redact-gate.sh gives one
	if path == "" {
		t.Skip("SETDRIFT_UPSTREAM not set, run scripts/redact-gate.sh")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var fixtures []fixture
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	// reading one fixture a line
	for sc.Scan() {
		var x fixture
		// checking if the line parses, a line that doesnt is a broken file
		if err := json.Unmarshal(sc.Bytes(), &x); err != nil {
			t.Fatal(err)
		}
		fixtures = append(fixtures, x)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	// checking if there are any, an empty file means the fetch failed
	if len(fixtures) == 0 {
		t.Fatal("no fixtures in " + path)
	}
	var bareMissed, lineMissed int
	missedRules, lineRules := map[string]int{}, map[string]int{}
	rules := map[string]bool{}
	// going through the fixtures, judging each secret on its own and its line
	for _, x := range fixtures {
		rules[x.Rule] = true
		// invoking Values on the secret under a neutral key, its defined in embedded.go
		if _, red := redact.Values(map[string]any{"value": x.Secret}); len(red) == 0 {
			bareMissed++
			missedRules[x.Rule]++
		}
		// invoking Values on the line under a neutral key, and checking if the secret survived in it
		v, _ := redact.Values(map[string]any{"value": x.Line})
		if strings.Contains(v.(map[string]any)["value"].(string), x.Secret) {
			lineMissed++
			lineRules[x.Rule]++
		}
	}
	names := make([]string, 0, len(missedRules))
	// listing the rules with misses, most missed first
	for r := range missedRules {
		names = append(names, r)
	}
	slices.SortFunc(names, func(a, b string) int {
		// ordering by count, then by name
		if missedRules[a] != missedRules[b] {
			return missedRules[b] - missedRules[a]
		}
		return strings.Compare(a, b)
	})
	report := fmt.Sprintf("upstream fixtures: %d secrets from %d rules\non their own under a neutral key: %d missed (%s), in %d rules\nin their line of code: %d missed (%s)\n",
		len(fixtures), len(rules), bareMissed, rate(bareMissed, len(fixtures)), len(missedRules), lineMissed, rate(lineMissed, len(fixtures)))
	var b strings.Builder
	b.WriteString(report)
	b.WriteString("rules with misses, secrets missed on their own:\n")
	// writing each rule with its count
	for _, r := range names {
		fmt.Fprintf(&b, "  %s %d\n", r, missedRules[r])
	}
	b.WriteString("rules with misses, secrets missed in their line:\n")
	// writing each rule with its count, by name
	for _, r := range slices.Sorted(maps.Keys(lineRules)) {
		fmt.Fprintf(&b, "  %s %d\n", r, lineRules[r])
	}
	t.Log(b.String())
	// checking if a report file was asked for, if so the stated rate is written to it
	if out := os.Getenv("SETDRIFT_UPSTREAM_REPORT"); out != "" {
		if err := os.WriteFile(out, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	floors := upstreamFloors(t)
	// checking if more were missed than the floors allow, on their own and in their line
	for _, c := range []struct {
		name   string
		missed int
	}{{"bare", bareMissed}, {"line", lineMissed}} {
		if got := 100 * float64(c.missed) / float64(len(fixtures)); got > floors[c.name] {
			t.Errorf("%s: %.1f%% of upstream secrets missed, want at most %.1f%% (testdata/upstream-floor.txt)", c.name, got, floors[c.name])
		}
	}
}

// upstreamFloors reads testdata/upstream-floor.txt, a line each of bare or line and the most that may be missed as a percentage, # starts a comment
func upstreamFloors(t *testing.T) map[string]float64 {
	t.Helper()
	b, err := os.ReadFile("testdata/upstream-floor.txt")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	// reading each line that isnt a comment
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		// checking if its a comment or blank
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, _ := strings.Cut(line, " ")
		f, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil {
			t.Fatalf("upstream-floor.txt: %q: %v", line, err)
		}
		out[name] = f
	}
	// checking if both floors are there
	if _, ok := out["bare"]; !ok {
		t.Fatal("upstream-floor.txt has no bare line")
	}
	if _, ok := out["line"]; !ok {
		t.Fatal("upstream-floor.txt has no line line")
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests that the collector's shapes and the gatekeeper's formats give the same verdict and the same span on every value, the two share no code, so a change to either one's lengths, classes or boundaries fails here
// the values are built from both sides' patterns, each class member at each end of its run, each length bound, and each character beside a token, then fuzzed from there

package redact

import (
	"flag"
	"fmt"
	"regexp"
	"regexp/syntax"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
	"setdrift.io/setdrift-engine/internal/testguard"
)

// parityPair is one gatekeeper format and the collector's shape of the same credential
// wider is where the collector is meant to find more than the gatekeeper, values the gatekeeper passes and the collector still replaces, empty when the two are the same,
// and holding, when set, characters wider's first group holds one of, for a difference a pattern alone cant say
// the collector finds a value exactly when the gatekeeper's format or wider does, so a gatekeeper that takes more or less, or a collector that takes more or less, fails
type parityPair struct {
	rule, kind, wider, holding string
}

// parityPairs pair each gatekeeper format with its collector shape, TestParityPairsCover checks none is missing on either side
var parityPairs = []parityPair{
	{"private-key", "a private key", "", ""},
	// one whose 16 hold a 0, 1, 8 or 9, the collector takes every digit, the gatekeeper base32's 2 to 7 alone
	{"aws-key", "an AWS access key", `(?:^|[^0-9A-Z])(?:AKIA|ASIA)([0-9A-Z]{16})(?:[^0-9A-Z]|$)`, "0189"},
	{"github-token", "a GitHub token", "", ""},
	// a fine-grained token of 50 to 59
	{"github-token", "a GitHub fine-grained token", `(?:^|[^0-9A-Za-z])github_pat_[A-Za-z0-9_]{50,59}(?:[^A-Za-z0-9_]|$)`, ""},
	// xoxe and xoxo, any of 10 to 19, and an app token
	{"slack-token", "a Slack token", `(?:^|[^0-9A-Za-z])(?:xox[eo]-[A-Za-z0-9-]{10,}|xox[abprs]-[A-Za-z0-9-]{10,19}(?:[^A-Za-z0-9-]|$)|xapp-\d-[A-Z0-9]+-\d+-[a-z0-9]+)`, ""},
	// a test key
	{"stripe-key", "a Stripe key", `(?:^|[^0-9A-Za-z])[rs]k_test_[0-9A-Za-z]{20,}`, ""},
	// one after an _ or -, or one that runs on past its 35
	{"google-key", "a Google API key", `[_-]AIza[0-9A-Za-z_-]{35}|(?:^|[^0-9A-Za-z])AIza[0-9A-Za-z_-]{36}`, ""},
	// one after an _ or -, or a signature of 10 to 15
	{"jwt", "a JSON web token", `[_-]eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{10,}|(?:^|[^0-9A-Za-z])eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{10,15}(?:[^A-Za-z0-9_-]|$)`, ""},
	{"setdrift-api-token", "a SetDrift API token", "", ""},
	{"azure-storage-key", "an Azure storage account key", "", ""},
}

// urlKinds are the shapes the gatekeeper's URL rules judge, url-token-user and url-password, not a format, theyre not paired here
var urlKinds = map[string]bool{"a URL with a password": true, "a URL with a token as its user": true}

// parityDetector is both sides, compiled once, each gatekeeper format and each collector shape as a set of its own
type parityDetector struct {
	pairs []parityPair
	// gk are the gatekeeper's formats by rule, and gkLead and gkTrail whether one starts or ends with a group of the characters beside it
	gk             map[string]*regexp.Regexp
	gkLead, gkTail map[string]bool
	// own are the collector's shapes by kind, each alone, keeping its keywords and checks
	own map[string]*patternSet
	// wider are the pairs' wider patterns by kind
	wider map[string]*regexp.Regexp
}

// newParityDetector compiles both sides
func newParityDetector(t testing.TB) *parityDetector {
	d := &parityDetector{pairs: parityPairs, gk: map[string]*regexp.Regexp{}, gkLead: map[string]bool{}, gkTail: map[string]bool{}, own: map[string]*patternSet{}, wider: map[string]*regexp.Regexp{}}
	for _, p := range parityPairs {
		if p.wider != "" {
			d.wider[p.kind] = regexp.MustCompile(p.wider)
		}
	}
	tail := regexp.MustCompile(`\(\$\|\[\^[^\]]*\]\)$`)
	for _, s := range contract.Shapes() {
		d.gk[s.Rule] = regexp.MustCompile(s.Pattern)
		d.gkLead[s.Rule] = strings.HasPrefix(s.Pattern, "(^|")
		d.gkTail[s.Rule] = tail.MatchString(s.Pattern)
	}
	for _, p := range shapeSet.patterns {
		if d.own[p.what] != nil && !urlKinds[p.what] {
			t.Fatalf("shapeSet has %q twice, the parity test pairs one pattern with each format", p.what)
		}
		d.own[p.what] = newPatternSet([]valuePattern{p}, locators, true)
	}
	return d
}

// isWider tells if s is where the collector is meant to find p's kind and the gatekeeper isnt, by p's wider and holding
func (d *parityDetector) isWider(p parityPair, s string) bool {
	re := d.wider[p.kind]
	if re == nil {
		return false
	}
	if p.holding == "" {
		return re.MatchString(s)
	}
	for _, m := range re.FindAllStringSubmatch(s, -1) {
		if strings.ContainsAny(m[1], p.holding) {
			return true
		}
	}
	return false
}

// gkSpan gives back where the gatekeeper's format finds the token itself in s, without the characters beside it
func (d *parityDetector) gkSpan(rule, s string) (start, end int, ok bool) {
	ix := d.gk[rule].FindStringSubmatchIndex(s)
	if ix == nil {
		return 0, 0, false
	}
	start, end = ix[0], ix[1]
	if d.gkLead[rule] {
		start = ix[3]
	}
	if d.gkTail[rule] {
		end = ix[len(ix)-2]
	}
	return start, end, true
}

// check compares the two sides on s, giving back each difference, and the rules and kinds each side found it to be, for TestDetectorParity's counts
func (d *parityDetector) check(s string) (diffs []string, gkHit, ownHit, widerHit map[string]bool) {
	gkHit, ownHit, widerHit = map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, p := range d.pairs {
		gs, ge, g := d.gkSpan(p.rule, s)
		// a GitHub format finds either kind of token, each kind is judged by its own part of it
		if g && p.rule == "github-token" && strings.HasPrefix(s[gs:], "github_pat_") != (p.kind == "a GitHub fine-grained token") {
			g = false
			if m := d.gk[p.rule].FindAllStringSubmatchIndex(s, -1); len(m) > 1 {
				for _, ix := range m[1:] {
					if st := ix[3]; strings.HasPrefix(s[st:], "github_pat_") == (p.kind == "a GitHub fine-grained token") {
						gs, ge, g = st, ix[1], true
						break
					}
				}
			}
		}
		why, cs, ce := matchSpan(d.own[p.kind], s)
		c := why != ""
		w := d.isWider(p, s)
		if g {
			gkHit[p.rule] = true
		}
		if c {
			ownHit[p.kind] = true
		}
		if w && !g {
			widerHit[p.kind] = true
		}
		switch {
		case g && !c:
			diffs = append(diffs, fmt.Sprintf("the gatekeeper refuses it as %s, the collector doesnt find %s, so the snapshot locks down", p.rule, p.kind))
		case c && !g && !w:
			diffs = append(diffs, fmt.Sprintf("the collector finds %s, the gatekeeper passes it as %s, and the collector isnt meant to take more there", p.kind, p.rule))
		case !c && w:
			diffs = append(diffs, fmt.Sprintf("the collector is meant to find %s wider than %s, and doesnt", p.kind, p.rule))
		// the same token, found at the same place, ends at the same place too
		case g && c && cs < ge && gs < ce && (cs != gs || ce != ge):
			diffs = append(diffs, fmt.Sprintf("%s: the gatekeeper's token is [%d,%d), the collector's [%d,%d)", p.rule, gs, ge, cs, ce))
		}
	}
	// what the collector sends, the value with what it found replaced, holds nothing the gatekeeper refuses, one line or among others
	for _, v := range []string{s, "acme:\n" + s + "\nshop"} {
		out := v
		if matchValueIn(shapeSet, v) != "" {
			out = scrub(v)
		}
		for _, p := range d.pairs {
			if _, _, ok := d.gkSpan(p.rule, out); ok {
				diffs = append(diffs, fmt.Sprintf("the collector sends %q, which the gatekeeper refuses as %s", out, p.rule))
			}
		}
	}
	return diffs, gkHit, ownHit, widerHit
}

// sideRunes are the characters tried beside a token and in each place of its runs, all of printable ASCII and its whitespace, and characters past ASCII,
// a letter with an accent, a CJK character, an emoji, a zero-width space, a no-break space and a byte order mark
var sideRunes = func() []rune {
	var out []rune
	for c := rune(0x20); c < 0x7f; c++ {
		out = append(out, c)
	}
	return append(out, '\t', '\n', '\r', 'é', 'ü', '中', '😀', '\u200b', '\u00a0', '\ufeff')
}()

// parityLong is how far past its least an unbounded repeat is built at its longest
const parityLong = 64

// parityValues builds values from a pattern, each a single change from its plainest one, lengths alone when lengths is true, each class its plainest character
type parityValues struct{ lengths bool }

// parityHas tells if a character class takes c
func parityHas(re *syntax.Regexp, c rune) bool {
	for i := 0; i+1 < len(re.Rune); i += 2 {
		if c >= re.Rune[i] && c <= re.Rune[i+1] {
			return true
		}
	}
	return false
}

// parityFirst gives back the first of sideRunes a class takes, a letter or digit first when it takes one, so a run of it reads as a token
func parityFirst(re *syntax.Regexp) rune {
	for _, c := range "aA0" + string(sideRunes) {
		if parityHas(re, c) {
			return c
		}
	}
	return re.Rune[0]
}

// parityUnit tells if re is one character, a class or a literal of one, whose run can have each of sideRunes put in each place
func parityUnit(re *syntax.Regexp) bool {
	return re.Op == syntax.OpCharClass || re.Op == syntax.OpAnyChar || re.Op == syntax.OpAnyCharNotNL || (re.Op == syntax.OpLiteral && len(re.Rune) == 1)
}

// values gives back the values of re, the first its plainest, each repeat at its least or once, each alternative the first, and each other one change from it
// a class gives one value for each of sideRunes, those it takes and those it doesnt
func (c parityValues) values(re *syntax.Regexp) []string {
	switch re.Op {
	case syntax.OpLiteral:
		return []string{string(re.Rune)}
	case syntax.OpCharClass:
		out := []string{string(parityFirst(re))}
		if c.lengths {
			return out
		}
		for _, r := range sideRunes {
			out = append(out, string(r))
		}
		return out
	case syntax.OpAnyCharNotNL, syntax.OpAnyChar:
		return []string{"a"}
	case syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText, syntax.OpEmptyMatch, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return []string{""}
	case syntax.OpCapture:
		return c.values(re.Sub[0])
	case syntax.OpAlternate:
		var out []string
		for _, sub := range re.Sub {
			out = append(out, c.values(sub)...)
		}
		return out
	case syntax.OpConcat:
		parts := make([][]string, len(re.Sub))
		for i, sub := range re.Sub {
			parts[i] = c.values(sub)
		}
		join := func(at, j int) string {
			var b strings.Builder
			for i, p := range parts {
				if i == at {
					b.WriteString(p[j])
				} else {
					b.WriteString(p[0])
				}
			}
			return b.String()
		}
		out := []string{join(-1, 0)}
		for i, p := range parts {
			for j := 1; j < len(p); j++ {
				out = append(out, join(i, j))
			}
		}
		return out
	case syntax.OpStar:
		return c.repeat(re.Sub[0], 0, -1)
	case syntax.OpPlus:
		return c.repeat(re.Sub[0], 1, -1)
	case syntax.OpQuest:
		return c.repeat(re.Sub[0], 0, 1)
	case syntax.OpRepeat:
		return c.repeat(re.Sub[0], re.Min, re.Max)
	}
	panic("a pattern op the parity corpus doesnt build: " + re.Op.String())
}

// repeat gives back the values of sub repeated least to most times, most -1 for no end
// its plainest is at its least or once, then one short of its least, its least, one past it, one short of its most, its most and one past it, or parityLong past its least with no end,
// and, for a run of one character, the run at its least with each of sub's values in its first place, its last and the place that makes it one short of its least
func (c parityValues) repeat(sub *syntax.Regexp, least, most int) []string {
	vals := c.values(sub)
	run := func(n int) string { return strings.Repeat(vals[0], n) }
	n := max(least, 1)
	out := []string{run(n)}
	lengths := []int{least - 1, least, least + 1}
	if most == -1 {
		lengths = append(lengths, least+parityLong)
	} else {
		lengths = append(lengths, most-1, most, most+1)
	}
	seen := map[int]bool{n: true}
	for _, l := range lengths {
		if l >= 0 && !seen[l] {
			seen[l] = true
			out = append(out, run(l))
		}
	}
	at := map[int]bool{0: true, n - 1: true}
	if least >= 1 {
		at[least-1] = true
	}
	for i := range at {
		if c.lengths {
			break
		}
		for _, v := range vals[1:] {
			if !parityUnit(sub) && i != 0 {
				continue
			}
			out = append(out, run(i)+v+run(n-1-i))
		}
	}
	return out
}

// parityCorpus gives back the values built from every pattern on both sides and each wider one, and each of its lengths and alternatives with each of sideRunes beside it
func parityCorpus(t testing.TB) []string {
	var patterns []string
	for _, s := range contract.Shapes() {
		patterns = append(patterns, s.Pattern)
	}
	for _, p := range shapeSet.patterns {
		if !urlKinds[p.what] {
			patterns = append(patterns, p.re.String())
		}
	}
	for _, p := range parityPairs {
		if p.wider != "" {
			patterns = append(patterns, p.wider)
		}
	}
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, p := range patterns {
		re, err := syntax.Parse(p, syntax.Perl)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		for _, v := range (parityValues{}).values(re) {
			add(v)
		}
		// each length and alternative, each with each of sideRunes before it, after it and on both sides
		for _, v := range (parityValues{lengths: true}).values(re) {
			for _, r := range sideRunes {
				add(string(r) + v)
				add(v + string(r))
				add(string(r) + v + string(r))
			}
		}
	}
	return out
}

// check that parityPairs pairs every gatekeeper format and every collector shape the gatekeeper refuses, so a new one on either side fails here until its paired and built from
func TestParityPairsCover(t *testing.T) {
	rules, kinds := map[string]bool{}, map[string]bool{}
	for _, p := range parityPairs {
		rules[p.rule], kinds[p.kind] = true, true
	}
	for _, s := range contract.Shapes() {
		if !rules[s.Rule] {
			t.Errorf("the gatekeeper's %s isnt in parityPairs", s.Rule)
		}
	}
	for k := range shapeKinds {
		if !kinds[k] && !urlKinds[k] {
			t.Errorf("the collector's %q isnt in parityPairs", k)
		}
	}
	for _, p := range parityPairs {
		if !shapeKinds[p.kind] {
			t.Errorf("parityPairs names %q, which isnt in shapeKinds", p.kind)
		}
	}
}

// check that the two sides agree on every value of the corpus, and that each format, each shape and each wider one finds some of them, so none is built from nothing
// its about a minute under -race, so it runs in redact-gate.yaml's plain step instead (testguard.Heavy)
func TestDetectorParity(t *testing.T) {
	testguard.Heavy(t)
	d := newParityDetector(t)
	values := parityCorpus(t)
	gk, own, wider := map[string]int{}, map[string]int{}, map[string]int{}
	failed := 0
	for _, v := range values {
		diffs, g, c, w := d.check(v)
		for k := range g {
			gk[k]++
		}
		for k := range c {
			own[k]++
		}
		for k := range w {
			wider[k]++
		}
		for _, diff := range diffs {
			if failed++; failed <= 40 {
				t.Errorf("%q: %s", v, diff)
			}
		}
	}
	if failed > 40 {
		t.Errorf("and %d more differences", failed-40)
	}
	for _, p := range parityPairs {
		if gk[p.rule] == 0 {
			t.Errorf("no value the gatekeeper refuses as %s", p.rule)
		}
		if own[p.kind] == 0 {
			t.Errorf("no value the collector finds as %s", p.kind)
		}
		if p.wider != "" && wider[p.kind] == 0 {
			t.Errorf("%s is meant to be wider than %s, and no value shows it, take it out of parityPairs if its the same now", p.kind, p.rule)
		}
	}
	t.Logf("%d values, the gatekeeper refuses by rule %v, the collector finds by kind %v, wider %v", len(values), gk, own, wider)
}

// FuzzDetectorParity is TestDetectorParity on values the fuzzer makes from the corpus, every one when fuzzing, every 64th as a seed otherwise, so go test stays quick
// fuzz it with -parallel 8 at most, more workers map past testguard's ceiling
func FuzzDetectorParity(f *testing.F) {
	values := parityCorpus(f)
	fuzzing := flag.Lookup("test.fuzz") != nil && flag.Lookup("test.fuzz").Value.String() != ""
	for i, v := range values {
		if fuzzing || i%64 == 0 {
			f.Add(v)
		}
	}
	d := newParityDetector(f)
	f.Fuzz(func(t *testing.T, s string) {
		// the vendors' example keys are no shape on either side, and theyre matched exactly, see examples.go, the formats here are compared without that
		if strings.Contains(s, "EXAMPLE") || len(s) > 4096 {
			return
		}
		diffs, _, _, _ := d.check(s)
		for _, diff := range diffs {
			t.Errorf("%q: %s", s, diff)
		}
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

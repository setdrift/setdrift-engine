// tests that the quick checks before a pattern never skip a value the pattern matches

package redact

import (
	"maps"
	"math/rand/v2"
	"strings"
	"testing"
)

// pgFields are what the fields of the random .pgpass lines are, and pgNoise what is put in them
var pgFields, pgNoise = []string{"db.shop", "5432", "*", "app", "hunter22", "x", ""}, []string{":", " ", "\t", "\r", "\f", "\n", "#"}

// pgLine gives back a random line of five fields with colons between, with up to 3 bytes of noise put in anywhere
func pgLine(r *rand.Rand) string {
	f := make([]string, 5)
	for i := range f {
		f[i] = pgFields[r.IntN(len(pgFields))]
	}
	v := strings.Join(f, ":")
	for range r.IntN(4) {
		k := r.IntN(len(v) + 1)
		v = v[:k] + pgNoise[r.IntN(len(pgNoise))] + v[k:]
	}
	return v
}

// check that pgpassShape is true for every value .pgpass's pattern matches, in random lines of colons, spaces, # and the rest
func TestPgpassShapeKeepsMatches(t *testing.T) {
	seed := uint64(1)
	r := rand.New(rand.NewPCG(seed, 7))
	var re = func() valuePattern {
		for _, p := range valuePatterns {
			if p.what == "a .pgpass line" {
				return p
			}
		}
		t.Fatal("no .pgpass pattern")
		return valuePattern{}
	}()
	matched := 0
	for i := range 200_000 {
		v := pgLine(r)
		if re.re.MatchString(v) {
			matched++
			if !pgpassShape(strings.ToLower(v)) {
				t.Fatalf("seed %d, run %d: pgpassShape skips %q, which the pattern matches", seed, i, v)
			}
		}
	}
	// checking if the random lines matched often enough to mean something
	if matched < 100 {
		t.Fatalf("seed %d: only %d of the random values matched", seed, matched)
	}
	for _, c := range []struct {
		v    string
		want bool
	}{
		{"db.shop.svc:5432:shop:app:hunter22", true},
		{"# db.shop.svc:5432:shop:app:hunter22", false},
		{"db#1:5432:shop:app:hunter22", false},
		{"db:5432:shop:app:pass#1", true},
		{`{"a":1,"b":2,"c":3,"d":4}`, true},
		{`{"a":1, "b":2,"c":3,"d":4}`, false},
		{"a:1:b:c:d:e", false},
		{"x\ndb:5432:shop:app:hunter22\ny", true},
		{"db:5432:shop:app:hunter22\r", false},
	} {
		if got := pgpassShape(strings.ToLower(c.v)); got != c.want {
			t.Errorf("pgpassShape(%q) = %v, want %v", c.v, got, c.want)
		}
	}
}

// check that locateEach finds what it found before runStarts, the same span, in random text of URLs, words and spaces
func TestRunStartsFindTheSame(t *testing.T) {
	seed := uint64(1)
	r := rand.New(rand.NewPCG(seed, 11))
	var p valuePattern
	for _, q := range valuePatterns {
		if q.what == "a token in a URL's path" {
			p = q
		}
	}
	locate := locators[p.what]
	if locate == nil {
		t.Fatal("no locator")
	}
	parts := []string{"https://", "HTTP://", "http:\\/\\/", "xhttp://", "_https://", "-http://", "api.acme.io", "/v1/", "bot123456:", "AAH9kq2Lx7Rm4Tz8Wn5Pv3Yb6Jc1Fd0GsQe", "/send", " ", "\"", ",", "h", "ttp", "s", "a", "9"}
	// a pattern with no run start would find the same span both ways, so the comparison would prove nothing
	if runStarts[p.what] == nil {
		t.Fatalf("no run start for %q", p.what)
	}
	saved := runStarts
	t.Cleanup(func() { runStarts = saved })
	without := maps.Clone(saved)
	delete(without, p.what)
	found := 0
	for i := range 20_000 {
		var b strings.Builder
		for range 1 + r.IntN(24) {
			b.WriteString(parts[r.IntN(len(parts))])
		}
		v := b.String()
		runStarts = without
		s0, e0, ok0 := locateEach(p, locate, v)
		runStarts = saved
		s1, e1, ok1 := locateEach(p, locate, v)
		if s0 != s1 || e0 != e1 || ok0 != ok1 {
			t.Fatalf("seed %d, run %d: %q found (%d %d %v) before, (%d %d %v) now", seed, i, v, s0, e0, ok0, s1, e1, ok1)
		}
		if ok0 {
			found++
		}
	}
	// checking if the random text held a token often enough to mean something
	if found < 50 {
		t.Fatalf("seed %d: only %d of the random values held a token", seed, found)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

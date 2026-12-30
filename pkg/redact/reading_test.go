// tests a Reading, what one object's reading may inflate, Unread, Scan, ScanValues and Values each bounded by it, a word inflated once, and a word past it hidden

package redact

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/cputime"
)

// bombWords gives back n words, each base64 of gzip of 1 MiB of zeros, about 1.4 KB each, spaced
func bombWords(n int) string {
	return strings.TrimSpace(strings.Repeat(unreadGzip(strings.Repeat("\x00", maxGunzip))+" ", n))
}

// check that many gzipped words in one value inflate no more than one object may, 100 times the words takes no more than 10 times as long
func TestReadingBombs(t *testing.T) {
	heavy(t)
	const maxRatio, maxLarge = 10.0, 5 * time.Second
	looks := map[string]func(s string) func(){
		"Unread of a string": func(s string) func() { return func() { Unread(s) } },
		"Unread of a map":    func(s string) func() { return func() { Unread(map[string]any{"data": s}) } },
		"ScanValues":         func(s string) func() { return func() { ScanValues(map[string]any{"data": s}) } },
		"Values":             func(s string) func() { return func() { Values(map[string]any{"data": s}) } },
		"Unread then Scan": func(s string) func() {
			cm := map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "shop"}, "data": map[string]any{"a": s}}
			return func() {
				r := NewReading()
				r.Unread(cm)
				r.Scan(cm)
			}
		},
	}
	words := map[int]string{10: bombWords(10), 100: bombWords(100), 1000: bombWords(1000)}
	for _, name := range slices.Sorted(maps.Keys(looks)) {
		look := looks[name]
		// each size alone is under the cap, timed by the thread's CPU, so a busy machine doesnt count
		for _, n := range []int{10, 100, 1000} {
			if d := cputime.Thread(look(words[n])); d > maxLarge {
				t.Errorf("%s of %d words took %s of CPU, the cap is %s", name, n, d, maxLarge)
			}
		}
		ratio, base, took := cputime.Growth(look(words[10]), look(words[1000]), 5, maxRatio)
		t.Logf("%s: 10 words %.2fms, 1000 words %.2fms, ratio %.1f", name, base.Seconds()*1000, took.Seconds()*1000, ratio)
		if ratio > maxRatio {
			t.Errorf("%s took %.1f times as long at 1000 words as at 10, the limit %.0f", name, ratio, maxRatio)
		}
	}
}

// check that a word past what the object may inflate is hidden, said with a fixed reason, and never shown
func TestReadingBudgetOut(t *testing.T) {
	// five words of 1 MiB each, the fifth is past the 4 MiB one object may inflate, it ends in a word the reasons must not hold
	s := bombWords(5)
	last := s[strings.LastIndex(s, " ")+1:]
	why := Unread(map[string]any{"data": s})
	if !slices.Contains(why, budgetOut) {
		t.Errorf("Unread = %q, want %q", why, budgetOut)
	}
	for _, w := range why {
		if strings.Contains(w, last[:16]) {
			t.Errorf("reason %q shows the value", w)
		}
	}
	hits := ScanValues(map[string]any{"data": s})
	if !slices.Contains(hits, Hit{Path: "data", Why: tooLarge}) {
		t.Errorf("ScanValues = %v, want data %s", hits, tooLarge)
	}
	v, paths := Values(map[string]any{"data": s})
	got := v.(map[string]any)["data"].(string)
	if !strings.Contains(got, Placeholder) || strings.Count(got, last) != 4 || !slices.Contains(paths, "data") {
		t.Errorf("Values kept the word past the budget, paths %q", paths)
	}
	// a word Unread finds only once a value is URL-decoded is taken from the same budget, and hidden once it runs out
	r := NewReading()
	r.Unread(bombWords(4))
	pct := strings.NewReplacer("/", "%2F", "+", "%2B").Replace(unreadGzip("password: Hunter2Hunter2 " + strings.Repeat("x", 100)))
	if why := r.Unread("x=" + pct); !slices.Contains(why, budgetOut) {
		t.Errorf("Unread of a URL-encoded word past the budget = %q, want %q", why, budgetOut)
	}
}

// check that each gzipped word is inflated once for an object, however many looks read it
func TestReadingInflatesOnce(t *testing.T) {
	const n = 50
	var words []string
	for i := range n {
		words = append(words, unreadGzip(fmt.Sprintf("acme shop line %d, %s", i, strings.Repeat("y", 64))))
	}
	v := map[string]any{"data": strings.Join(words, " "), "list": []any{words[0], words[1]}}
	r := NewReading()
	r.Unread(v)
	r.ScanValues(v)
	r.Unread(v)
	if got := r.judging.read.inflates; got != n {
		t.Errorf("inflated %d times for %d words, want once each", got, n)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

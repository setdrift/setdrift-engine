// tests the corpus loads, and the ratchet that keeps a pull request from doing worse than main on it

package secretbar

import (
	"os"
	"strings"
	"testing"
)

// dir is the corpus, from this package
const dir = "../../testdata/corpus/secret-bar"

// check that every case file loads and every case builds, the measuring test checks each value is in its object
func TestLoad(t *testing.T) {
	cases, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string][2]int{}
	for _, c := range cases {
		n := by[c.Source]
		if c.Secret {
			n[0]++
		} else {
			n[1]++
		}
		by[c.Source] = n
	}
	t.Logf("%d cases, secrets and not by source %v", len(cases), by)
}

// check that the corpus results of this tree do no worse than main's on any case main had, when SECRETBAR_MAIN names main's baseline.json
// CI gives it from the pull request's base, a pull request may only add cases or do better
func TestRatchet(t *testing.T) {
	base := os.Getenv("SECRETBAR_MAIN")
	if base == "" {
		t.Skip("SECRETBAR_MAIN not set, CI sets it to main's testdata/corpus/secret-bar/baseline.json")
	}
	if _, err := os.Stat(base); err != nil {
		t.Skipf("main has no baseline yet: %v", err)
	}
	b, err := Read(base)
	if err != nil {
		t.Fatal(err)
	}
	h, err := Read(dir + "/baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	ch := Compare(b, h)
	for _, w := range ch.Worse {
		t.Errorf("worse than main: %s", w)
	}
	for _, id := range ch.Removed {
		t.Errorf("case %s is on main and not here, a case is never taken out", id)
	}
	t.Logf("%d cases added, %d results better than main", len(ch.Added), len(ch.Better))
}

// check that Compare finds a case gone worse, and takes a new case or a better one as no regression
func TestCompare(t *testing.T) {
	base := &Results{Cases: []string{"a", "b", "c"}, Paths: map[string]*Path{"export": {Missed: []string{"a"}, Flagged: []string{}}}}
	head := &Results{Cases: []string{"a", "b", "c", "d"}, Paths: map[string]*Path{"export": {Missed: []string{"b", "d"}, Flagged: []string{"c"}}}}
	ch := Compare(base, head)
	if strings.Join(ch.Worse, ",") != "export misses b,export flags c" || strings.Join(ch.Better, ",") != "export no longer misses a" || strings.Join(ch.Added, ",") != "d" {
		t.Errorf("got %+v", ch)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

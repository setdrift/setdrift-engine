// tests the counts the linear-time tests rely on, a search counts the bytes it read up to where it stopped, and nothing is counted outside Count

package workcount

import (
	"strings"
	"testing"
)

// check that a search counts the bytes up to the end of its match, or all of its input when it finds none, and that Add counts what its given
func TestCountsBytesRead(t *testing.T) {
	re := MustCompile(`shop`)
	for _, c := range []struct {
		name string
		f    func()
		want int64
	}{
		{"a match", func() { re.MatchString("acme-shop-db") }, 9},
		{"no match", func() { re.MatchString("acme-cart-db") }, 12},
		{"the first match's place", func() { re.FindStringIndex("shop shop") }, 4},
		{"every match", func() { re.FindAllStringIndex("shop shop x", -1) }, 11},
		{"two of many", func() { re.FindAllStringIndex("shop shop shop x", 2) }, 9},
		{"a replacement reads all", func() { re.ReplaceAllString("a shop b", "x") }, 8},
		{"a split reads all", func() { re.Split("a shop b", -1) }, 8},
		{"Add", func() { Add(5); Add(2) }, 7},
	} {
		if got := Count(c.f); got != c.want {
			t.Errorf("%s: counted %d, want %d", c.name, got, c.want)
		}
	}
}

// check that work done outside Count isnt counted, so the product pays nothing and one test's count never holds another's work
func TestCountsOnlyInside(t *testing.T) {
	re := MustCompile(`shop`)
	re.MatchString(strings.Repeat("x", 1000))
	Add(1000)
	if got := Count(func() {}); got != 0 {
		t.Errorf("counted %d for no work, the work before Count leaked in", got)
	}
	Count(func() { Add(3) })
	Add(1000)
	if got := Count(func() { Add(1) }); got != 1 {
		t.Errorf("counted %d, want 1", got)
	}
}

// check that searching on from each match counts work linear in the input, and searching again from every byte counts work growing with its square
func TestCountTellsLinearFromQuadratic(t *testing.T) {
	re := MustCompile(`ab`)
	onward := func(s string) func() {
		return func() {
			for off := 0; off < len(s); {
				ix := re.FindStringIndex(s[off:])
				if ix == nil {
					return
				}
				off += ix[1]
			}
		}
	}
	everyByte := func(s string) func() {
		return func() {
			for i := range len(s) {
				re.MatchString(s[i:] + "x")
			}
		}
	}
	small, large := strings.Repeat("xab", 1000), strings.Repeat("xab", 8000)
	if r := float64(Count(onward(large))) / float64(Count(onward(small))); r > 8.1 {
		t.Errorf("searching on from each match grew %.1f times at 8 times the input, want 8", r)
	}
	if r := float64(Count(everyByte(strings.Repeat("x", 8000)))) / float64(Count(everyByte(strings.Repeat("x", 1000)))); r < 60 {
		t.Errorf("searching again from every byte grew %.1f times at 8 times the input, want about 64", r)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

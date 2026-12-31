// Package workcount counts the work a scan does, the bytes it hands to its patterns and the steps of its own loops, for the tests that bound how work grows
// a count is the same on a busy machine and an idle one, so a test bounding it never fails for the load beside it, the way a bound on time does
// counting is off unless a test turns it on, invoking Count, so the product pays one atomic load per pattern call
package workcount

import (
	"regexp"
	"sync"
	"sync/atomic"
)

var (
	// on tells if a test is counting, total is what was counted since it started
	on    atomic.Bool
	total atomic.Int64
	// counting keeps two counts from running at once, each would count the other's work
	counting sync.Mutex
)

// Add counts n steps of work, a scan calls it with the bytes or steps a loop of its own goes over, it does nothing unless a test is counting
func Add(n int) {
	if on.Load() {
		total.Add(int64(n))
	}
}

// Count runs f and gives back the work it did, the bytes handed to every pattern made by MustCompile plus every Add
// work f hands to other goroutines is counted too, so the test calling it must not run in parallel with one doing other work
func Count(f func()) int64 {
	counting.Lock()
	defer counting.Unlock()
	total.Store(0)
	on.Store(true)
	defer on.Store(false)
	f()
	return total.Load()
}

// Regexp is a compiled pattern that counts, invoking Add, the bytes each search reads, up to where it stopped
// a search stops at the end of the match it gives back, and reads to the end of its input when it finds none or is asked for every match
// so a scan searching on from each match does work linear in its input, and one that searches again from every place, the way quadratic scans go wrong, does work growing with its square
// its methods are the ones the scans use, while a test counts, a search that tells only if theres a match is searched again for where the match ends
type Regexp struct{ re *regexp.Regexp }

// MustCompile compiles a pattern, as regexp.MustCompile does, panicking when it isnt valid
func MustCompile(expr string) *Regexp { return &Regexp{regexp.MustCompile(expr)} }

// Std gives back the pattern as the regexp package has it, for an API that takes one, a search through it isnt counted
func (r *Regexp) Std() *regexp.Regexp { return r.re }

// String gives back the pattern's source
func (r *Regexp) String() string { return r.re.String() }

// NumSubexp gives back how many groups the pattern has
func (r *Regexp) NumSubexp() int { return r.re.NumSubexp() }

// SubexpNames gives back the names of the pattern's groups
func (r *Regexp) SubexpNames() []string { return r.re.SubexpNames() }

// LiteralPrefix gives back the literal every match starts with, and if its the whole pattern
func (r *Regexp) LiteralPrefix() (prefix string, complete bool) { return r.re.LiteralPrefix() }

// read counts a search of s that gave back the match at ix, all of s when theres none
func read(s string, ix []int) {
	if ix == nil {
		Add(len(s))
	} else {
		Add(ix[1])
	}
}

// readAll counts a search for up to n matches of s, all of s unless it stopped at the nth, then up to where that one ends
func readAll(s string, n int, all [][]int) {
	if n < 0 || len(all) < n || len(all) == 0 {
		Add(len(s))
	} else {
		Add(all[len(all)-1][1])
	}
}

// searched counts a search of s that gives back no place, by searching again for where it stops, only while a test counts
func (r *Regexp) searched(s string) {
	if on.Load() {
		read(s, r.re.FindStringIndex(s))
	}
}

// MatchString tells if s holds a match
func (r *Regexp) MatchString(s string) bool { r.searched(s); return r.re.MatchString(s) }

// Match tells if b holds a match
func (r *Regexp) Match(b []byte) bool {
	if on.Load() {
		read(string(b), r.re.FindIndex(b))
	}
	return r.re.Match(b)
}

// FindString gives back the first match in s
func (r *Regexp) FindString(s string) string { r.searched(s); return r.re.FindString(s) }

// FindStringIndex gives back where the first match in s is
func (r *Regexp) FindStringIndex(s string) []int {
	ix := r.re.FindStringIndex(s)
	read(s, ix)
	return ix
}

// FindStringSubmatch gives back the first match in s and its groups
func (r *Regexp) FindStringSubmatch(s string) []string {
	r.searched(s)
	return r.re.FindStringSubmatch(s)
}

// FindStringSubmatchIndex gives back where the first match in s and its groups are
func (r *Regexp) FindStringSubmatchIndex(s string) []int {
	ix := r.re.FindStringSubmatchIndex(s)
	read(s, ix)
	return ix
}

// FindAllString gives back up to n matches in s, every one for n < 0
func (r *Regexp) FindAllString(s string, n int) []string {
	if on.Load() {
		readAll(s, n, r.re.FindAllStringIndex(s, n))
	}
	return r.re.FindAllString(s, n)
}

// FindAllStringIndex gives back where up to n matches in s are
func (r *Regexp) FindAllStringIndex(s string, n int) [][]int {
	all := r.re.FindAllStringIndex(s, n)
	readAll(s, n, all)
	return all
}

// FindAllStringSubmatch gives back up to n matches in s with their groups
func (r *Regexp) FindAllStringSubmatch(s string, n int) [][]string {
	if on.Load() {
		readAll(s, n, r.re.FindAllStringIndex(s, n))
	}
	return r.re.FindAllStringSubmatch(s, n)
}

// FindAllStringSubmatchIndex gives back where up to n matches in s and their groups are
func (r *Regexp) FindAllStringSubmatchIndex(s string, n int) [][]int {
	all := r.re.FindAllStringSubmatchIndex(s, n)
	readAll(s, n, all)
	return all
}

// ReplaceAllString replaces every match in src with repl, expanding $ in it, reading all of src
func (r *Regexp) ReplaceAllString(src, repl string) string {
	Add(len(src))
	return r.re.ReplaceAllString(src, repl)
}

// ReplaceAllLiteralString replaces every match in src with repl as it is, reading all of src
func (r *Regexp) ReplaceAllLiteralString(src, repl string) string {
	Add(len(src))
	return r.re.ReplaceAllLiteralString(src, repl)
}

// ReplaceAllStringFunc replaces every match in src with what repl gives back for it, reading all of src
func (r *Regexp) ReplaceAllStringFunc(src string, repl func(string) string) string {
	Add(len(src))
	return r.re.ReplaceAllStringFunc(src, repl)
}

// ReplaceAll replaces every match in src with repl, expanding $ in it, reading all of src
func (r *Regexp) ReplaceAll(src, repl []byte) []byte {
	Add(len(src))
	return r.re.ReplaceAll(src, repl)
}

// Split splits s around the matches, into up to n parts, reading all of s
func (r *Regexp) Split(s string, n int) []string { Add(len(s)); return r.re.Split(s, n) }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// keeps what a run of the corpus found, compares two runs, and writes the counts by class

package secretbar

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
)

// Paths are the outputs every case is measured on, in the order reports list them
var Paths = []string{"export", "snapshot", "errtext", "agent"}

// Results are what one run of the corpus found, the cases it measured and, for each path, the secrets it missed and the kept values it redacted
type Results struct {
	// Cases are the ids of every case, sorted
	Cases []string `json:"cases"`
	// Paths holds each path's misses and false positives
	Paths map[string]*Path `json:"paths"`
}

// Path is what one path missed and flagged, each list sorted
type Path struct {
	// Missed are the secrets the path kept somewhere in its output
	Missed []string `json:"missed"`
	// Flagged are the values that arent secrets the path redacted
	Flagged []string `json:"flagged"`
}

// NewResults gives back empty results for the cases
func NewResults(cases []Case) *Results {
	r := &Results{Paths: map[string]*Path{}}
	for _, c := range cases {
		r.Cases = append(r.Cases, c.ID)
	}
	slices.Sort(r.Cases)
	for _, p := range Paths {
		r.Paths[p] = &Path{Missed: []string{}, Flagged: []string{}}
	}
	return r
}

// Sort sorts every list, so a file written from them diffs cleanly
func (r *Results) Sort() {
	for _, p := range r.Paths {
		slices.Sort(p.Missed)
		p.Missed = slices.Compact(p.Missed)
		slices.Sort(p.Flagged)
		p.Flagged = slices.Compact(p.Flagged)
	}
}

// Read reads results from a file
func Read(path string) (*Results, error) {
	b, err := os.ReadFile(path) // #nosec G304 -- a results file the caller names
	if err != nil {
		return nil, err
	}
	var r Results
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &r, nil
}

// Write writes results to a file
func (r *Results) Write(path string) error {
	r.Sort()
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

// Change is how head differs from base
type Change struct {
	// Worse are the misses and false positives head has on a case base had and got right, path and id each, these fail a pull request
	Worse []string
	// Better are the misses and false positives base had that head doesnt
	Better []string
	// Added and Removed are the cases one has and the other doesnt
	Added, Removed []string
}

// Compare tells how head differs from base, a case only head has is added, never worse
func Compare(base, head *Results) Change {
	var ch Change
	inBase := map[string]bool{}
	for _, id := range base.Cases {
		inBase[id] = true
	}
	inHead := map[string]bool{}
	for _, id := range head.Cases {
		inHead[id] = true
		if !inBase[id] {
			ch.Added = append(ch.Added, id)
		}
	}
	for _, id := range base.Cases {
		if !inHead[id] {
			ch.Removed = append(ch.Removed, id)
		}
	}
	for _, name := range Paths {
		b, h := base.Paths[name], head.Paths[name]
		if b == nil {
			b = &Path{}
		}
		if h == nil {
			h = &Path{}
		}
		for _, l := range []struct {
			what       string
			base, head []string
		}{{"misses", b.Missed, h.Missed}, {"flags", b.Flagged, h.Flagged}} {
			for _, id := range l.head {
				if inBase[id] && !slices.Contains(l.base, id) {
					ch.Worse = append(ch.Worse, name+" "+l.what+" "+id)
				}
			}
			for _, id := range l.base {
				if inHead[id] && !slices.Contains(l.head, id) {
					ch.Better = append(ch.Better, name+" no longer "+l.what+" "+id)
				}
			}
		}
	}
	return ch
}

// Table gives a markdown table of the misses and false positives on each path by where the case sits, out of the cases there
func (r *Results) Table(cases []Case) string {
	var b strings.Builder
	b.WriteString("| Where | Secrets | Missed (export / snapshot / errtext / agent) | Not secrets | False positives (export / snapshot / errtext / agent) |\n|---|---|---|---|---|\n")
	count := func(ids []string, where string, secret bool) int {
		n := 0
		for _, c := range cases {
			if c.Where == where && c.Secret == secret && slices.Contains(ids, c.ID) {
				n++
			}
		}
		return n
	}
	totals := [2]int{}
	sums := [2][4]int{}
	for _, w := range Wheres {
		ns, nk := 0, 0
		for _, c := range cases {
			if c.Where == w {
				if c.Secret {
					ns++
				} else {
					nk++
				}
			}
		}
		totals[0] += ns
		totals[1] += nk
		var miss, flag []string
		for i, p := range Paths {
			// error text sits on no object, so only the error path measures it
			if w == "errtext" && p != "errtext" {
				miss, flag = append(miss, "-"), append(flag, "-")
				continue
			}
			m, f := count(r.Paths[p].Missed, w, true), count(r.Paths[p].Flagged, w, false)
			sums[0][i] += m
			sums[1][i] += f
			miss = append(miss, fmt.Sprint(m))
			flag = append(flag, fmt.Sprint(f))
		}
		fmt.Fprintf(&b, "| %s | %d | %s | %d | %s |\n", w, ns, strings.Join(miss, " / "), nk, strings.Join(flag, " / "))
	}
	join := func(a [4]int) string { return fmt.Sprintf("%d / %d / %d / %d", a[0], a[1], a[2], a[3]) }
	fmt.Fprintf(&b, "| **all** | %d | %s | %d | %s |\n", totals[0], join(sums[0]), totals[1], join(sums[1]))
	return b.String()
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

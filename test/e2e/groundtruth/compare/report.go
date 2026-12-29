// writes results.tsv and the run's summary, and says what a run covered, where a skipped case covers nothing

package compare

import (
	"bufio"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
)

// TSVHeader is results.tsv's first line
const TSVHeader = "case\trun\tstatus\tsource\ttarget\tversions\tevidence\tdetail"

// WriteTSV takes a writer and results and writes results.tsv, one line per case and target
func WriteTSV(w io.Writer, rs []Result) error {
	if _, err := fmt.Fprintln(w, TSVHeader); err != nil {
		return err
	}
	for _, r := range rs {
		cols := []string{r.Case, orDash(r.Run), r.Status, flat(r.Source), flat(r.Target), flat(r.Versions), strings.Join(r.Evidence, " ; "), orDash(r.Detail)}
		for i := range cols {
			cols[i] = clean(cols[i])
		}
		if _, err := fmt.Fprintln(w, strings.Join(cols, "\t")); err != nil {
			return err
		}
	}
	return nil
}

// ReadTSV takes results.tsv and gives back the case, run, status and detail of each line, what the report and the release gate need
func ReadTSV(r io.Reader) ([]Result, error) {
	var out []Result
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 1<<20), 1<<24)
	first := true
	for s.Scan() {
		line := s.Text()
		if first {
			first = false
			if line != TSVHeader {
				return nil, fmt.Errorf("results.tsv starts %q, not its header", line)
			}
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 8 {
			return nil, fmt.Errorf("results.tsv line %q has %d columns, not 8", line, len(cols))
		}
		run := cols[1]
		if run == "-" {
			run = ""
		}
		out = append(out, Result{Case: cols[0], Run: run, Status: cols[2], Detail: cols[7]})
	}
	return out, s.Err()
}

// Summary is what a run passed, failed, declared and skipped
type Summary struct {
	Pass, Fail, DeclaredLoss, Skipped int
}

// Summarize takes results and counts them
func Summarize(rs []Result) Summary {
	var s Summary
	for _, r := range rs {
		switch r.Status {
		case StatusPass:
			s.Pass++
		case StatusFail:
			s.Fail++
		case StatusDeclaredLoss:
			s.DeclaredLoss++
		case StatusSkipped:
			s.Skipped++
		}
	}
	return s
}

// String writes the summary in one line
func (s Summary) String() string {
	return fmt.Sprintf("%d passed, %d declared losses, %d failed, %d skipped", s.Pass, s.DeclaredLoss, s.Fail, s.Skipped)
}

// Covered takes the cases and a run's results and gives back what the run proved, a case covers its families only when every result of it passed or was a declared loss
// a skipped case covers nothing, so a capability that was off never counts as proven
func Covered(cases []*Case, rs []Result) []string {
	byCase := map[string][]Result{}
	for _, r := range rs {
		byCase[r.Case] = append(byCase[r.Case], r)
	}
	var out []string
	for _, c := range cases {
		got := byCase[c.ID]
		if len(got) == 0 {
			continue
		}
		ok := true
		for _, r := range got {
			if r.Status != StatusPass && r.Status != StatusDeclaredLoss {
				ok = false
			}
		}
		if ok {
			out = append(out, c.Covers...)
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// ReleaseCheck takes the selected cases and a run's results and says why the run cant gate a release, nil when it can
// every selected case must have run, and every result passed or been a declared loss, a skip fails here as at preflight
func ReleaseCheck(cases []*Case, rs []Result) error {
	seen := map[string]bool{}
	var bad []string
	for _, r := range rs {
		seen[r.Case] = true
		if r.Status != StatusPass && r.Status != StatusDeclaredLoss {
			bad = append(bad, fmt.Sprintf("%s %s %s: %s", r.Case, orDash(r.Run), r.Status, r.Detail))
		}
	}
	for _, c := range cases {
		if !seen[c.ID] {
			bad = append(bad, c.ID+" has no result")
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("the run cant gate a release:\n  %s", strings.Join(bad, "\n  "))
	}
	return nil
}

// clean takes a column and makes it one TSV field, tabs and line breaks as spaces
func clean(s string) string {
	return strings.NewReplacer("\t", " ", "\n", " ", "\r", " ").Replace(s)
}

// orDash gives back the value, or - for an empty one
func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

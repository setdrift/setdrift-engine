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
	n := 0
	for s.Scan() {
		n++
		line := s.Text()
		if first {
			first = false
			if line != TSVHeader {
				return nil, Faultf("results.tsv doesnt start with its header")
			}
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 8 {
			return nil, Faultf("results.tsv line %d has %d columns, not 8", n, len(cols))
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

// RunKeys takes a case and gives back the key of every result it must have, one per expanded run, or the source alone for a source-only case
func RunKeys(c *Case) []string {
	rs := Expand(c, "keys")
	if len(rs) == 0 {
		return []string{""}
	}
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.Key())
	}
	return out
}

// Covered takes the selected cases and a run's results and gives back the ids the run covered
// a case covers its ids only when every one of its run keys has a result and every result passed or was a declared loss, a skip or a missing run covers nothing
func Covered(cases []*Case, rs []Result) []string {
	var out []string
	for _, c := range cases {
		if len(missing(c, rs)) == 0 {
			out = append(out, c.Covers...)
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// missing takes a case and the results and says what keeps the case from covering, a run key with no result or a result that didnt pass
func missing(c *Case, rs []Result) []string {
	got := map[string]bool{}
	var bad []string
	// an Automatic run skipped for a stated reason, see Siblings and AutomaticSkip, is listed, never counted against the case, it adds to what the run proves
	// one that ran and failed counts like any other run
	automatic := map[string]bool{}
	for _, s := range Siblings(c, "keys") {
		automatic[s.Key()] = true
	}
	for _, r := range rs {
		if r.Case != c.ID {
			continue
		}
		got[r.Run] = true
		if automatic[r.Run] && r.Status == StatusSkipped {
			continue
		}
		if r.Status != StatusPass && r.Status != StatusDeclaredLoss {
			bad = append(bad, fmt.Sprintf("%s %s %s: %s", r.Case, orDash(r.Run), r.Status, r.Detail))
		}
	}
	for _, k := range RunKeys(c) {
		if !got[k] {
			bad = append(bad, fmt.Sprintf("%s %s has no result", c.ID, orDash(k)))
		}
	}
	return bad
}

// ReleaseCheck takes the selected cases and a run's results and says why the run cant gate a release, nil when it can
// every run key of every selected case must have a result, and every result passed or been a declared loss, a skip fails here as at preflight
func ReleaseCheck(cases []*Case, rs []Result) error {
	var bad []string
	for _, c := range cases {
		bad = append(bad, missing(c, rs)...)
	}
	if len(bad) > 0 {
		return Faultf("the run cant gate a release:\n  %s", strings.Join(bad, "\n  "))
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

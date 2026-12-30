// judges one run, the source fact against the case's hand-written answer, then the target fact by the case's meaning

package compare

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// the statuses a result can have
const (
	StatusPass         = "pass"
	StatusFail         = "fail"
	StatusDeclaredLoss = "declared-loss"
	StatusSkipped      = "skipped"
)

// Result is one line of results.tsv, one case and target, with both facts and the evidence
type Result struct {
	// Case and Run name what was judged, Run is empty for a source-only case
	Case string
	Run  string
	// Status is pass, fail, declared-loss or skipped
	Status string
	// Source and Target are the normalized facts
	Source map[string]string
	Target map[string]string
	// Versions are the clusters' and controllers' versions the facts were read at
	Versions map[string]string
	// Evidence is the case's evidence
	Evidence []string
	// Detail says why, for a fail or a skip
	Detail string
}

// JudgeSource takes a case and its source fact and says whether the source cloud built what the case expects
// a mismatch here means our model of the cloud is wrong, the bug class #506 found, and nothing is translated on it
func JudgeSource(c *Case, src Fact) (map[string]string, error) {
	got, err := Normalize(src)
	if err != nil {
		return nil, Within(err, "source")
	}
	if d := differ(c, c.Expect.Source, got); d != "" {
		return got, Faultf("our model of the cloud is wrong, the source %s built %s", NameOf(src.Cloud), d)
	}
	return got, nil
}

// Judge takes a case, a run, the source fact, the target fact and the translation's README, and gives back the result
// on the declared-loss path the case's loss is the answer, and the README is only checked to say it
func Judge(c *Case, r Run, src, tgt Fact, readme string) Result {
	res := Result{Case: c.ID, Run: r.Key(), Evidence: c.Expect.Evidence, Versions: map[string]string{}}
	maps.Copy(res.Versions, prefixed("source.", src.Versions))
	maps.Copy(res.Versions, prefixed("target.", tgt.Versions))
	s, err := JudgeSource(c, src)
	res.Source = s
	if err != nil {
		return fail(res, Why("judging the source", err))
	}
	t, err := Normalize(tgt)
	res.Target = t
	if err != nil {
		return fail(res, "target: "+Why("reading the target fact", err))
	}
	// checking if the run answers a decision, if so each option must build what the case says that option builds
	if r.Choice != "" {
		want := c.Expect.Options[r.Choice]
		if d := differ(c, want, t); d != "" {
			return fail(res, fmt.Sprintf("choosing %s for %s built %s", r.Choice, r.Feature, d))
		}
		res.Status = StatusPass
		return res
	}
	switch c.Meaning {
	case MeaningSame:
		if d := differ(c, pick(s, c.CompareFields()), t); d != "" {
			return fail(res, "a silent difference, the target built "+d)
		}
		res.Status = StatusPass
	case MeaningExpected:
		if d := differ(c, c.Expect.Target, t); d != "" {
			return fail(res, "the target built "+d)
		}
		res.Status = StatusPass
	case MeaningDeclaredLoss:
		return judgeLoss(c, res, s, t, readme)
	default:
		return fail(res, "meaning "+c.Meaning+" has no target to judge")
	}
	return res
}

// judgeLoss takes a declared-loss case and its facts and passes it only when the target shows exactly the declared loss and the README says it
func judgeLoss(c *Case, res Result, s, t map[string]string, readme string) Result {
	f := c.Loss.Field
	// checking if the declared field really differs, a loss that the target doesnt show is a wrong declaration
	if s[f] == t[f] {
		return fail(res, fmt.Sprintf("the loss of %s is declared but the target kept %s=%s", f, f, shown(c, t[f])))
	}
	// checking the target built what the case says it builds instead, a different value is a different difference
	if t[f] != c.Loss.Target {
		return fail(res, fmt.Sprintf("the target built %s=%s where the declared loss says %s", f, shown(c, t[f]), shown(c, c.Loss.Target)))
	}
	var others []string
	for _, k := range c.CompareFields() {
		if k != f {
			others = append(others, k)
		}
	}
	if d := differ(c, pick(s, others), t); d != "" {
		return fail(res, "a difference beyond the declared loss, the target built "+d)
	}
	if !strings.Contains(readme, c.Loss.Readme) {
		return fail(res, fmt.Sprintf("the target lost %s but the README doesnt say %q", f, c.Loss.Readme))
	}
	res.Status = StatusDeclaredLoss
	return res
}

// Skip takes a case, the run (empty for the source) and why, and gives back a skipped result, which covers nothing
func Skip(c *Case, run, why string) Result {
	return Result{Case: c.ID, Run: run, Status: StatusSkipped, Evidence: c.Expect.Evidence, Detail: why}
}

// SourceOnly takes a source-only case, its source fact and the export's file contents, and judges the source and the export against it
func SourceOnly(c *Case, src Fact, export string) Result {
	res := Result{Case: c.ID, Evidence: c.Expect.Evidence, Versions: prefixed("source.", src.Versions)}
	s, err := JudgeSource(c, src)
	res.Source = s
	if err != nil {
		return fail(res, Why("judging the source", err))
	}
	if c.Export != nil {
		for _, k := range c.Export.Contains {
			// checking the export holds the value the cloud gave, so setdrift reads the source as the cloud says it is
			if s[k] == "" || !strings.Contains(strings.ToLower(export), strings.ToLower(s[k])) {
				return fail(res, fmt.Sprintf("the export's %s doesnt hold %s=%s", c.Export.File, k, s[k]))
			}
		}
	}
	res.Status = StatusPass
	return res
}

// fail takes a result and why, and gives it back failed
func fail(r Result, why string) Result {
	r.Status = StatusFail
	r.Detail = why
	return r
}

// differ takes the wanted fields and a fact and says which differ, empty when every wanted field matches
func differ(c *Case, want, got map[string]string) string {
	keys := slices.Sorted(maps.Keys(want))
	var out []string
	for _, k := range keys {
		if got[k] != want[k] {
			out = append(out, fmt.Sprintf("%s=%s where %s was expected", k, shown(c, orNone(got[k])), shown(c, want[k])))
		}
	}
	return strings.Join(out, ", ")
}

// suiteWords are the values the normalizers write themselves, so a detail can print them as they are
var suiteWords = []string{"nothing", "absent", "aks", "eks", "gke", "aws-load-balancer-controller", "classic", "cloud-provider-azure", "false", "true", "ingress-gce", "none", "standard", "untagged", "public", "private", "internal", "external", "present", "stuck"}

// shortNumber is a count or a number of seconds, which can hold no name or value of a cluster
var shortNumber = regexp.MustCompile(`^[0-9]{1,9}$`)

// shown takes a case and a fact's value and gives it back when its the suite's own word, a short number,
// a meaning or value of Rows or a value the case expects, and otherwise only a short hash of it, like "a value hashed 1a2b3c4d"
// a fact's values come from a cloud's or kubectl's answer, like an image tag or an IngressClass's controller, so one the suite didnt write is never printed
// the hash still tells two values apart, and the fact file in the run folder holds the value itself
func shown(c *Case, v string) string {
	if shortNumber.MatchString(v) || slices.Contains(suiteWords, v) {
		return v
	}
	for _, r := range Rows {
		if v == r.Meaning || v == r.Raw {
			return v
		}
	}
	if c != nil {
		expected := []map[string]string{c.Expect.Source, c.Expect.Target}
		for _, m := range c.Expect.Options {
			expected = append(expected, m)
		}
		for _, m := range expected {
			for _, w := range m {
				if v == w {
					return v
				}
			}
		}
		if c.Loss != nil && v == c.Loss.Target {
			return v
		}
	}
	h := sha256.Sum256([]byte(v))
	return "a value hashed " + hex.EncodeToString(h[:4])
}

// pick takes a fact and fields and gives back only those fields
func pick(m map[string]string, fields []string) map[string]string {
	out := map[string]string{}
	for _, f := range fields {
		out[f] = m[f]
	}
	return out
}

// prefixed takes a map and a prefix and gives back the map with every key prefixed
func prefixed(p string, m map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[p+k] = v
	}
	return out
}

// orNone gives back the value, or none for an empty one
func orNone(s string) string {
	if s == "" {
		return "nothing"
	}
	return s
}

// flat takes a fact and writes it k=v,k=v in key order, for results.tsv
func flat(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		out = append(out, k+"="+m[k])
	}
	if len(out) == 0 {
		return "-"
	}
	return strings.Join(out, ",")
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// checks that every rule family and inventory id has a case, a dated waiver or a line in pending.yaml, with no cloud
// completeness_test.go lists the families from setdrift's code and yaml and hands them here

package compare

import (
	"fmt"
	"os"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"sigs.k8s.io/yaml"
)

// WaiverMaxAge is how old a waiver's docs read may be before the gate makes someone read them again
const WaiverMaxAge = 90 * 24 * time.Hour

// Waiver is one entry of waivers.yaml, families that cant be observed live and the evidence that covers them
type Waiver struct {
	Covers   []string `json:"covers"`
	Why      string   `json:"why"`
	Evidence []string `json:"evidence"`
}

// PendingEntry is one entry of pending.yaml, a family or inventory id not built yet and its phase
type PendingEntry struct {
	// Name is the family or inventory id
	Name  string `json:"name"`
	Phase string `json:"phase"`
	// Approved is the release the owner let it stay pending for, which strict mode needs
	Approved string `json:"approved,omitempty"`
}

// CatalogCheck is one check of catalog/checks.yaml, whose covers may be groups since it runs every row of its table
type CatalogCheck struct {
	ID     string   `json:"id"`
	Covers []string `json:"covers"`
}

// GateInput is everything the gate reads
type GateInput struct {
	// Families are every rule family, from the code and yaml
	Families []string
	// IDs are the inventory ids
	IDs     []string
	Cases   []*Case
	Catalog []CatalogCheck
	Waivers []Waiver
	Pending []PendingEntry
	// Read are the families each case's translation reads, by case id, from reads.yaml
	Read map[string][]string
	// Now is today, for the waivers' age
	Now time.Time
	// Strict is the release mode, where pending must be empty or each entry approved for Release
	Strict  bool
	Release string
}

// Gate takes what the gate reads and gives back every reason it fails, none when it passes
func Gate(in GateInput) []string {
	var out []string
	known := map[string]bool{}
	for _, f := range in.Families {
		known[f] = true
	}
	ids := map[string]bool{}
	for _, id := range in.IDs {
		known[id] = true
		ids[id] = true
	}
	covered := map[string]string{}
	// expand takes a cover and gives back what it names, a group by glob, failing when it names nothing that exists
	expand := func(by, cv string) []string {
		if !strings.Contains(cv, "*") {
			if !known[cv] {
				out = append(out, fmt.Sprintf("%s covers %s, which no longer exists", by, cv))
				return nil
			}
			return []string{cv}
		}
		var got []string
		for _, f := range in.Families {
			if ok, _ := path.Match(cv, f); ok {
				got = append(got, f)
			}
		}
		if len(got) == 0 {
			out = append(out, fmt.Sprintf("%s covers group %s, which matches no family", by, cv))
		}
		return got
	}
	for _, c := range in.Cases {
		// an unscheduled case proves nothing yet, so what it covers stays pending until it runs
		if c.Unscheduled != "" {
			continue
		}
		for _, cv := range c.Covers {
			got := expand("case "+c.ID, cv)
			// checking a group cover against the members the case runs, a group counts only when the case runs every member
			if strings.Contains(cv, "*") {
				want := slices.Clone(got)
				have := slices.Clone(c.Members)
				sort.Strings(want)
				sort.Strings(have)
				if !slices.Equal(want, have) {
					out = append(out, fmt.Sprintf("case %s covers group %s but runs %v, not its members %v", c.ID, cv, have, want))
					continue
				}
			}
			for _, g := range got {
				// a cover counts only for a family the case's own run reads or writes, see exercises
				if !ids[g] {
					if why := exercises(c, g, in.Read[c.ID]); why != "" {
						out = append(out, fmt.Sprintf("case %s covers %s, %s", c.ID, g, why))
						continue
					}
				}
				covered[g] = "case " + c.ID
			}
		}
	}
	for _, k := range in.Catalog {
		for _, cv := range k.Covers {
			for _, g := range expand("catalog check "+k.ID, cv) {
				covered[g] = "catalog check " + k.ID
			}
		}
	}
	for i, w := range in.Waivers {
		by := fmt.Sprintf("waiver %d (%s)", i+1, strings.Join(w.Covers, ", "))
		if len(w.Evidence) == 0 {
			out = append(out, by+" has no pinned evidence")
		}
		for _, e := range w.Evidence {
			if err := CheckEvidence(e, in.Now); err != nil {
				out = append(out, by+": "+Why("checking the evidence", err))
				continue
			}
			if d := EvidenceDate(e); !d.IsZero() && in.Now.Sub(d) > WaiverMaxAge {
				out = append(out, fmt.Sprintf("%s was read %s, more than 90 days ago, read it again", by, d.Format("2006-01-02")))
			}
		}
		for _, cv := range w.Covers {
			for _, g := range expand(by, cv) {
				if prev, ok := covered[g]; ok && strings.HasPrefix(prev, "case ") {
					out = append(out, fmt.Sprintf("%s waives %s, which %s already covers", by, g, prev))
				}
				covered[g] = by
			}
		}
	}
	pending := map[string]bool{}
	for _, p := range in.Pending {
		if !known[p.Name] {
			out = append(out, fmt.Sprintf("pending.yaml lists %s, which no longer exists", p.Name))
		}
		if by, ok := covered[p.Name]; ok {
			out = append(out, fmt.Sprintf("pending.yaml lists %s, which %s covers, take it out", p.Name, by))
		}
		if pending[p.Name] {
			out = append(out, fmt.Sprintf("pending.yaml lists %s twice", p.Name))
		}
		pending[p.Name] = true
		if in.Strict && p.Approved != in.Release {
			out = append(out, fmt.Sprintf("strict: %s is pending (phase %s) and not approved for %s", p.Name, p.Phase, orNone(in.Release)))
		}
	}
	for _, n := range append(slices.Clone(in.IDs), in.Families...) {
		if _, ok := covered[n]; !ok && !pending[n] {
			out = append(out, fmt.Sprintf("%s has no case and no dated waiver", n))
		}
	}
	out = append(out, gateRows(in.Cases)...)
	return out
}

// exercises takes a case, a family and the families its translation reads, and gives back why the case's own run doesnt read the family, empty when it does
// the family must be in read, which pkg/translate's TestGroundTruthReads derives from translate itself, so a default no Service of the case
// takes, or a handler of a kind its manifest lacks, never counts
// the rest is derived from the case alone, to say why, its source's cloud and the targets it translates for, the variants and also runs of a case arent run, so they add nothing
//   - a run reads its source and, when it translates, writes each target, so a family of one platform or cloud counts only when that
//     platform is the source's or a target's, a translation reads the source platform's translate table and writes the target's
//   - a translate family, a handler or a decision is used only by setdrift translate, so it never counts for a case that translates nothing
//   - a platform's markers and keys name what is that platform's on any manifest, so any translating case reads them all,
//     a source-only case only its own platform's, since it reads its source alone
func exercises(c *Case, f string, read []string) string {
	if why := couldRead(c, f); why != "" {
		return why
	}
	if !slices.Contains(read, f) {
		return "which the case's run never reads, see reads.yaml"
	}
	return ""
}

// couldRead gives back why no run of the case could read the family, empty when one could
func couldRead(c *Case, f string) string {
	src := cloudPlatforms[c.Source.Cloud]
	var targets []string
	if c.Meaning != MeaningSourceOnly && c.Translate != nil {
		for _, t := range c.Translate.Targets {
			p, _ := TargetPlatform(t)
			targets = append(targets, p)
		}
	}
	translates := len(targets) > 0
	p := familyPlatform(f)
	parts := strings.Split(f, "/")
	translateOnly := parts[0] == "handler" || parts[0] == "decision" || (p != "" && len(parts) > 1 && parts[0] == p && parts[1] == "translate")
	if translateOnly && !translates {
		return "which only setdrift translate uses, and the case translates nothing"
	}
	if p == "" {
		return ""
	}
	marker := parts[0] == "keys" || (len(parts) > 1 && parts[0] == p && parts[1] == "markers")
	if marker && translates {
		return ""
	}
	if p == src || slices.Contains(targets, p) {
		return ""
	}
	if !translates {
		return fmt.Sprintf("a family of %s, but the case is source-only on %s", p, orNone(c.Source.Cloud))
	}
	return fmt.Sprintf("a family of %s, which is neither the source %s nor a target %v", p, orNone(src), targets)
}

// cloudPlatforms is the platform of each cloud
var cloudPlatforms = map[string]string{"aws": "eks", "azure": "aks", "gcp": "gke"}

// familyPlatform takes a family and gives back the platform its path names, empty for a family of no one platform,
// like eks/..., keys/eks/... or clouds/aws/..., the last the platform of that cloud
func familyPlatform(f string) string {
	return cloudPlatforms[familyCloud(f)]
}

// platformClouds is the cloud each platform runs on
var platformClouds = map[string]string{"eks": "aws", "aks": "azure", "gke": "gcp"}

// familyCloud takes a family and gives back the cloud its path names, empty for a family of no one cloud
// like eks/..., keys/eks/... or clouds/aws/...
func familyCloud(f string) string {
	p := append(strings.Split(f, "/"), "")
	switch p[0] {
	case "clouds":
		return p[1]
	case "keys":
		return platformClouds[p[1]]
	}
	return platformClouds[p[0]]
}

// gateRows gives back a reason for each normalization row no case checks, so every mapping a target comparison uses is proven on a source first
func gateRows(cases []*Case) []string {
	var out []string
	for _, r := range Rows {
		for _, e := range r.Evidence {
			if err := CheckEvidence(e, time.Now()); err != nil {
				out = append(out, fmt.Sprintf("row %s %s %s=%s: %v", r.Probe, r.Cloud, r.Field, r.Meaning, Why("checking the evidence", err)))
			}
		}
		if len(r.Evidence) == 0 {
			out = append(out, fmt.Sprintf("row %s %s %s=%s has no evidence", r.Probe, r.Cloud, r.Field, r.Meaning))
		}
		if !rowChecked(r, cases) {
			out = append(out, fmt.Sprintf("row %s %s %s %s=%s is never checked by a source probe", r.Probe, r.Cloud, r.Raw, r.Field, r.Meaning))
		}
	}
	return out
}

// rowChecked says whether some case's source expectation checks the row, or for a generic row any expectation
func rowChecked(r Row, cases []*Case) bool {
	match := func(m map[string]string) bool {
		v, ok := m[r.Field]
		return ok && (r.Any || v == r.Meaning)
	}
	for _, c := range cases {
		// an unscheduled case checks nothing, since no run reads it
		if c.Unscheduled != "" {
			continue
		}
		// a source-only case with a target answer checks no row, the loader refuses it and the gate doesnt trust that alone
		if c.Meaning == MeaningSourceOnly && c.hasTargetFacts() {
			continue
		}
		if r.Cloud != "*" && c.Source.Cloud != r.Cloud {
			continue
		}
		if c.Probe == r.Probe && match(c.Expect.Source) {
			return true
		}
		if r.Generic && c.TargetProbeName() == r.Probe {
			for _, m := range append([]map[string]string{c.Expect.Target}, optionFacts(c)...) {
				if match(m) {
					return true
				}
			}
		}
	}
	return false
}

// ReadInventory takes inventory.yaml and gives back its ids
func ReadInventory(p string) ([]string, error) {
	var v struct {
		IDs []struct {
			ID     string `json:"id"`
			Phase  string `json:"phase"`
			Where  string `json:"where"`
			Family string `json:"family"`
		} `json:"ids"`
	}
	if err := readYAML(p, &v); err != nil {
		return nil, err
	}
	var out []string
	for _, x := range v.IDs {
		out = append(out, x.ID)
	}
	return out, nil
}

// ReadWaivers takes waivers.yaml and gives back its waivers
func ReadWaivers(p string) ([]Waiver, error) {
	var v struct {
		Waivers []Waiver `json:"waivers"`
	}
	return v.Waivers, readYAML(p, &v)
}

// ReadPending takes pending.yaml and gives back its entries
func ReadPending(p string) ([]PendingEntry, error) {
	var v struct {
		Pending []PendingEntry `json:"pending"`
	}
	return v.Pending, readYAML(p, &v)
}

// ReadReads takes reads.yaml and gives back the families each case's translation reads
func ReadReads(p string) (map[string][]string, error) {
	var v struct {
		Reads map[string][]string `json:"reads"`
	}
	return v.Reads, readYAML(p, &v)
}

// ReadCatalogChecks takes catalog/checks.yaml and gives back its checks
func ReadCatalogChecks(p string) ([]CatalogCheck, error) {
	var v struct {
		Checks []CatalogCheck `json:"checks"`
	}
	return v.Checks, readYAML(p, &v)
}

// readYAML takes a file and reads it strictly into v
func readYAML(p string, v any) error {
	b, err := os.ReadFile(p)
	if err != nil {
		return Within(err, "reading %s", p)
	}
	if err := yaml.UnmarshalStrict(b, v); err != nil {
		return Within(err, "decoding %s", p)
	}
	return nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

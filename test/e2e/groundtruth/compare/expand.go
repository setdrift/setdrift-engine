// expands each case into its runs, one per target and decision option, and names the namespaces they run in

package compare

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Run is one translation of a case, for one target with one choice of its decision, the source is observed once for all of them
type Run struct {
	// Case is the case's id
	Case string `json:"case"`
	// Target is the platform translated for, like gke or eks/auto-mode
	Target string `json:"target"`
	// Feature is the decision answered, with {ns} filled in, empty when the case answers none
	Feature string `json:"feature,omitempty"`
	// Choice is the option chosen for Feature
	Choice string `json:"choice,omitempty"`
	// Answers are the case's answers, feature to option, with {ns} filled in, made on every run
	Answers map[string]string `json:"answers,omitempty"`
	// Needs are the target's capabilities the run needs on
	Needs []string `json:"needs,omitempty"`
	// Namespace is the run's namespace on the target, so two runs of a case on one cluster never share one
	Namespace string `json:"namespace"`
}

// Key names the run in results.tsv and the run folder
func (r Run) Key() string {
	k := r.Case + "@" + r.Target
	if r.Choice != "" {
		k += "+" + r.Choice
	}
	return k
}

// Expand takes a case and the run's id and gives back its runs, in a fixed order
func Expand(c *Case, run string) []Run {
	if c.Translate == nil {
		return nil
	}
	ns := Namespace(run, c.ID)
	var out []Run
	for _, t := range c.Translate.Targets {
		base := Run{Case: c.ID, Target: t, Needs: c.Translate.TargetNeeds[t]}
		for f, o := range c.Translate.Answers {
			if base.Answers == nil {
				base.Answers = map[string]string{}
			}
			base.Answers[strings.ReplaceAll(f, "{ns}", ns)] = o
		}
		base.Namespace = Namespace(run, c.ID+"/"+strings.ReplaceAll(t, "/", "-"))
		// checking if the case answers a decision, if so each option is a run of its own, translated again as a user does
		if len(c.Translate.Decisions) == 0 {
			out = append(out, base)
			continue
		}
		features := make([]string, 0, len(c.Translate.Decisions))
		for f := range c.Translate.Decisions {
			features = append(features, f)
		}
		sort.Strings(features)
		for _, f := range features {
			for _, o := range c.Translate.Decisions[f] {
				r := base
				r.Feature = strings.ReplaceAll(f, "{ns}", ns)
				r.Choice = o
				r.Namespace = Namespace(run, c.ID+"/"+strings.ReplaceAll(t, "/", "-")+"-"+o)
				out = append(out, r)
			}
		}
	}
	return out
}

var runPattern = regexp.MustCompile(`^[a-z0-9]{4,12}$`)

// CheckRunID says why a run id cant name namespaces and tags, nil when it can
// the sweep finds a run's cloud resources by the prefix sd-gt-<run>-, so an id that could be empty or match another run's prefix is refused
func CheckRunID(run string) error {
	if !runPattern.MatchString(run) {
		return fmt.Errorf("run id %q must be 4 to 12 lowercase letters and digits", run)
	}
	return nil
}

// Prefix gives back the prefix of every namespace of the run, which the sweep matches
func Prefix(run string) string { return "sd-gt-" + run + "-" }

// Namespace takes the run's id and a case's id and gives back the case's namespace, sd-gt-<run>-<case>
// a name longer than Kubernetes allows keeps its start and ends in a hash of the whole, so two cases never share one
func Namespace(run, id string) string {
	ns := Prefix(run) + strings.ReplaceAll(id, "/", "-")
	if len(ns) <= 63 {
		return ns
	}
	h := sha256.Sum256([]byte(ns))
	return strings.TrimRight(ns[:54], "-") + "-" + hex.EncodeToString(h[:])[:8]
}

// TargetPlatform takes a run's target and gives back the platform for --to and the variant for the target profile, empty for the platform's default
func TargetPlatform(t string) (platform, variant string) {
	platform, variant, _ = strings.Cut(t, "/")
	return platform, variant
}

// TargetCloud takes a run's target and gives back the cloud whose lane applies it
func TargetCloud(t string) string {
	p, _ := TargetPlatform(t)
	switch p {
	case "eks":
		return "aws"
	case "aks":
		return "azure"
	case "gke":
		return "gcp"
	}
	return ""
}

// TargetCluster takes a run's target and gives back which cluster of its cloud it runs on
// eks with no variant is translated for EKS's default variant, Auto Mode, so it runs on the per-run Auto Mode cluster
func TargetCluster(t string) string {
	switch t {
	case "eks", "eks/auto-mode":
		return "auto-mode"
	case "gke/autopilot":
		return "autopilot"
	}
	return "fixture"
}

// SelectCases takes the cases, a cloud (all for every one), a phase (empty for every one) and a glob of case ids, and gives back those selected
func SelectCases(cases []*Case, cloud, phase, glob string) ([]*Case, error) {
	if glob == "" {
		glob = "*"
	}
	if _, err := path.Match(glob, ""); err != nil {
		return nil, fmt.Errorf("case glob %q: %w", glob, err)
	}
	var out []*Case
	for _, c := range cases {
		// an unscheduled case isnt run, see Unscheduled
		if c.Unscheduled != "" {
			continue
		}
		if phase != "" && c.Phase != phase {
			continue
		}
		// checking the cloud against the source and each target, a case runs in every lane it touches
		if cloud != "" && cloud != "all" && !slices.Contains(c.Clouds(), cloud) {
			continue
		}
		// a glob matches the whole id or its name alone, so lb/* and aks-* both work
		full, _ := path.Match(glob, c.ID)
		name, _ := path.Match(glob, path.Base(c.ID))
		if full || name {
			out = append(out, c)
		}
	}
	return out, nil
}

// Clouds gives back every cloud the case touches, its source's first
func (c *Case) Clouds() []string {
	out := []string{c.Source.Cloud}
	if c.Translate != nil {
		for _, t := range c.Translate.Targets {
			if tc := TargetCloud(t); !slices.Contains(out, tc) {
				out = append(out, tc)
			}
		}
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

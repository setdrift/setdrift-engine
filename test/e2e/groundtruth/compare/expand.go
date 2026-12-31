// expands each case into its runs, one per target and decision option, and names the namespaces they run in

package compare

import (
	"crypto/sha256"
	"encoding/hex"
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
	// Automatic says the run is one of Siblings, a case's run again on its target cloud's Automatic cluster
	Automatic bool `json:"automatic,omitempty"`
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
		return Faultf("run id %q must be 4 to 12 lowercase letters and digits", run)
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
	case "aks/automatic":
		return "aks-automatic"
	}
	return "fixture"
}

// automaticOf takes a target on a standing fixture and gives back the Automatic target of its cloud, the per-run cluster a 6-way run adds
// eks alone is Auto Mode already, see TargetCluster, so only eks/standard has one
var automaticOf = map[string]string{"eks/standard": "eks/auto-mode", "aks": "aks/automatic", "gke": "gke/autopilot"}

// fixtureOnlyNeeds are needs only a standing fixture can have, which its Automatic sibling doesnt need
// lbc is the AWS Load Balancer Controller the EKS fixture runs, Auto Mode builds its load balancers itself
var fixtureOnlyNeeds = map[string][]string{"eks/auto-mode": {"lbc"}}

// Siblings takes a case and the run's id and gives back its Automatic runs, each run whose target is a standing fixture translated
// again for the Automatic cluster of the same cloud, with the same choice and answers, so a 6-way run judges every case on both kinds
// a case that already targets that Automatic cluster gets no sibling for it, and the meaning and expectations are the case's own,
// since what the cloud builds for the user's intent shouldnt depend on the kind of cluster
func Siblings(c *Case, run string) []Run {
	var out []Run
	for _, r := range Expand(c, run) {
		at, ok := automaticOf[r.Target]
		if !ok || slices.ContainsFunc(c.Translate.Targets, func(t string) bool { return TargetCloud(t) == TargetCloud(at) && TargetCluster(t) == TargetCluster(at) }) {
			continue
		}
		s := r
		s.Target = at
		s.Automatic = true
		s.Needs = slices.DeleteFunc(slices.Clone(r.Needs), func(n string) bool { return slices.Contains(fixtureOnlyNeeds[at], n) })
		if len(s.Needs) == 0 {
			s.Needs = nil
		}
		suffix := strings.ReplaceAll(at, "/", "-")
		if r.Choice != "" {
			suffix += "-" + r.Choice
		}
		s.Namespace = Namespace(run, c.ID+"/"+suffix)
		out = append(out, s)
	}
	return out
}

// ExpandAll gives back the case's runs and its Automatic runs, every run key a result can name
func ExpandAll(c *Case, run string) []Run {
	return append(Expand(c, run), Siblings(c, run)...)
}

// AutomaticSkip takes a case and one of its Automatic runs and says why the Automatic cluster cant host it, empty when it can
// each reason is a fact of the kind of cluster, never a guess about what it would build
func AutomaticSkip(c *Case, r Run) string {
	if c.Translate != nil && c.Translate.AutomaticSkip != "" {
		return c.Translate.AutomaticSkip
	}
	if Probes[c.TargetProbeName()].Provisions {
		return "the " + c.TargetProbeName() + " probe builds a disk only on setdrift-fixture, through its own CSI driver in its own node resource group"
	}
	for _, n := range r.Needs {
		if extraPools[n] > 0 {
			return "it needs the node pool " + n + ", and " + TargetCluster(r.Target) + " takes no node pools, it makes its own nodes"
		}
	}
	return ""
}

// SelectCases takes the cases, a cloud (all for every one), a phase (empty for every one) and a glob of case ids, and gives back those selected
func SelectCases(cases []*Case, cloud, phase, glob string) ([]*Case, error) {
	if glob == "" {
		glob = "*"
	}
	if _, err := path.Match(glob, ""); err != nil {
		return nil, Faultf("case glob %q isnt a pattern", glob)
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

// decides before any cloud call bills which cases run and which are skipped, and what the run should cost
// at a release a skip is a failure, since a skipped case covers nothing

package compare

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Capabilities are what each cloud's clusters have on, by cloud then cluster, as lib/kube.sh's caps read them
// a cluster missing from a cloud isnt up or cant be made this run, so its cases are skipped
type Capabilities map[string]map[string][]string

// ReadCapabilities takes the capabilities file and reads it
func ReadCapabilities(b []byte) (Capabilities, error) {
	var c Capabilities
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("capabilities: %w", err)
	}
	return c, nil
}

// has says whether a cloud's cluster has a capability on, a cluster that is up has the capability up
func (c Capabilities) has(cloud, cluster, capability string) bool {
	caps, ok := c[cloud][cluster]
	if !ok {
		return false
	}
	return capability == "up" || slices.Contains(caps, capability)
}

// missing gives back the needs a cloud's cluster doesnt have, up first when the cluster itself isnt
func (c Capabilities) missing(cloud, cluster string, needs []string) []string {
	if _, ok := c[cloud][cluster]; !ok {
		return []string{cloud + " " + cluster + " cluster up"}
	}
	var out []string
	for _, n := range needs {
		if !c.has(cloud, cluster, n) {
			out = append(out, n)
		}
	}
	return out
}

// PlanItem is one case's plan, the runs that go ahead and the ones skipped with why
type PlanItem struct {
	Case      string `json:"case"`
	Cloud     string `json:"cloud"`
	Cluster   string `json:"cluster"`
	Namespace string `json:"namespace"`
	Manifest  string `json:"manifest"`
	Object    string `json:"object"`
	Probe     string `json:"probe"`
	// TargetProbe is the probe run on each target, Probe unless the case names another
	TargetProbe string `json:"targetProbe"`
	// AfterExport says the source probe runs after the export, since it changes what it reads
	AfterExport bool `json:"afterExport,omitempty"`
	Deadline    int  `json:"deadlineSeconds"`
	// TargetDeadline is the target probe's deadline
	TargetDeadline int      `json:"targetDeadlineSeconds"`
	Args           []string `json:"args,omitempty"`
	// ExportFile is the glob of the export's file a source-only case checks, relative to the cluster's directory
	ExportFile string `json:"exportFile,omitempty"`
	Runs       []Run  `json:"runs,omitempty"`
	// Skipped says why the source is skipped, every run with it, empty when it runs
	Skipped string `json:"skipped,omitempty"`
	// SkippedRuns are the runs skipped with why, by run key
	SkippedRuns map[string]string `json:"skippedRuns,omitempty"`
}

// Plan takes the selected cases, the run's id and the capabilities, and gives back each case's plan
// with release true any skip is an error, since preflight fails instead of skipping at a release
func Plan(cases []*Case, run string, caps Capabilities, release bool) ([]PlanItem, error) {
	if err := CheckRunID(run); err != nil {
		return nil, err
	}
	var out []PlanItem
	var skips []string
	for _, c := range cases {
		it := PlanItem{
			Case: c.ID, Cloud: c.Source.Cloud, Cluster: c.Source.Cluster, Namespace: Namespace(run, c.ID),
			Manifest: c.Dir + "/" + c.Source.Manifest, Object: c.Source.Object, Probe: c.Probe,
			Deadline:    int(Deadlines[Probes[c.Probe].Class].Seconds()),
			TargetProbe: c.TargetProbeName(), AfterExport: Probes[c.Probe].AfterExport,
			TargetDeadline: int(Deadlines[Probes[c.TargetProbeName()].Class].Seconds()),
		}
		if c.Translate != nil {
			it.Args = c.Translate.Args
		}
		if c.Export != nil {
			it.ExportFile = c.Export.File
		}
		if m := caps.missing(c.Source.Cloud, c.Source.Cluster, c.Source.Needs); len(m) > 0 {
			it.Skipped = "needs " + strings.Join(m, ", ")
			skips = append(skips, c.ID+": "+it.Skipped)
			out = append(out, it)
			continue
		}
		for _, r := range Expand(c, run) {
			if m := caps.missing(TargetCloud(r.Target), TargetCluster(r.Target), r.Needs); len(m) > 0 {
				if it.SkippedRuns == nil {
					it.SkippedRuns = map[string]string{}
				}
				it.SkippedRuns[r.Key()] = "needs " + strings.Join(m, ", ")
				skips = append(skips, r.Key()+": needs "+strings.Join(m, ", "))
				continue
			}
			it.Runs = append(it.Runs, r)
		}
		out = append(out, it)
	}
	if release && len(skips) > 0 {
		sort.Strings(skips)
		return out, fmt.Errorf("at a release nothing is skipped, these need a capability thats off:\n  %s", strings.Join(skips, "\n  "))
	}
	return out, nil
}

// costs are list prices in us-east-2, eastus and us-central1, read 2026-12-29, what each part of a run adds
// the fixtures' control planes and setdrift-fixture's system node bill whether or not a test runs, so they arent counted
var costs = struct {
	// nodes is the fixture node group's hour, 3 m6a.large on AWS, 3 e2-standard-2 on GCP, none on Azure where the nodes stand
	nodes map[string]float64
	// lb is one Service or Ingress load balancer kept 15 minutes, with its public address
	lb map[string]float64
	// perRun is a per-run cluster for an hour, its nodes and fee
	perRun map[string]float64
}{
	nodes:  map[string]float64{"aws": 0.26, "gcp": 0.20, "azure": 0},
	lb:     map[string]float64{"aws": 0.0075, "gcp": 0.0067, "azure": 0.0067},
	perRun: map[string]float64{"auto-mode": 0.30, "autopilot": 0.25, "aks-automatic": 0.35, "aks-standard": 0.35},
}

// Estimate takes the plan and gives back the run's estimated cost in US dollars by cloud
// every load balancer a case builds on each side counts, and each per-run cluster once
func Estimate(plan []PlanItem) map[string]float64 {
	out := map[string]float64{}
	clouds := map[string]bool{}
	perRun := map[string]bool{}
	for _, it := range plan {
		if it.Skipped != "" {
			continue
		}
		clouds[it.Cloud] = true
		out[it.Cloud] += costs.lb[it.Cloud]
		if it.Cluster != "fixture" {
			perRun[it.Cloud+"/"+it.Cluster] = true
		}
		for _, r := range it.Runs {
			tc := TargetCloud(r.Target)
			clouds[tc] = true
			out[tc] += costs.lb[tc]
			if cl := TargetCluster(r.Target); cl != "fixture" {
				perRun[tc+"/"+cl] = true
			}
		}
	}
	for c := range clouds {
		out[c] += costs.nodes[c]
	}
	for k := range perRun {
		cloud, cl, _ := strings.Cut(k, "/")
		out[cloud] += costs.perRun[cl]
	}
	return out
}

// CheckCredit takes the GCP estimate and the trial's remaining credit, and refuses a run that could run the credit out
// twice the estimate must be left, since reruns after a fix come out of the same credit
func CheckCredit(estimate, credit float64) error {
	if credit < 2*estimate {
		return fmt.Errorf("the GCP trial has $%.2f left, under twice this run's estimate of $%.2f", credit, estimate)
	}
	return nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

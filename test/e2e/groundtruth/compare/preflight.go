// decides before any cloud call bills which cases run and which are skipped, and what the run should cost
// at a release a skip is a failure, since a skipped case covers nothing

package compare

import (
	"encoding/json"
	"path/filepath"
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
		return nil, Within(err, "decoding the capabilities")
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
	// Manifest is the absolute path of the source manifest, so run.sh applies it as it is, whatever folder gt or run.sh run in
	Manifest string `json:"manifest"`
	Object   string `json:"object"`
	Probe    string `json:"probe"`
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
	// GCPExtraVCPUs are what the case adds on GCP beside what already runs, 0 for most
	GCPExtraVCPUs int `json:"gcpExtraVCPUs,omitempty"`
	// GCPAutopilot says the case does Autopilot work, whose nodes Autopilot sizes, maybe past one node's worth,
	// so run.sh has it hold every vCPU free under the trial's cap, and no other GCP work runs beside it
	GCPAutopilot bool `json:"gcpAutopilot,omitempty"`
	// Skipped says why the source is skipped, every run with it, empty when it runs
	Skipped string `json:"skipped,omitempty"`
	// SkippedRuns are the runs skipped with why, by run key
	SkippedRuns map[string]string `json:"skippedRuns,omitempty"`
}

// autopilotVCPUs is the least a case's Autopilot work holds, one node's worth, it holds every free vCPU when more are free, see GCPAutopilot, and extraPools what each pool a case adds to the GCP fixture holds,
// run.sh holds both under the trial's cap of 8 running vCPUs, which the fixture's 3 e2-standard-2 nodes already take 6 of
const autopilotVCPUs = 2

var extraPools = map[string]int{"n4-pool": 2}

// gcpExtraVCPUs gives back the vCPUs a plan item adds on GCP beside what already runs, its Autopilot work, counted once, and each extra pool it needs, once
func gcpExtraVCPUs(c *Case, it PlanItem) int {
	n, _ := gcpWork(c, it)
	return n
}

// gcpWork gives back gcpExtraVCPUs and whether the plan item does Autopilot work
func gcpWork(c *Case, it PlanItem) (int, bool) {
	autopilot := false
	pools := map[string]bool{}
	need := func(needs []string) {
		for _, n := range needs {
			if extraPools[n] > 0 {
				pools[n] = true
			}
		}
	}
	if c.Source.Cloud == "gcp" {
		autopilot = c.Source.Cluster == "autopilot"
		need(c.Source.Needs)
	}
	for _, r := range it.Runs {
		if TargetCloud(r.Target) == "gcp" {
			autopilot = autopilot || TargetCluster(r.Target) == "autopilot"
			need(r.Needs)
		}
	}
	total := 0
	if autopilot {
		total = autopilotVCPUs
	}
	for p := range pools {
		total += extraPools[p]
	}
	return total, autopilot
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
		manifest, err := filepath.Abs(filepath.Join(c.Dir, c.Source.Manifest))
		if err != nil {
			return nil, Within(err, "%s: the path of its manifest", c.ID)
		}
		it := PlanItem{
			Case: c.ID, Cloud: c.Source.Cloud, Cluster: c.Source.Cluster, Namespace: Namespace(run, c.ID),
			Manifest: manifest, Object: c.Source.Object, Probe: c.Probe,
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
		// the Automatic runs go ahead only when the run has that cluster, a 6-way run, and a skip of one is listed with its reason, never fatal at a release
		for _, r := range Siblings(c, run) {
			tc, cl := TargetCloud(r.Target), TargetCluster(r.Target)
			if _, ok := caps[tc][cl]; !ok {
				continue
			}
			why := AutomaticSkip(c, r)
			if why == "" {
				if m := caps.missing(tc, cl, r.Needs); len(m) > 0 {
					why = "needs " + strings.Join(m, ", ")
				}
			}
			if why != "" {
				if it.SkippedRuns == nil {
					it.SkippedRuns = map[string]string{}
				}
				it.SkippedRuns[r.Key()] = "automatic, " + why
				continue
			}
			it.Runs = append(it.Runs, r)
		}
		it.GCPExtraVCPUs, it.GCPAutopilot = gcpWork(c, it)
		out = append(out, it)
	}
	if release && len(skips) > 0 {
		sort.Strings(skips)
		return out, Faultf("at a release nothing is skipped, these need a capability thats off:\n  %s", strings.Join(skips, "\n  "))
	}
	return out, nil
}

// costs are list prices in us-east-2, eastus and us-central1, read 2026-12-29, each by the hour
// the fixtures' control planes and setdrift-fixture's system node bill whether or not a test runs, so they arent counted
var costs = struct {
	// nodes is the fixture node group's hour, 3 m6a.large on AWS, 3 e2-standard-2 on GCP, none on Azure where the nodes stand
	nodes map[string]float64
	// lb is one Service or Ingress load balancer's hour, with its public address
	lb map[string]float64
	// perRun is a per-run cluster's hour, its nodes and fee
	perRun map[string]float64
}{
	nodes:  map[string]float64{"aws": 0.26, "gcp": 0.20, "azure": 0},
	lb:     map[string]float64{"aws": 0.03, "gcp": 0.027, "azure": 0.027},
	perRun: map[string]float64{"auto-mode": 0.30, "autopilot": 0.25, "aks-automatic": 0.35, "aks-standard": 0.35},
}

// minutes are how long each part of a case keeps what it built, from the deadlines' typical, not worst, case
// a case's load balancers stand from its apply until its own cleanup, which deletes them before the next case starts
var minutes = struct {
	// up is a load balancer's provisioning and probe, export and translate the source's part after it
	up, export float64
	// teardown is the case's namespaces going and the cloud deleting what it built
	teardown float64
	// sweep is the run's sweep and the findings check after the last case, the nodes bill through it
	sweep float64
}{up: 6, export: 2, teardown: 5, sweep: 45}

// Estimate takes the plan and gives back the run's estimated cost in US dollars by cloud
// each load balancer counts for the minutes it stands, the lanes run side by side, so the fixtures' nodes and the per-run clusters bill for the longest lane and the sweep
func Estimate(plan []PlanItem) map[string]float64 {
	out := map[string]float64{}
	clouds := map[string]bool{}
	perRun := map[string]bool{}
	for _, it := range plan {
		if it.Skipped != "" {
			continue
		}
		clouds[it.Cloud] = true
		if it.Cluster != "fixture" {
			perRun[it.Cloud+"/"+it.Cluster] = true
		}
		// the source stands for its own provisioning, the export, every target run and the teardown
		caseMin := minutes.up + minutes.export + float64(len(it.Runs))*minutes.up + minutes.teardown
		out[it.Cloud] += costs.lb[it.Cloud] * caseMin / 60
		// a probe that has the cluster build something, like the storage-provision probe's disk, bills each call on the side it runs
		out[it.Cloud] += Probes[it.Probe].CostUSD
		for i, r := range it.Runs {
			tc := TargetCloud(r.Target)
			clouds[tc] = true
			// a target stands from its own apply, through the runs after it, to the teardown
			out[tc] += costs.lb[tc] * (float64(len(it.Runs)-i)*minutes.up + minutes.teardown) / 60
			out[tc] += Probes[it.TargetProbe].CostUSD
			if cl := TargetCluster(r.Target); cl != "fixture" {
				perRun[tc+"/"+cl] = true
			}
		}
	}
	hours := RunHours(plan)
	for c := range clouds {
		out[c] += costs.nodes[c] * hours
	}
	for k := range perRun {
		cloud, cl, _ := strings.Cut(k, "/")
		out[cloud] += costs.perRun[cl] * hours
	}
	return out
}

// LaneWorkers is how many cases a lane runs at once, run.sh's GT_LANE_WORKERS default
const LaneWorkers = 3

// RunHours takes the plan and gives back how long the run should take, its longest lane, one per source cloud, LaneWorkers cases at once, and the sweep after it
func RunHours(plan []PlanItem) float64 {
	lane := map[string]float64{}
	for _, it := range plan {
		if it.Skipped == "" {
			lane[it.Cloud] += minutes.up + minutes.export + float64(len(it.Runs))*minutes.up + minutes.teardown
		}
	}
	longest := 0.0
	for _, m := range lane {
		longest = max(longest, m)
	}
	return (longest/LaneWorkers + minutes.sweep) / 60
}

// CheckCredit takes the GCP estimate and the trial's remaining credit, and refuses a run that could run the credit out
// twice the estimate must be left, since reruns after a fix come out of the same credit
func CheckCredit(estimate, credit float64) error {
	if credit < 2*estimate {
		return Faultf("the GCP trial has $%.2f left, under twice this run's estimate of $%.2f", credit, estimate)
	}
	return nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

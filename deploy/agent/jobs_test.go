// tests no CronJob or Job of the charts can pile up, each CronJob bounds its history and every Job it or the chart makes expires

package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// the most finished Jobs of one outcome a CronJob may keep
const maxJobHistory = 3

// jobKinds are the Kubernetes workloads that leave a finished object behind
var jobKinds = regexp.MustCompile(`(?m)^kind: CronJob\s*$`)

// jobProblems takes rendered manifests and gives back what would let Jobs or Pods pile up, and the CronJobs it saw
func jobProblems(t *testing.T, rendered string) (problems, cronJobs []string) {
	t.Helper()
	for _, doc := range strings.Split(rendered, "\n---") {
		var o struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Successful  *int `json:"successfulJobsHistoryLimit"`
				Failed      *int `json:"failedJobsHistoryLimit"`
				TTL         *int `json:"ttlSecondsAfterFinished"`
				JobTemplate struct {
					Spec struct {
						TTL *int `json:"ttlSecondsAfterFinished"`
					} `json:"spec"`
				} `json:"jobTemplate"`
			} `json:"spec"`
		}
		if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
			t.Fatalf("rendered manifest: %v\n%s", err, doc)
		}
		name := o.Kind + " " + o.Metadata.Name
		switch o.Kind {
		case "CronJob":
			cronJobs = append(cronJobs, o.Metadata.Name)
			for field, v := range map[string]*int{"successfulJobsHistoryLimit": o.Spec.Successful, "failedJobsHistoryLimit": o.Spec.Failed} {
				if v == nil || *v < 0 || *v > maxJobHistory {
					problems = append(problems, name+": "+field+" isn't set from 0 to 3")
				}
			}
			if o.Spec.JobTemplate.Spec.TTL == nil {
				problems = append(problems, name+": jobTemplate.spec.ttlSecondsAfterFinished isn't set")
			}
		case "Job":
			if o.Spec.TTL == nil {
				problems = append(problems, name+": ttlSecondsAfterFinished isn't set")
			}
		}
	}
	slices.Sort(problems)
	return problems, cronJobs
}

// check every chart's CronJobs and Jobs, in each topology, and that no CronJob template is left unrendered and so unchecked
func TestChartJobsDontPileUp(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm isn't installed")
	}
	charts, err := filepath.Glob("../../charts/*")
	if err != nil || len(charts) == 0 {
		t.Fatalf("no charts: %v", err)
	}
	keys := filepath.Join(t.TempDir(), "keys.json")
	if err := os.WriteFile(keys, []byte(`{"keys":[{"kty":"RSA","kid":"acme","n":"AQAB","e":"AQAB"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, chart := range charts {
		templates, err := filepath.Glob(filepath.Join(chart, "templates", "*.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		written := 0
		for _, f := range templates {
			b, err := os.ReadFile(f) //#nosec G304 -- the repo's own chart
			if err != nil {
				t.Fatal(err)
			}
			written += len(jobKinds.FindAll(b, -1))
		}
		seen := map[string]bool{}
		for _, args := range [][]string{
			{"--set", "destination.type=ingest", "--set", "ingest.url=https://ingest.example.com"},
			{"--set", "destination.type=s3", "--set", "s3.bucket=acme"},
			{"--set", "destination.type=ingest", "--set", "ingest.url=https://ingest.example.com", "--set", "topology=split",
				"--set", "networkPolicy.apiServer.cidrs={10.0.0.1/32}", "--set-file", "gatekeeper.serviceAccountKeys=" + keys},
		} {
			base := append([]string{"template", "setdrift-agent", chart, "--namespace", "setdrift", "--set", "rbac.renderedGroupsOnly=true"}, args...)
			out, err := exec.Command("helm", base...).Output() //#nosec G204 -- the test's own arguments
			if err != nil {
				t.Fatalf("helm template %s %v: %v", chart, args, err)
			}
			problems, cronJobs := jobProblems(t, string(out))
			for _, p := range problems {
				t.Errorf("%s %v: %s", chart, args, p)
			}
			for _, c := range cronJobs {
				seen[c] = true
			}
		}
		if len(seen) < written {
			t.Errorf("%s: its templates hold %d CronJobs but only %d rendered, add the values that render the rest here", chart, written, len(seen))
		}
	}
}

// check the check refuses each way Jobs pile up
func TestJobProblemsRefuses(t *testing.T) {
	good := "kind: CronJob\nmetadata: {name: a}\nspec: {successfulJobsHistoryLimit: 1, failedJobsHistoryLimit: 1, jobTemplate: {spec: {ttlSecondsAfterFinished: 60}}}\n"
	if p, c := jobProblems(t, good); len(p) != 0 || len(c) != 1 {
		t.Fatalf("a bounded CronJob was refused: %v %v", p, c)
	}
	for _, bad := range []string{
		strings.Replace(good, "successfulJobsHistoryLimit: 1, ", "", 1),
		strings.Replace(good, "failedJobsHistoryLimit: 1, ", "", 1),
		strings.Replace(good, "successfulJobsHistoryLimit: 1", "successfulJobsHistoryLimit: 100", 1),
		strings.Replace(good, "ttlSecondsAfterFinished: 60", "", 1),
		"kind: Job\nmetadata: {name: b}\nspec: {}\n",
	} {
		if p, _ := jobProblems(t, bad); len(p) != 1 {
			t.Errorf("want one problem, got %v for\n%s", p, bad)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests every container the charts render has CPU and memory requests and limits, the static half of the kind runs' footprint check
// footprint.py fails a kind run on a container without one, about ten minutes in, and this finds the same in a second from a render

package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// container is the part of a container spec the check reads
type container struct {
	Name      string `json:"name"`
	Resources struct {
		Requests map[string]string `json:"requests"`
		Limits   map[string]string `json:"limits"`
	} `json:"resources"`
}

// podSpec is the part of a pod template the check reads
type podSpec struct {
	InitContainers []container `json:"initContainers"`
	Containers     []container `json:"containers"`
}

// limitProblems takes rendered manifests and gives back each container missing a CPU or memory request or limit, worded as footprint.py words it
func limitProblems(t *testing.T, rendered string) []string {
	t.Helper()
	var problems []string
	for _, doc := range strings.Split(rendered, "\n---") {
		var o struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				podSpec
				Template struct {
					Spec podSpec `json:"spec"`
				} `json:"template"`
				JobTemplate struct {
					Spec struct {
						Template struct {
							Spec podSpec `json:"spec"`
						} `json:"template"`
					} `json:"spec"`
				} `json:"jobTemplate"`
			} `json:"spec"`
		}
		if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
			t.Fatalf("rendered manifest: %v\n%s", err, doc)
		}
		var spec podSpec
		switch o.Kind {
		case "Pod":
			spec = o.Spec.podSpec
		case "Deployment", "StatefulSet", "DaemonSet", "ReplicaSet", "Job":
			spec = o.Spec.Template.Spec
		case "CronJob":
			spec = o.Spec.JobTemplate.Spec.Template.Spec
		default:
			continue
		}
		for _, c := range slices.Concat(spec.InitContainers, spec.Containers) {
			for _, want := range []struct {
				kind string
				set  map[string]string
			}{{"request", c.Resources.Requests}, {"limit", c.Resources.Limits}} {
				for _, res := range []string{"cpu", "memory"} {
					if want.set[res] == "" {
						problems = append(problems, o.Kind+" "+o.Metadata.Name+" container "+c.Name+" has no "+res+" "+want.kind)
					}
				}
			}
		}
	}
	slices.Sort(problems)
	return problems
}

// check every chart, in each topology the kind runs and the tests install, gives each container its requests and limits
func TestChartContainersHaveLimits(t *testing.T) {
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
		for _, args := range [][]string{
			// footprint-kind.sh's install
			{"--set", "destination.type=dir", "--set", "capture.settle=10s", "--set", "capture.interval=1m"},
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
			for _, p := range limitProblems(t, string(out)) {
				t.Errorf("%s %v: %s", chart, args, p)
			}
		}
	}
}

// check the check refuses a missing request or limit in each workload kind, and passes a container that has all four
func TestLimitProblemsRefuses(t *testing.T) {
	full := "{name: c, resources: {requests: {cpu: 10m, memory: 32Mi}, limits: {cpu: 100m, memory: 64Mi}}}"
	noCPULimit := "{name: c, resources: {requests: {cpu: 10m, memory: 32Mi}, limits: {memory: 64Mi}}}"
	wrap := map[string]string{
		"Deployment": "kind: Deployment\nmetadata: {name: a}\nspec: {template: {spec: {containers: [%s]}}}\n",
		"Job":        "kind: Job\nmetadata: {name: a}\nspec: {template: {spec: {initContainers: [%s], containers: [" + full + "]}}}\n",
		"CronJob":    "kind: CronJob\nmetadata: {name: a}\nspec: {jobTemplate: {spec: {template: {spec: {containers: [%s]}}}}}\n",
		"Pod":        "kind: Pod\nmetadata: {name: a}\nspec: {containers: [%s]}\n",
	}
	for kind, tmpl := range wrap {
		if p := limitProblems(t, strings.Replace(tmpl, "%s", full, 1)); len(p) != 0 {
			t.Errorf("%s with every request and limit was refused: %v", kind, p)
		}
		p := limitProblems(t, strings.Replace(tmpl, "%s", noCPULimit, 1))
		if len(p) != 1 || !strings.HasSuffix(p[0], "container c has no cpu limit") {
			t.Errorf("%s without a cpu limit: want one problem, got %v", kind, p)
		}
	}
	if p := limitProblems(t, "kind: Deployment\nmetadata: {name: a}\nspec: {template: {spec: {containers: [{name: c}]}}}\n"); len(p) != 4 {
		t.Errorf("a container with no resources: want four problems, got %v", p)
	}
	if p := limitProblems(t, "kind: ConfigMap\nmetadata: {name: a}\n"); len(p) != 0 {
		t.Errorf("a ConfigMap was read as a workload: %v", p)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// Package charttest renders the agent's chart with helm for tests, and gives back the args each Deployment's containers run with
// the agent and the gatekeeper parse those args with their own flag sets, so a flag the chart writes and the binary doesn't define fails a test, not a rollout
package charttest

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// Case is one set of chart values to render with
type Case struct {
	Name string
	// the --set and --set-file arguments, each a flag and its value
	Set []string
}

// cloud are values a cloud read would be turned on with; the chart defines none of them, so the args must come out the same as without them
var cloud = []string{"--set", "cloud.enabled=true", "--set", "cloud.cluster=acme-prod", "--set", "cloud.location=us-east-1", "--set", "cloud.project=acme-prod"}

// Cases gives back every topology and destination the chart renders, each with the cloud values off and on
// keysFile is a JWKS file for the split topology's gatekeeper
func Cases(keysFile string) []Case {
	base := []string{"--set", "rbac.renderedGroupsOnly=true"}
	ingest := []string{"--set", "destination.type=ingest", "--set", "ingest.url=https://ingest.example.com"}
	split := append(append([]string{}, ingest...), "--set", "topology=split", "--set", "networkPolicy.enabled=true",
		"--set-file", "gatekeeper.serviceAccountKeys="+keysFile, "--set", "networkPolicy.apiServer.cidrs={10.0.0.1/32}")
	var out []Case
	for _, c := range []Case{
		{"s3", []string{"--set", "destination.type=s3", "--set", "s3.bucket=acme-snapshots"}},
		{"dir", []string{"--set", "destination.type=dir"}},
		{"ingest", ingest},
		{"ingest with every optional flag", append(append([]string{}, ingest...), "--set", "configMaps=keys", "--set", "metrics.enabled=true",
			"--set", "exclude.namespaces={vault}", "--set", "exclude.kinds={Certificate.cert-manager.io}")},
		{"split", split},
	} {
		out = append(out, Case{c.Name + ", cloud off", append(append([]string{}, base...), c.Set...)},
			Case{c.Name + ", cloud on", append(append(append([]string{}, base...), c.Set...), cloud...)})
	}
	return out
}

// Args takes a case and a container name and gives back the args of each container by that name in the chart's Deployments
// without helm the test is skipped, except in CI, where helm is on the runner and a skip would hide a failure
func Args(t *testing.T, c Case, container string) [][]string {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("helm isn't installed")
		}
		t.Skip("helm isn't installed")
	}
	_, file, _, _ := runtime.Caller(0)
	chart := filepath.Join(filepath.Dir(file), "..", "..", "charts", "setdrift-agent")
	out, err := exec.Command("helm", append([]string{"template", "setdrift-agent", chart, "--namespace", "setdrift"}, c.Set...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: helm template: %s\n%s", c.Name, redact.Scrub(err), out)
	}
	var args [][]string
	// going through the rendered documents for the Deployments
	for _, doc := range bytes.Split(out, []byte("\n---")) {
		var d appsv1.Deployment
		if err := yaml.Unmarshal(doc, &d); err != nil || d.Kind != "Deployment" {
			continue
		}
		for _, ct := range append(d.Spec.Template.Spec.InitContainers, d.Spec.Template.Spec.Containers...) {
			if ct.Name == container {
				args = append(args, ct.Args)
			}
		}
	}
	return args
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

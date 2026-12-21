// tests the SARIF that verify and diff write, its required fields, its rules and levels, and the files findings point at

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/verify"
)

// checkSARIF takes SARIF as written and fails the test when a field SARIF 2.1.0 or code scanning requires is missing, then gives back the log
func checkSARIF(t *testing.T, raw string) sarifLog {
	t.Helper()
	var log sarifLog
	if err := json.Unmarshal([]byte(raw), &log); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, raw)
	}
	// checking the schema, the version and the single run
	if log.Schema != sarifSchema || log.Version != "2.1.0" || len(log.Runs) != 1 {
		t.Fatalf("schema %q, version %q, %d runs; want the 2.1.0 schema and one run", log.Schema, log.Version, len(log.Runs))
	}
	// checking if results is a list and not null, SARIF requires the array
	if !strings.Contains(raw, `"results": [`) {
		t.Errorf("results is not an array:\n%s", raw)
	}
	run := log.Runs[0]
	if d := run.Tool.Driver; d.Name != "setdrift" || d.InformationURI != "https://setdrift.io" || len(d.Rules) == 0 {
		t.Errorf("driver = %+v", d)
	}
	ids := map[string]bool{}
	// checking each rule has a unique id, a description and a level
	for _, r := range run.Tool.Driver.Rules {
		if r.ID == "" || ids[r.ID] || r.ShortDescription.Text == "" || r.DefaultConfiguration.Level == "" {
			t.Errorf("rule %+v: want a unique id, a description and a level", r)
		}
		ids[r.ID] = true
	}
	// checking each result names a known rule, a valid level, a message and a location
	for _, r := range run.Results {
		if !ids[r.RuleID] {
			t.Errorf("result rule %q is not in the rules", r.RuleID)
		}
		if r.Level != sarifError && r.Level != sarifWarning && r.Level != sarifNote {
			t.Errorf("result %s: level %q", r.RuleID, r.Level)
		}
		if r.Message.Text == "" || len(r.Locations) == 0 || r.PartialFingerprints[fingerprintKey] == "" {
			t.Errorf("result %+v: want a message, a location and a fingerprint", r)
		}
		// checking each location has a file uri or names the resource
		for _, l := range r.Locations {
			if (l.PhysicalLocation == nil || l.PhysicalLocation.ArtifactLocation.URI == "") && len(l.LogicalLocations) == 0 {
				t.Errorf("result %s: location with no file and no resource", r.RuleID)
			}
		}
	}
	return log
}

// byRule takes a log and gives back its results by rule id, the first of each
func byRule(log sarifLog) map[string]sarifResult {
	out := map[string]sarifResult{}
	for _, r := range log.Runs[0].Results {
		if _, ok := out[r.RuleID]; !ok {
			out[r.RuleID] = r
		}
	}
	return out
}

// writeFile takes a path and its content and writes it, making its directories
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// check that verify's SARIF has a result per finding with the right rule and level, pointing at the generic set's file relative to the source root
func TestVerifySARIF(t *testing.T) {
	t.Chdir(t.TempDir())
	root := filepath.Join("acme-shop", "clusters", "prod")
	cm := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: settings\n  namespace: shop\ndata:\n  mode: live\n"
	writeFile(t, filepath.Join(root, "kustomization.yaml"), "resources: []\n")
	writeFile(t, filepath.Join(root, "namespaces", "shop", "configmaps", "settings.yaml"), cm)
	writeFile(t, filepath.Join(root, "platform", "aws", "eks", "namespaces", "shop", "configmaps", "settings.yaml"), cm)
	writeFile(t, filepath.Join(root, "namespaces", "shop", "deployments", "web.yaml"), "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n  namespace: shop\n")

	d := verifyDocument{Report: verify.Report{Total: 4, Clean: 1,
		Diffs: []verify.Diff{
			{Ref: "ConfigMap shop/settings", Kind: verify.KindChanged, Fields: []verify.Field{{Path: "data.mode", Cluster: "hunter2", Export: "live"}}},
			{Ref: "apps/Deployment shop/web", Kind: verify.KindChanged, Paths: []string{"spec.replicas"}, Explanation: "set by its HorizontalPodAutoscaler"},
			{Ref: "Service shop/gone", Kind: verify.KindNotInCluster},
		},
		NotChecked:   []verify.Diff{{Ref: "Secret shop/db", Kind: verify.KindNotChecked, Refused: verify.RefusedGet}},
		AlreadyThere: []verify.Diff{{Ref: "Service shop/lb", Kind: verify.KindAlreadyThere, Paths: []string{"an AWS load balancer class"}}},
	},
		NetworkPolicy: &networkPolicyCheck{Policies: 2, Failed: true, Message: "2 NetworkPolicies the source enforced aren't enforced here"},
	}
	var b strings.Builder
	// invoking verifySARIF and writeSARIF, theyre defined in sarif.go
	if err := writeSARIF(&b, verifySARIF(d, root, root)); err != nil {
		t.Fatal(err)
	}
	log := checkSARIF(t, b.String())
	got := byRule(log)
	// going through the rule and level each finding must have
	for id, level := range map[string]string{
		"verify/changed": sarifError, "verify/not-in-cluster": sarifError, "verify/not-checked": sarifError,
		"verify/already-there": sarifNote, "verify/below-threshold": sarifError, "verify/policy-not-enforced": sarifError,
	} {
		if r, ok := got[id]; !ok || r.Level != level {
			t.Errorf("%s: %+v; want level %s", id, r, level)
		}
	}
	// checking if the explained difference is a warning
	for _, r := range log.Runs[0].Results {
		if strings.Contains(r.Message.Text, "apps/Deployment shop/web") && r.Level != sarifWarning {
			t.Errorf("explained difference: level %s, want warning", r.Level)
		}
	}
	// checking if the changed ConfigMap points at the generic set's file, relative to the source root, and names the resource
	loc := got["verify/changed"].Locations[0]
	if loc.PhysicalLocation == nil || loc.PhysicalLocation.ArtifactLocation.URI != "acme-shop/clusters/prod/namespaces/shop/configmaps/settings.yaml" ||
		loc.PhysicalLocation.ArtifactLocation.URIBaseID != "%SRCROOT%" {
		t.Errorf("changed ConfigMap location = %+v", loc.PhysicalLocation)
	}
	if len(loc.LogicalLocations) != 1 || loc.LogicalLocations[0].FullyQualifiedName != "ConfigMap/shop/settings" {
		t.Errorf("changed ConfigMap logical location = %+v", loc.LogicalLocations)
	}
	// checking if the resource with no file is named without one
	if l := got["verify/not-in-cluster"].Locations[0]; l.PhysicalLocation != nil || l.LogicalLocations[0].Name != "gone" {
		t.Errorf("not-in-cluster location = %+v", l)
	}
	// checking if the threshold finding points at the set's kustomization
	if l := got["verify/below-threshold"].Locations[0]; l.PhysicalLocation == nil || l.PhysicalLocation.ArtifactLocation.URI != "acme-shop/clusters/prod/kustomization.yaml" {
		t.Errorf("below-threshold location = %+v", l.PhysicalLocation)
	}
	// checking if a field value reached the sarif, only paths go in
	if strings.Contains(b.String(), "hunter2") {
		t.Errorf("a field value reached the SARIF:\n%s", b.String())
	}

	// checking if the platform set's file is chosen when that set was checked
	set := filepath.Join(root, "platform", "aws", "eks")
	b.Reset()
	if err := writeSARIF(&b, verifySARIF(d, root, set)); err != nil {
		t.Fatal(err)
	}
	if l := byRule(checkSARIF(t, b.String()))["verify/changed"].Locations[0]; l.PhysicalLocation == nil ||
		l.PhysicalLocation.ArtifactLocation.URI != "acme-shop/clusters/prod/platform/aws/eks/namespaces/shop/configmaps/settings.yaml" {
		t.Errorf("platform set location = %+v", l.PhysicalLocation)
	}
}

// check that a passing verify run with no findings writes SARIF with an empty results list
func TestVerifySARIFEmpty(t *testing.T) {
	var b strings.Builder
	if err := writeSARIF(&b, verifySARIF(verifyDocument{Passed: true, Report: verify.Report{Total: 3, Clean: 3}}, t.TempDir(), t.TempDir())); err != nil {
		t.Fatal(err)
	}
	if log := checkSARIF(t, b.String()); len(log.Runs[0].Results) != 0 {
		t.Errorf("results = %+v, want none", log.Runs[0].Results)
	}
}

// check that verify refuses a --format it doesnt write, before reading the export or the kubeconfig
func TestVerifyFormat(t *testing.T) {
	_, _, err := runCmd(t, "verify", t.TempDir(), "--format", "json")
	if err == nil || !strings.Contains(err.Error(), "--format json: use text or sarif") {
		t.Errorf("err = %v", err)
	}
}

// check that diff's SARIF has the counted differences of two directories, each pointing at its manifest file, with no secret value and the same exit status
func TestDiffSARIF(t *testing.T) {
	a, b := copyCorpus(t, "staging"), copyCorpus(t, "prod")
	web := filepath.Join(b, "web.yaml")
	raw, err := os.ReadFile(web)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(web, []byte(strings.Replace(string(raw), "replicas: 3", "replicas: 6", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	// adding a ConfigMap only prod has
	writeFile(t, filepath.Join(b, "extra.yaml"), "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: extra\n  namespace: shop\ndata:\n  k: v\n")

	out, err := runDiff(t, a, b, "--format", "sarif", "--exit-code")
	var ee *exitError
	// checking if --exit-code still exits 1 for differences
	if !errors.As(err, &ee) || ee.code != 1 {
		t.Errorf("--exit-code with sarif: err = %v, want exit 1", err)
	}
	log := checkSARIF(t, out)
	got := byRule(log)
	// checking if the changed Deployment points at its file and says which field
	c, ok := got["diff/changed"]
	if !ok || !strings.Contains(c.Message.Text, "spec.replicas") || c.Locations[0].PhysicalLocation == nil ||
		!strings.HasSuffix(c.Locations[0].PhysicalLocation.ArtifactLocation.URI, "/staging/web.yaml") {
		t.Errorf("diff/changed = %+v", c)
	}
	// checking if the ConfigMap only prod has points at prod's file
	o, ok := got["diff/only-in-b"]
	if !ok || o.Locations[0].PhysicalLocation == nil || !strings.HasSuffix(o.Locations[0].PhysicalLocation.ArtifactLocation.URI, "/prod/extra.yaml") {
		t.Errorf("diff/only-in-b = %+v", o)
	}
	// checking if a secret value reached the output
	if strings.Contains(out, "hunter2") || strings.Contains(out, "aHVudGVyMg") {
		t.Errorf("a secret value reached the SARIF:\n%s", out)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

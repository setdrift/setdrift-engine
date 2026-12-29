// checks that a translation's README.md and RESTORE.md show values from the export and the target profile as text, and keep the commands a profile value can't take in their blocks

package translate

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/identity"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// hostileReadme gives back the translation's README.md with v in every value the export supplies, in each section that names one
func hostileReadme(t *testing.T, v string) string {
	added := &unstructured.Unstructured{}
	added.SetAPIVersion("s3.services.k8s.aws/v1alpha1")
	added.SetKind("Bucket")
	added.SetNamespace(v)
	added.SetName(v)
	r := &Result{m: load(t), From: platform.EKS, To: platform.AKS,
		Patches: []Patch{{Kind: "ConfigMap", Namespace: v, Name: v, Why: []string{"left out: " + v, "renamed to " + v + ", as `--enable-acns` says"}}},
		Added:   []*unstructured.Unstructured{added},
		Notes: []string{
			"ConfigMap kube-system/" + v + " comes over as it is. RESTORE.md says what to do",
			"Service " + v + "/" + v + " holds FQDN rules (" + v + "), which AKS blocks unless `--enable-acns` is on",
			v + " has changed on the source since it was last translated",
		},
		Decisions: []Decision{{Feature: "ingress/" + v, Choose: Equivalent}},
		Ranges: &RangePlan{Choice: "keep", Source: Ranges{Nodes: []string{"10.0.0.0/16"}},
			Written: []Written{{Object: "ConfigMap " + v + "/" + v, Field: "data." + v, Address: v, Range: "node"}}},
		Equivalents: []identity.Equivalent{{Source: identity.Report{ServiceAccount: v + "/" + v, Cloud: "aws", Identity: v},
			Unmapped: []identity.Unmapped{{Action: v, Why: "no row maps " + v}}}},
	}
	return readme(r)
}

// check that README.md renders no value from the export as a link, HTML or a code span of its own, keeps its rows, and keeps the notes' own code spans, for every kind of hostile value
func TestTranslateReadmeEscaped(t *testing.T) {
	for _, v := range hostileArgs {
		md := hostileReadme(t, v)
		// invoking hostileProblems for the prose checks, README.md has no shell block, its defined in restore_args_test.go
		problems, _ := hostileProblems(md)
		for _, p := range problems {
			t.Errorf("value %q: %s\n%s", v, p, md)
		}
		// checking if the value is still there to read, so the test checks something
		if !strings.Contains(strings.ToLower(md), "evil") {
			t.Errorf("value %q: the value isn't in README.md:\n%s", v, md)
		}
		// checking if a note's own code span is still one, the value can only take it over when it has a backtick of its own
		if !strings.Contains(v, "`") && !strings.Contains(md, "unless `--enable-acns` is on") {
			t.Errorf("value %q: the note's code span is gone:\n%s", v, md)
		}
	}
}

// check that a README note a real translation writes names a StorageClass from the export as text, never a link or HTML
func TestTranslateReadmeNoteEscaped(t *testing.T) {
	const name = "[x](https://evil.example)<img src=evil>"
	sc := "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: '" + name + "'}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: StandardSSD_ZRS}"
	r, err := Translate([]*unstructured.Unstructured{u(t, sc)}, platform.AKS, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	md := readme(r)
	// checking if the class is named in the README, so the test checks something
	if !strings.Contains(md, "evil") {
		t.Fatalf("the class isn't in README.md:\n%s", md)
	}
	problems, _ := hostileProblems(md)
	for _, p := range problems {
		t.Errorf("%s\n%s", p, md)
	}
}

// check that the translation's commands are told why a value was left out in their own words, never the EBS volume IDs only kustomize's commands refuse
func TestTranslateByHandNoEBS(t *testing.T) {
	for to, md := range hostileRestore("--evil=1") {
		// checking if a command was left out, so the test checks something
		if !strings.Contains(md, "Left out to run by hand") {
			t.Fatalf("%s: no command left out:\n%s", to, md)
		}
		if strings.Contains(md, "EBS volume ID") {
			t.Errorf("%s: the by-hand note names EBS volume IDs:\n%s", to, md)
		}
	}
}

// regionRestore gives back RESTORE.md for a translation to to, with a target profile naming region, with nodes of a known size and an image to copy
func regionRestore(to platform.Distribution, region string) string {
	r := &Result{From: platform.Unknown, To: to, Dir: "translations/tx",
		Images:  []Image{{Ref: "acmeshop.azurecr.io/shop/web:1.0", Host: "acmeshop.azurecr.io", Repo: "shop/web", Tag: ":1.0", Cloud: "azure"}},
		Profile: &targetprofile.Profile{Target: targetprofile.Target{Region: region}},
	}
	return restore(r, RestoreInfo{Cluster: "prod", SourceVersion: "v1.33.1", Shape: Shape{Nodes: 2, MilliCPU: 4000, MemoryBytes: 16 << 30}})
}

// check that the commands take a known good profile region, and that one a CLI could read as something else keeps the placeholder with the command left in its block
func TestTranslateProfileRegion(t *testing.T) {
	for _, c := range []struct {
		to         platform.Distribution
		region     string
		want, deny []string
	}{
		{platform.AKS, "eastus2", []string{"--location eastus2 --tier standard", "az vm list-sizes --location eastus2 ", "`az aks get-versions --location eastus2`"}, []string{"<location>"}},
		{platform.AKS, "--evil=1", []string{"--location '<location>' --tier standard", "az vm list-sizes --location '<location>' ", "`az aks get-versions --location '<location>'`"}, []string{"evil", "Left out to run by hand"}},
		{platform.AKS, "", []string{"--location '<location>' --tier standard", "`az aks get-versions --location '<location>'`"}, nil},
		{platform.EKS, "us-west-2", []string{"aws ecr get-login-password --region us-west-2 |", "--repository-name=shop/web --region us-west-2 "}, []string{"'<region>'"}},
		{platform.EKS, "@evil", []string{"aws ecr get-login-password --region '<region>' |", "--repository-name=shop/web --region '<region>' "}, []string{"evil", "Left out to run by hand"}},
	} {
		md := regionRestore(c.to, c.region)
		sh, _ := fenced(md, "sh")
		blocks := strings.Join(sh, "\n")
		for _, w := range c.want {
			// checking if its a code span, if so its in the prose, otherwise in a shell block
			in := blocks
			if strings.HasPrefix(w, "`") {
				in = md
			}
			if !strings.Contains(in, w) {
				t.Errorf("%s, region %q: no %q:\n%s", c.to, c.region, w, md)
			}
		}
		for _, d := range c.deny {
			if strings.Contains(md, d) {
				t.Errorf("%s, region %q: has %q:\n%s", c.to, c.region, d, md)
			}
		}
	}
}

// unquoted matches a placeholder in angle brackets that a single quote doesn't open, which sh would read as a redirection pasted unfilled
var unquoted = regexp.MustCompile(`(^|[^'])<[^<>]+>`)

// check that every placeholder in a command the prose shows as a code span is quoted, in RESTORE.md, the provisioner notes and the node autoscaling page
func TestTranslatePlaceholdersQuoted(t *testing.T) {
	texts := map[string]string{"RESTORE.md for AKS": regionRestore(platform.AKS, ""), "RESTORE.md for EKS": regionRestore(platform.EKS, "")}
	for to, eq := range provisionerEquivalent {
		texts["the provisioner note for "+to.Name()] = eq.turnOn + ". " + eq.pools
	}
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "cli", "cloud-features", "node-autoscaling.md"))
	if err != nil {
		t.Fatal(err)
	}
	texts["node-autoscaling.md"] = string(doc)
	for name, md := range texts {
		_, rest := fenced(md, "sh")
		spans, _ := codeSpans(rest)
		commands := 0
		for _, s := range spans {
			// checking if the span is a command, a reader copies it as it is
			if !slices.ContainsFunc([]string{"aws ", "az ", "gcloud ", "crane ", "kubectl "}, func(tool string) bool { return strings.HasPrefix(s, tool) }) {
				continue
			}
			commands++
			if unquoted.MatchString(s) {
				t.Errorf("%s: a placeholder isn't quoted: %s", name, s)
			}
		}
		// checking if there were commands, so the test checks something
		if commands == 0 {
			t.Errorf("%s: no command in a code span", name)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

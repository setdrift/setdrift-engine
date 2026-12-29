// tests the round trip target-profile promises, through the commands as a person runs them: export a cluster, translate it to another cloud,
// export what that cluster would hold, translate it back with the source's target profile, and get the cluster as it was

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/diff"
	"setdrift.io/setdrift-engine/pkg/verify"
)

// translationOf takes an export's cluster directory and gives back the one translation directory in it, failing when theres not exactly one
func translationOf(t *testing.T, cluster string) string {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(cluster, "translations", "*"))
	if err != nil || len(dirs) != 1 {
		t.Fatalf("translations in %s: %v %v", cluster, dirs, err)
	}
	return dirs[0]
}

// builtObjects takes an export's cluster directory and a directory under it, and gives back what kubectl apply -k would apply from it, keyed Kind/namespace/name, as JSON decodes it
func builtObjects(t *testing.T, cluster, dir string) map[string]map[string]any {
	t.Helper()
	// invoking verify.Build to build it as kustomize does, its defined in pkg/verify/dryrun.go
	objs, err := verify.Build(cluster, dir)
	if err != nil {
		t.Fatalf("build %s: %v", dir, err)
	}
	out := map[string]map[string]any{}
	for _, o := range objs {
		b, err := o.MarshalJSON()
		if err != nil {
			t.Fatal(err)
		}
		back := &unstructured.Unstructured{}
		if err := back.UnmarshalJSON(b); err != nil {
			t.Fatal(err)
		}
		out[o.GetKind()+"/"+o.GetNamespace()+"/"+o.GetName()] = back.Object
	}
	return out
}

// writeManifests takes objects and writes them to a new directory as one YAML file, the way a cluster holding them is read with export --from-dir
func writeManifests(t *testing.T, objs map[string]map[string]any) string {
	t.Helper()
	var docs []string
	for _, k := range slices.Sorted(func(yield func(string) bool) {
		for k := range objs {
			if !yield(k) {
				return
			}
		}
	}) {
		b, err := yaml.Marshal(objs[k])
		if err != nil {
			t.Fatal(err)
		}
		docs = append(docs, string(b))
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "manifests.yaml"), []byte(strings.Join(docs, "---\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// answerLoadBalancerClass takes an export's cluster directory, sets choose: auto-mode on the load-balancer-class decision in its one translation's decisions file, and says whether there was one to answer
func answerLoadBalancerClass(t *testing.T, cluster string) bool {
	t.Helper()
	path := filepath.Join(translationOf(t, cluster), "translate-decisions.yaml")
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	lines := strings.Split(string(b), "\n")
	in, done := false, false
	for i, l := range lines {
		switch {
		case strings.HasPrefix(l, "- feature: "):
			in = l == "- feature: load-balancer-class"
		case in && strings.HasPrefix(l, "  choose: "):
			lines[i], in, done = "  choose: auto-mode", false, true
		}
	}
	if !done {
		return false
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	return true
}

// cliRoundTrip takes a sample set and a platform to go to, runs export, target-profile, translate, export and translate back as a person would, and gives back each difference from where it started
func cliRoundTrip(t *testing.T, set, away string) []string {
	t.Helper()
	home := t.TempDir()
	// invoking runCmd to export the set, its defined in cmd_test.go
	if _, stderr, err := runCmd(t, "export", "--from-dir", filepath.Join(corpusSets, set), "-o", home); err != nil {
		t.Fatalf("export: %v\n%s", err, stderr)
	}
	homeCluster := filepath.Join(home, "clusters", "local")
	// writing the source's target profile, before anything is translated
	profile := filepath.Join(t.TempDir(), "home.yaml")
	if _, stderr, err := runCmd(t, "target-profile", homeCluster, "-o", profile); err != nil {
		t.Fatalf("target-profile: %v\n%s", err, stderr)
	}
	start := builtObjects(t, homeCluster, homeCluster)
	// translating it away with every default, and building what the other cloud's cluster would hold
	// checking if it stopped for the load balancer class, which has no default, if so auto-mode is chosen as a person on an Auto Mode cluster would, and translate runs again
	if _, stderr, err := runCmd(t, "translate", home, "--to", away); err != nil {
		if !answerLoadBalancerClass(t, homeCluster) {
			t.Fatalf("translate --to %s: %v\n%s", away, err, stderr)
		}
		if _, stderr, err := runCmd(t, "translate", home, "--to", away); err != nil {
			t.Fatalf("translate --to %s, with the load balancer class chosen: %v\n%s", away, err, stderr)
		}
	}
	there := builtObjects(t, homeCluster, translationOf(t, homeCluster))
	awayRoot := t.TempDir()
	// exporting that cluster's objects, as an export of the cluster on the other cloud would read them
	if _, stderr, err := runCmd(t, "export", "--from-dir", writeManifests(t, there), "-o", awayRoot); err != nil {
		t.Fatalf("export of the %s side: %v\n%s", away, err, stderr)
	}
	awayCluster := filepath.Join(awayRoot, "clusters", "local")
	// translating it back with the source's target profile
	if _, stderr, err := runCmd(t, "translate", awayRoot, "--target-profile", profile); err != nil {
		t.Fatalf("translate back with the target profile: %v\n%s", err, stderr)
	}
	back := builtObjects(t, awayCluster, translationOf(t, awayCluster))
	var out []string
	// comparing every object it started with to what came back, and listing any object that came back new
	for _, k := range slices.Sorted(func(yield func(string) bool) {
		for k := range start {
			if !yield(k) {
				return
			}
		}
	}) {
		got, ok := back[k]
		if !ok {
			out = append(out, k+": missing after the round trip")
			continue
		}
		// invoking diff.Fields without the translation's own marks, as roundtrip_all_test.go in pkg/translate does, its defined in pkg/diff/diff.go
		for _, f := range diff.Fields(diff.WithoutTranslationMark(start[k]), diff.WithoutTranslationMark(got)) {
			out = append(out, fmt.Sprintf("%s: %s: %v -> %v", k, f.Path, f.A, f.B))
		}
	}
	for k := range back {
		if _, ok := start[k]; !ok {
			out = append(out, k+": added by the round trip")
		}
	}
	slices.Sort(out)
	return out
}

// check that each sample cluster, exported, translated to each other cloud, exported there and translated back with its own target profile, comes back as it was
// target-profile --help promises it: "Translating back to the cluster with it gives the cluster as it was"
func TestCLIRoundTrip(t *testing.T) {
	sets := map[string]string{"shop-aws-small": "eks", "shop-azure-small": "aks", "shop-gcp-small": "gke"}
	for _, set := range slices.Sorted(func(yield func(string) bool) {
		for s := range sets {
			if !yield(s) {
				return
			}
		}
	}) {
		for _, away := range []string{"eks", "aks", "gke"} {
			if away == sets[set] {
				continue
			}
			t.Run(set+"-to-"+away, func(t *testing.T) {
				for _, d := range cliRoundTrip(t, set, away) {
					t.Errorf("%s -> %s -> back: %s", sets[set], away, d)
				}
			})
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

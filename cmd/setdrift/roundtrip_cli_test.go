// tests a round trip through the commands as a person runs them: export a cluster, translate it to another cloud, export what that cluster would hold, and translate it back with the source's target profile
// every translation is source to destination, so the trip back comes back to the target's shape, not to the cluster as it was: it must build, keep exactly what the profile records,
// write over none of the target's own classes, and leave nothing out without saying so

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
	"setdrift.io/setdrift-engine/pkg/translate"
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
	return answer(t, cluster, map[string]string{translate.LoadBalancerClassFeature: "auto-mode"})
}

// answer takes an export's cluster directory and a choice by feature, or by feature prefix ending in /, sets choose on each open decision they name in its one translation's decisions file, and says whether there was one to answer
func answer(t *testing.T, cluster string, choose map[string]string) bool {
	t.Helper()
	path := filepath.Join(translationOf(t, cluster), "translate-decisions.yaml")
	b, err := os.ReadFile(path) //#nosec G304 -- the test's own translation
	if err != nil {
		return false
	}
	lines := strings.Split(string(b), "\n")
	want, done := "", false
	for i, l := range lines {
		switch {
		case strings.HasPrefix(l, "- feature: "):
			f := strings.TrimPrefix(l, "- feature: ")
			want = choose[f]
			for k, c := range choose {
				if strings.HasSuffix(k, "/") && strings.HasPrefix(f, k) {
					want = c
				}
			}
		case want != "" && l == `  choose: ""`:
			lines[i], want, done = "  choose: "+want, "", true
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

// personChoices are what the trip answers when translate stops, as a person would: Auto Mode's class for an EKS cluster's load balancers, one zone for an AKS class
// whose zone redundancy the sample export doesn't say, it records neither the source's zones nor its version, and below-source for a class the target's disk gives less than
// leave-out answers a class named like one the target comes with, and only the asks in knownBuiltinAsks may come up, any other fails the trip
var personChoices = map[string]string{translate.LoadBalancerClassFeature: "auto-mode", "zone-redundancy/": translate.SingleZone, "builtin-class/": translate.LeaveOut, "storage-floor/": translate.BelowSource}

// exposureFeatures are the decisions that say a load balancer's, Ingress's or Gateway's exposure, every one a trip raises must be in knownExposureAsks
var exposureFeatures = []string{"exposure/", translate.ExposureOverrideFeature, "ingress-exposure/", translate.TargetAccessFeature, "object/"}

// knownExposureAsks are the exposure decisions each trip is known to raise, by trip and leg, then feature, with what a person answers, empty to take its default, any other ask fails the trip
// the away side's export names more than one cloud's keys, so it says no platform, nothing proves a load balancer public there, and each is asked, internal by default
// a person answers public only for one the source had public, checked against the source's own keys, shop-aws-small's internet-facing shop/web, every other takes internal
var knownExposureAsks = map[string]map[string]string{
	"shop-aws-small-to-aks back": {"exposure/shop/web": translate.External, translate.ExposureOverrideFeature + "Service/shop/web": translate.AcceptPublic},
	"shop-aws-small-to-gke back": {"exposure/shop/web": translate.External, translate.ExposureOverrideFeature + "Service/shop/web": translate.AcceptPublic},
}

// knownBuiltinAsks are the classes named like a target's own that each trip is known to ask about, by trip and leg, then feature, with the exact difference it names, any other trip asking fails
// premium-rwo comes back to GKE with the WaitForFirstConsumer the away translation wrote, and GKE's docs don't say premium-rwo's binding mode, so its asked, not assumed,
// storage/gke-builtin-class-fields in test/e2e/groundtruth reads it on the fixture. Through EKS it comes back as io2 at the 6,300 IOPS pd-ssd's shared baseline gives a 10 GiB disk,
// and through AKS, where --to aks names no zones, as Premium SSD, neither of which is GKE's premium-rwo
var knownBuiltinAsks = map[string]map[string]string{
	"shop-gcp-small-to-eks back": {"builtin-class/premium-rwo": "parameters (encrypted=true, iops=6300, type=io2), volumeBindingMode=WaitForFirstConsumer"},
	"shop-gcp-small-to-aks back": {"builtin-class/premium-rwo": "driver disk.csi.azure.com with parameters (skuName=Premium_LRS), volumeBindingMode=WaitForFirstConsumer"},
}

// translated takes the trip and leg, an export's root and cluster directory and translate's arguments, runs translate, answering what it stops for with personChoices and running it again, and fails the test if it still stops
func translated(t *testing.T, trip, root, cluster string, args ...string) {
	t.Helper()
	full := append([]string{"translate", root}, args...)
	_, stderr, err := runCmd(t, full...)
	for i := 0; err != nil && i < 2 && answer(t, cluster, personChoices); i++ {
		_, stderr, err = runCmd(t, full...)
	}
	// checking if translate asked about a class named like one the target comes with, each must be one this trip is known to ask and name only the difference it's known for, every other stock class is left out without asking
	ds, rerr := translate.ReadDecisions(translationOf(t, cluster))
	if rerr != nil {
		t.Fatal(rerr)
	}
	for _, d := range ds {
		if !strings.HasPrefix(d.Feature, "builtin-class/") {
			continue
		}
		if why, ok := knownBuiltinAsks[trip][d.Feature]; !ok || !strings.Contains(d.What, "but it sets "+why+", which") {
			t.Errorf("%s: translate %v asked about a stock class: %s, %s", trip, args, d.Feature, d.What)
		}
	}
	if err != nil {
		t.Fatalf("translate %v: %v\n%s", args, err, stderr)
	}
}

// exposureAsks takes a trip and leg, its export's cluster directory, the objects the trip started from and their platform, and checks the leg's translation raised exactly the exposure decisions knownExposureAsks lists for it
// it answers those knownExposureAsks gives an answer, each public one only for an object the source's own keys made public, and says whether it answered any
func exposureAsks(t *testing.T, trip, cluster string, start map[string]map[string]any, home platform.Distribution, m *capability.Map) bool {
	t.Helper()
	ds, err := translate.ReadDecisions(translationOf(t, cluster))
	if err != nil {
		t.Fatal(err)
	}
	want := knownExposureAsks[trip]
	choose := map[string]string{}
	seen := map[string]bool{}
	for _, d := range ds {
		if !slices.ContainsFunc(exposureFeatures, func(p string) bool { return strings.HasPrefix(d.Feature, p) }) {
			continue
		}
		seen[d.Feature] = true
		a, ok := want[d.Feature]
		if !ok {
			t.Errorf("%s: an exposure ask no one expects: %s, %s", trip, d.Feature, d.What)
			continue
		}
		if a == "" || d.Choose == a {
			continue
		}
		// public only for a Service the source's own keys made public, read by the source's own rules
		if a == translate.External || a == translate.AcceptPublic {
			parts := strings.Split(d.Feature, "/")
			ns, name := parts[len(parts)-2], parts[len(parts)-1]
			o, ok := start["Service/"+ns+"/"+name]
			ann, _, _ := unstructured.NestedStringMap(o, "metadata", "annotations")
			if x, _, _ := m.GeneratedExposure(ann, home, capability.Components{}); !ok || x != translate.External {
				t.Errorf("%s: %s answered %s, but the source's Service/%s/%s isn't public by its own keys (%s)", trip, d.Feature, a, ns, name, x)
				continue
			}
		}
		choose[d.Feature] = a
	}
	for _, f := range sortedKeys(want) {
		if !seen[f] {
			t.Errorf("%s: %s wasn't asked", trip, f)
		}
	}
	if len(choose) == 0 {
		return false
	}
	if !answer(t, cluster, choose) {
		t.Fatalf("%s: nothing to answer of %v", trip, choose)
	}
	return true
}

// unsaid takes the objects a step started from, what it built and its translation directory, and gives back each object it left out that its README doesn't name, and each StorageClass it wrote with the name of a class the target comes with
func unsaid(t *testing.T, from, built map[string]map[string]any, tdir string, to platform.Distribution, m *capability.Map) []string {
	t.Helper()
	readme, err := os.ReadFile(filepath.Join(tdir, "README.md")) //#nosec G304 -- the test's own translation
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, k := range sortedKeys(from) {
		if _, ok := built[k]; ok {
			continue
		}
		parts := strings.SplitN(k, "/", 3)
		ref := parts[0] + " " + strings.TrimPrefix(parts[1]+"/"+parts[2], "/")
		if !strings.Contains(string(readme), "**"+ref+"**") {
			out = append(out, k+": left out, and the README doesn't say")
		}
	}
	for _, k := range sortedKeys(built) {
		name := strings.TrimPrefix(k, "StorageClass//")
		if name == k {
			continue
		}
		if owner, b := m.BuiltinClass(name, to); b != nil && owner == to && b.OnCluster {
			out = append(out, k+": written over the target's own class")
		}
	}
	return out
}

// sortedKeys gives back a map's keys in order
func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	})
}

// atPath takes an object and a target profile's dotted path, and gives back the value there and whether its set
func atPath(o map[string]any, path string) (any, bool) {
	var cur any = o
	// invoking translate.PathSegments to split it as translate does, its defined in pkg/translate/mapping.go
	for _, seg := range translate.PathSegments(path) {
		mp, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = mp[seg]; !ok {
			return nil, false
		}
	}
	return cur, true
}

// stated takes the profile and what the trip back built, and gives back each value the profile records that the trip back didn't write as recorded
// the objects part's set and keep, and the load balancer class every load balancer Service gets
func stated(p *targetprofile.Profile, start, back map[string]map[string]any) []string {
	var out []string
	for _, key := range sortedKeys(p.Objects) {
		k := key
		// checking if its a cluster-scoped object's key, Kind/name, if so its made Kind//name like the built objects'
		if strings.Count(k, "/") == 1 {
			k = strings.Replace(k, "/", "//", 1)
		}
		got, ok := back[k]
		if !ok {
			out = append(out, key+": the profile records it, and the trip back didn't write it")
			continue
		}
		for _, path := range sortedKeys(p.Objects[key].Set) {
			want := p.Objects[key].Set[path]
			if v, ok := atPath(got, path); !ok || !reflect.DeepEqual(jsonValue(v), jsonValue(want)) {
				out = append(out, fmt.Sprintf("%s: %s: %v, the profile says %v", key, path, v, want))
			}
		}
		for _, path := range p.Objects[key].Keep {
			v, _ := atPath(got, path)
			w, _ := atPath(start[k], path)
			if !reflect.DeepEqual(v, w) {
				out = append(out, fmt.Sprintf("%s: %s: %v, kept from %v", key, path, v, w))
			}
		}
	}
	if c := p.Target.LoadBalancerClass; c != "" {
		want := c
		if c == targetprofile.NoLoadBalancerClass {
			want = ""
		}
		for _, k := range sortedKeys(back) {
			if !strings.HasPrefix(k, "Service/") {
				continue
			}
			typ, _ := atPath(back[k], "spec.type")
			cls, _ := atPath(back[k], "spec.loadBalancerClass")
			if typ == "LoadBalancer" && fmt.Sprint(cmpOr(cls, "")) != want {
				out = append(out, fmt.Sprintf("%s: load balancer class %v, the profile says %s", k, cls, c))
			}
		}
	}
	return out
}

// cmpOr gives back v, or empty when its nil
func cmpOr(v any, empty string) any {
	if v == nil {
		return empty
	}
	return v
}

// jsonValue gives back a value as JSON decodes it, so a profile's int and a built object's float64 compare alike
func jsonValue(v any) any {
	o := &unstructured.Unstructured{Object: map[string]any{"v": v}}
	b, _ := o.MarshalJSON()
	back := &unstructured.Unstructured{}
	_ = back.UnmarshalJSON(b)
	return back.Object["v"]
}

// cliRoundTrip takes a sample set and a platform to go to, runs export, target-profile, translate, export and translate back as a person would, and gives back each thing the trip did that it mustn't
func cliRoundTrip(t *testing.T, set, away string) []string {
	t.Helper()
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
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
	prof, err := targetprofile.Load(profile, m)
	if err != nil {
		t.Fatal(err)
	}
	start := builtObjects(t, homeCluster, homeCluster)
	// translating it away with every default and what a person answers, and building what the other cloud's cluster would hold
	translated(t, set+"-to-"+away+" away", home, homeCluster, "--to", away)
	if exposureAsks(t, set+"-to-"+away+" away", homeCluster, nil, "", m) {
		t.Fatalf("%s-to-%s away: an exposure ask was answered, none is known there", set, away)
	}
	there := builtObjects(t, homeCluster, translationOf(t, homeCluster))
	out := unsaid(t, start, there, translationOf(t, homeCluster), platform.Distribution(away), m)
	awayRoot := t.TempDir()
	// exporting that cluster's objects, as an export of the cluster on the other cloud would read them
	if _, stderr, err := runCmd(t, "export", "--from-dir", writeManifests(t, there), "-o", awayRoot); err != nil {
		t.Fatalf("export of the %s side: %v\n%s", away, err, stderr)
	}
	awayCluster := filepath.Join(awayRoot, "clusters", "local")
	awayStart := builtObjects(t, awayCluster, awayCluster)
	// translating it back with the source's target profile
	translated(t, set+"-to-"+away+" back", awayRoot, awayCluster, "--target-profile", profile)
	// the person answers only the exposure asks this trip is known to raise, public only for what the source had public, and translates again
	if exposureAsks(t, set+"-to-"+away+" back", awayCluster, start, platform.Distribution(prof.Target.Platform), m) {
		translated(t, set+"-to-"+away+" back", awayRoot, awayCluster, "--target-profile", profile)
	}
	back := builtObjects(t, awayCluster, translationOf(t, awayCluster))
	out = append(out, unsaid(t, awayStart, back, translationOf(t, awayCluster), platform.Distribution(prof.Target.Platform), m)...)
	out = append(out, stated(prof, start, back)...)
	slices.Sort(out)
	return out
}

// check that each sample cluster, exported, translated to each other cloud, exported there and translated back with its own target profile, builds each way,
// comes back with exactly what the profile records, writes over none of the target's own classes and leaves nothing out without saying so
// what the profile doesn't record takes the target's shape, like a class EKS clusters don't come with that the claims name, so its not compared
func TestCLIRoundTrip(t *testing.T) {
	sets := map[string]string{"shop-aws-small": "eks", "shop-azure-small": "aks", "shop-gcp-small": "gke"}
	for _, set := range sortedKeys(sets) {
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

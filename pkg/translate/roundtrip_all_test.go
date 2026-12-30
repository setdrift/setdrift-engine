// tests that every pair of platforms translates there with every default, and back with the home cluster's target profile, to exactly where it started

package translate

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/diff"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// cluster takes a platform and reads a representative cluster of it as its export holds it, from testdata/roundtrip/<distribution>.yaml
// every platform in the capability map needs one, so a new platform is in every direction of the round trip from the start
func cluster(t *testing.T, d platform.Distribution) []*unstructured.Unstructured {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "roundtrip", string(d)+".yaml"))
	// checking if the platform has no round-trip cluster yet
	if err != nil {
		t.Fatalf("%s has no round-trip cluster: add testdata/roundtrip/%s.yaml, a representative cluster of it (%v)", d, d, err)
	}
	var out []*unstructured.Unstructured
	// parsing each YAML document into an object
	for _, doc := range strings.Split(string(b), "\n---\n") {
		out = append(out, u(t, doc))
	}
	return out
}

// roundTrip takes a home and an away platform, translates the home cluster away with every default and back with the profile setdrift target-profile writes for home, and gives back each object's differences from where it started
// the differences are keyed kind/name and written path, old value and new value
func roundTrip(t *testing.T, home, away platform.Distribution) map[string][]string {
	t.Helper()
	start := cluster(t, home)
	// invoking translated there and translatedWith back with home's profile, theyre defined in roundtrip_test.go
	// a tuned class written for a target with no zones in its profile asks below-source, with no default, the class that attaches to any VM taking no IOPS, and it's chosen, home's profile bringing them back
	var ds []Decision
	if r, err := Translate(start, home, away, load(t), nil, Source{Region: "us-east-2", Addons: []string{"httpLoadBalancing"}, AddonsRead: true}); err == nil {
		for _, d := range r.Undecided() {
			if strings.HasPrefix(d.Feature, "storage-floor/") {
				ds = append(ds, Decision{Feature: d.Feature, Choose: BelowSource})
			}
		}
		// invoking floorAsks to report the asks and fail for one between two classes neither of which goes by size, its defined below
		floorAsks(t, home, away, start, r)
	}
	there := translatedChoosing(t, start, home, away, nil, ds)
	// the away cluster's export holds its own controller's IngressClasses, which its install made, so they come from its representative cluster
	m := load(t)
	for _, o := range cluster(t, away) {
		if ctl, _, _ := unstructured.NestedString(o.Object, "spec", "controller"); o.GetKind() == "IngressClass" && slices.Contains(m.IngressControllerPlatforms(ctl), away) && find(there, "IngressClass", o.GetName()) == nil {
			// a class the trip there wrote itself, like Auto Mode's, is the cluster's one already
			there = append(there, o)
		}
	}
	back := translatedWith(t, there, away, home, homeProfile(t, start, home))
	out := map[string][]string{}
	// comparing each object of the start with what came back
	for _, o := range start {
		// checking if its an IngressClass of home's own controller, the trip away leaves it out and home's own install brings it, so it isnt expected back
		if ctl, _, _ := unstructured.NestedString(o.Object, "spec", "controller"); o.GetKind() == "IngressClass" && slices.Contains(m.IngressControllerPlatforms(ctl), home) {
			continue
		}
		// invoking find for the object that came back, its defined in roundtrip_test.go
		got := find(back, o.GetKind(), o.GetName())
		key := o.GetKind() + "/" + o.GetName()
		// checking if the object didnt come back
		if got == nil {
			out[key] = []string{"(missing)"}
			continue
		}
		// invoking diff.Fields to list the differences, without the translation's own mark, its defined in pkg/diff/diff.go
		for _, f := range diff.Fields(diff.WithoutTranslationMark(jsonOf(o.Object)), diff.WithoutTranslationMark(jsonOf(got.Object))) {
			// checking if its an idle timeout written on the way back where home set none, if so its expected, the away load balancer's default was longer than home's and is carried, a round trip only ever lengthens it
			if k, ok := strings.CutPrefix(f.Path, `metadata.annotations["`); ok && f.A == nil {
				if _, idle := m.For(home).Translate.LoadBalancer.IdleTimeout.KeyOf(strings.TrimSuffix(k, `"]`)); idle {
					continue
				}
			}
			out[key] = append(out[key], fmt.Sprintf("%s: %v -> %v", f.Path, f.A, f.B))
		}
	}
	return out
}

// floorAsks reports a translation's storage-floor asks, and fails for one where neither the source's class nor the target's goes by size, an ordinary same-shape translation, like gp3 to Premium SSD v2, which carry decides
// a class whose disk goes by its size, with no claim of a size SetDrift can read, is the one ask the representative clusters are expected to make
func floorAsks(t *testing.T, home, away platform.Distribution, start []*unstructured.Unstructured, r *Result) {
	t.Helper()
	m := load(t)
	bySize := func(d platform.Distribution, params any) bool {
		pm, _ := params.(map[string]any)
		return slices.ContainsFunc(slices.Collect(maps.Values(pm)), func(v any) bool { _, ok := m.For(d).Translate.BySize(fmt.Sprint(v)); return ok })
	}
	n := 0
	for _, d := range r.Undecided() {
		if !strings.HasPrefix(d.Feature, "storage-floor/") {
			continue
		}
		n++
		name := strings.TrimPrefix(d.Feature, "storage-floor/")
		src := find(start, "StorageClass", name)
		var written any
		if p := patchFor(r, "StorageClass", name); p != nil && opAt(p, "/parameters") != nil {
			written = opAt(p, "/parameters").Value
		}
		// a class with no type set is the driver's default, which may go by size, so only one that names a type neither side has a table for fails
		if src != nil && src.Object["parameters"] != nil && !bySize(home, src.Object["parameters"]) && !bySize(away, written) {
			t.Errorf("%s to %s asks %s, a same-shape translation: %s", home, away, d.Feature, d.What)
		}
	}
	t.Logf("%s to %s: %d storage-floor asks", home, away, n)
}

// check that a translation to a target whose zones the profile names, so Premium SSD v2 and Hyperdisk are written, asks storage-floor only where a class's disk goes by its size, reporting the count
func TestRoundTripFloorAsksZonal(t *testing.T) {
	for _, home := range []platform.Distribution{platform.AKS, platform.EKS, platform.GKE} {
		for _, away := range []platform.Distribution{platform.AKS, platform.EKS, platform.GKE} {
			if home == away {
				continue
			}
			start := cluster(t, home)
			r, err := Translate(start, home, away, load(t), nil, Source{Region: "us-east-2", Profile: zonal(away), Addons: []string{"httpLoadBalancing"}, AddonsRead: true})
			if err != nil {
				t.Fatal(err)
			}
			floorAsks(t, home, away, start, r)
		}
	}
}

// jsonOf takes an object's map and gives it back as JSON decodes it, so number types match on both sides
func jsonOf(m map[string]any) any {
	o := &unstructured.Unstructured{Object: m}
	b, _ := o.MarshalJSON()
	back := &unstructured.Unstructured{}
	_ = back.UnmarshalJSON(b)
	return back.Object
}

// check that every direction, there with every default and back with home's target profile, comes back exactly as it was, ROUNDTRIP=1 prints any difference
func TestRoundTripAllDirections(t *testing.T) {
	var all []platform.Distribution
	// listing every platform in the capability map
	for _, p := range load(t).Platforms {
		all = append(all, p.Distribution)
	}
	var report []string
	// going through every pair of platforms
	for _, home := range all {
		for _, away := range all {
			// checking if its the same platform, which isnt a translation
			if home == away {
				continue
			}
			got := roundTrip(t, home, away)
			keys := make([]string, 0, len(got))
			// collecting the objects to sort them, so the report reads the same every run
			for k := range got {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			// reporting each object that came back changed, failing for each difference
			for _, k := range keys {
				report = append(report, fmt.Sprintf("%s -> %s -> %s  %s\n      %s", home, away, home, k, strings.Join(got[k], "\n      ")))
				for _, line := range got[k] {
					t.Errorf("%s -> %s -> %s: %s doesn't come back as it was: %s", home, away, home, k, line)
				}
			}
		}
	}
	// checking if ROUNDTRIP is set, if so the report is printed
	if os.Getenv("ROUNDTRIP") != "" {
		t.Log("\n" + strings.Join(report, "\n"))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

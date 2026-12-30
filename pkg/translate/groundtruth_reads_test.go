// records which capability families and handlers each ground-truth case's translation really reads, into test/e2e/groundtruth/reads.yaml,
// which the completeness gate holds every cover to, test-only, setdrift itself records nothing
// a family is read when taking it away, or changing every value in it, changes what Translate gives for one of the case's runs
// it says only what was read, never what the right answer is, so the suite's oracle stays apart

package translate

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
	"setdrift.io/setdrift-engine/test/e2e/groundtruth/compare"
)

var writeReads = flag.Bool("groundtruth.reads", false, "rewrite test/e2e/groundtruth/reads.yaml from what each case's translation reads")

const (
	gtDir   = "../../test/e2e/groundtruth"
	gtReads = gtDir + "/reads.yaml"
)

var gtPlatforms = map[string]platform.Distribution{"aws": platform.EKS, "azure": platform.AKS, "gcp": platform.GKE}

// check that reads.yaml says what each case's translation reads, run with -groundtruth.reads after a change to a case or to translate
func TestGroundTruthReads(t *testing.T) {
	cases, err := compare.LoadCases(filepath.Join(gtDir, "cases"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, c := range cases {
		if r := familiesRead(t, c); len(r) > 0 {
			got[c.ID] = r
		}
	}
	body, err := yaml.Marshal(map[string]any{"reads": got})
	if err != nil {
		t.Fatal(err)
	}
	head := "# generated, the families each case's translation reads, of the ones it covers\n" +
		"# go test ./pkg/translate -run TestGroundTruthReads -groundtruth.reads\n"
	want := head + string(body) + "\n# Copyright The SetDrift Authors\n# SPDX-License-Identifier: Apache-2.0\n"
	if *writeReads {
		if err := os.WriteFile(gtReads, []byte(want), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	have, err := os.ReadFile(gtReads)
	if err != nil {
		t.Fatal(err)
	}
	if string(have) != want {
		t.Errorf("%s is stale, run this test with -groundtruth.reads, it should be:\n%s", gtReads, want)
	}
}

// check what counts as read over each way a case can cover a family it doesnt read, and the ways it can
func TestGroundTruthReadsForms(t *testing.T) {
	cases, err := compare.LoadCases(filepath.Join(gtDir, "cases"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]*compare.Case{}
	for _, c := range cases {
		byID[c.ID] = c
	}
	for _, x := range []struct {
		id, family string
		read       bool
	}{
		// a default is read only for a Service that sets none
		{"lb/eks-idle-to-aks", "eks/translate/loadBalancer/idleTimeout/default", false},
		{"lb/eks-idle-to-aks", "eks/translate/loadBalancer/idleTimeout/sourceDefault", false},
		{"lb/eks-idle-to-aks", "aks/translate/loadBalancer/idleTimeout/default", false},
		{"lb/eks-idle-to-aks", "aks/translate/loadBalancer/idleTimeout/set", false},
		{"lb/eks-idle-rounds-up", "aks/translate/loadBalancer/idleTimeout/set", true},
		{"lb/eks-scheme-internal", "eks/translate/loadBalancer/idleTimeout/sourceDefault", false},
		{"lb/eks-scheme-internal", "eks/translate/loadBalancer/idleTimeout/controllers/NLB", true},
		{"lb/eks-scheme-internal", "aks/translate/loadBalancer/internal", true},
		// a source-side table on the source's side only, and a platform that is neither
		{"lb/eks-scheme-internal", "eks/translate/loadBalancer/internal", false},
		{"lb/aks-internal", "gke/translate/storage/builtinClasses", false},
		// a handler needs an object of its kind in the manifest
		{"ingress/gke-class-on-eks", "handler/networking.k8s.io/IngressClass", false},
		{"ingress/gke-class-on-eks", "handler/networking.k8s.io/Ingress", true},
		{"lb/eks-classless-default", "handler//Service", true},
		// a source-only case translates nothing
		{"lb/eks-idle-default", "eks/translate/loadBalancer/idleTimeout/sourceDefault", false},
		{"pr/eks-auto-mode-platform", "eks/variants/auto-mode", false},
		// a decision is one the translation asked
		{"lb/aks-unknown-value-decision", "decision/exposure", true},
		// target-defaults keeps an internal load balancer internal with nothing asked
		{"lb/aks-internal-target-defaults", "decision/exposure", false},
		{"lb/aks-bare", "decision/identity", false},
		// a family of no table this knows is never read
		{"lb/aks-bare", "permissions/nope", false},
	} {
		c, ok := byID[x.id]
		if !ok {
			t.Errorf("no case %s", x.id)
			continue
		}
		k := *c
		k.Covers, k.Members = []string{x.family}, nil
		if got := slices.Contains(familiesRead(t, &k), x.family); got != x.read {
			t.Errorf("%s reads %s: %v, want %v", x.id, x.family, got, x.read)
		}
	}
}

// check that every decision a case's translation asks is one the case answers, and every one it answers is asked,
// since run.sh fails a run whose answer isnt asked, and a decision left to its default would decide for the case with nobody choosing
func TestGroundTruthDecisionsAnswered(t *testing.T) {
	cases, err := compare.LoadCases(filepath.Join(gtDir, "cases"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if c.Unscheduled != "" || c.Meaning == compare.MeaningSourceOnly || c.Translate == nil {
			continue
		}
		runs := gtRuns(t, c)
		_, asked := gtTranslateRuns(gtObjects(t, c), gtPlatforms[c.Source.Cloud], runs, gtLoad(t))
		for i, run := range runs {
			answered := slices.Collect(maps.Keys(run.answers))
			if run.feature != "" {
				answered = append(answered, run.feature)
			}
			for _, f := range answered {
				if !slices.Contains(asked[i], f) {
					t.Errorf("%s answers %s, which its translation for %s never asks, it asks %v", c.ID, f, run.to, asked[i])
				}
			}
			for _, f := range asked[i] {
				if !slices.Contains(answered, f) {
					t.Errorf("%s: its translation for %s asks %s, which the case doesnt answer, so translate's default decides it with nobody choosing", c.ID, run.to, f)
				}
			}
		}
	}
}

// check that no family pending.yaml lists is read by a case's translation, since then it has a case and belongs in that case's covers,
// so pending.yaml cant hold a family a case already reads
func TestGroundTruthPendingUnread(t *testing.T) {
	cases, err := compare.LoadCases(filepath.Join(gtDir, "cases"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	pend, err := compare.ReadPending(filepath.Join(gtDir, "pending.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var families []string
	for _, p := range pend {
		if strings.Contains(p.Name, "/") {
			families = append(families, p.Name)
		}
	}
	for _, c := range cases {
		t.Run(c.ID, func(t *testing.T) {
			t.Parallel()
			k := *c
			k.Covers, k.Members = gtRelevant(&k, families), nil
			for _, f := range familiesRead(t, &k) {
				t.Errorf("%s reads %s, which pending.yaml lists, add it to the case's covers and take it off pending.yaml", c.ID, f)
			}
		})
	}
}

// gtRelevant takes a case and families and gives back those its translation could read,
// a platform's family only when the platform is the case's source or one of its targets, since translate reads only those two
func gtRelevant(c *compare.Case, families []string) []string {
	if c.Translate == nil {
		return nil
	}
	plats := map[string]bool{string(gtPlatforms[c.Source.Cloud]): true}
	for _, tg := range c.Translate.Targets {
		p, _ := compare.TargetPlatform(tg)
		plats[p] = true
	}
	var out []string
	for _, f := range families {
		first, rest, _ := strings.Cut(f, "/")
		if first == "keys" {
			first, _, _ = strings.Cut(rest, "/")
		}
		if _, isPlat := gtPlatformNames[first]; isPlat && !plats[first] {
			continue
		}
		out = append(out, f)
	}
	return out
}

// gtPlatformNames are the platforms a family can start with
var gtPlatformNames = map[string]bool{"eks": true, "aks": true, "gke": true}

// check that scramble changes every kind of value a family can hold, a float and an unsigned whole number too
func TestGroundTruthScrambleKinds(t *testing.T) {
	type all struct {
		S string
		B bool
		I int
		U uint32
		F float64
		M map[string]string
		L []float32
		P *int64
	}
	fresh := func() all { return all{"a", false, 1, 1, 0.5, map[string]string{}, []float32{1}, new(int64)} }
	v, was := fresh(), fresh()
	scramble(reflect.ValueOf(&v).Elem())
	x, w := reflect.ValueOf(v), reflect.ValueOf(was)
	for i := range x.NumField() {
		if reflect.DeepEqual(x.Field(i).Interface(), w.Field(i).Interface()) {
			t.Errorf("scramble left %s as it was", x.Type().Field(i).Name)
		}
	}
}

// check that each target profile run.sh writes loads, translate refuses one that doesnt, which fails every run of that target
func TestGroundTruthRunProfiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the e2e scripts run on macOS and Linux")
	}
	m := load(t)
	for _, target := range []string{"eks/standard", "eks/auto-mode", "gke/autopilot"} {
		body := `eval "$(sed -n '/^gt_profile() {/,/^}/p' ` + gtDir + `/run.sh)"; gt_aws_region=us-east-2 gt_gcp_zone=us-central1-a; cat "$(gt_profile ` + target + ` ` + t.TempDir() + `)"`
		b, err := exec.Command("bash", "-c", body).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", target, err, b)
		}
		if _, err := targetprofile.Parse(b, m); err != nil {
			t.Errorf("run.sh's profile for %s doesnt load: %v\n%s", target, err, b)
		}
	}
}

// gtRun is one translation a case's run makes
type gtRun struct {
	to      platform.Distribution
	src     Source
	feature string
	choice  string
	// answers are the case's answers made on every run, feature to option
	answers map[string]string
}

// familiesRead takes a case and gives back the families it covers that its translations read, sorted
func familiesRead(t *testing.T, c *compare.Case) []string {
	t.Helper()
	if c.Unscheduled != "" || c.Meaning == compare.MeaningSourceOnly || c.Translate == nil {
		return nil
	}
	var want []string
	for _, cv := range append(slices.Clone(c.Covers), c.Members...) {
		if strings.Contains(cv, "/") && !strings.Contains(cv, "*") && !slices.Contains(want, cv) {
			want = append(want, cv)
		}
	}
	if len(want) == 0 {
		return nil
	}
	sort.Strings(want)
	objs := gtObjects(t, c)
	runs := gtRuns(t, c)
	from := gtPlatforms[c.Source.Cloud]
	base, decisions := gtTranslate(objs, from, runs, gtLoad(t))
	again, _ := gtTranslate(objs, from, runs, gtLoad(t))
	if base != again {
		t.Fatalf("%s translates two ways from the same input, so what it reads cant be told", c.ID)
	}
	var out []string
	for _, f := range want {
		switch first, rest, _ := strings.Cut(f, "/"); first {
		case "handler":
			if _, ok := handlers[rest]; ok && slices.ContainsFunc(objs, func(o *unstructured.Unstructured) bool {
				return o.GroupVersionKind().Group+"/"+o.GetKind() == rest
			}) {
				out = append(out, f)
			}
		case "decision":
			if slices.ContainsFunc(decisions, func(d string) bool { return d == rest || strings.HasPrefix(d, rest+"/") }) {
				out = append(out, f)
			}
		case "keys":
			// a platform's table of keys is one for every location, so taking an entry away changes each location's family alike,
			// a key family is read only when a key of the manifest sits at that location and is the entry, and taking it away changes the translation
			if !gtKeyOnObjects(gtLoad(t), objs, f) {
				continue
			}
			fallthrough
		default:
			// a name a platform owns may be said again, in another list of its markers or in keys/, and translate reads any of them,
			// so the others are taken away first, and the family counts when it alone changes the translation
			without := func() *capability.Map {
				m := gtLoad(t)
				part := strings.Split(f, "/")
				switch {
				case first == "keys":
					gtOnlyMarkers(m, "")
				case part[1] == "markers":
					gtOnlyMarkers(m, part[2])
					m.Owned = map[platform.Distribution]capability.Owned{}
				}
				return m
			}
			// a family of neither kind has nothing else taken away, so its translation alone is the case's own
			alone := base
			if first == "keys" || strings.HasPrefix(rest, "markers/") {
				alone, _ = gtTranslate(objs, from, runs, without())
			}
			for _, change := range []bool{false, true} {
				m := without()
				if !perturb(m, f, change) {
					break
				}
				if got, _ := gtTranslate(objs, from, runs, m); got != alone {
					out = append(out, f)
					break
				}
			}
		}
	}
	return out
}

// gtMap is the capability map, read once, gtLoad gives back a copy of it, since a case reads it hundreds of times over
var gtMap = sync.OnceValues(capability.Load)

// gtLoad gives back a copy of the capability map that the caller may change, as load does, without reading it again
func gtLoad(t *testing.T) *capability.Map {
	t.Helper()
	m, err := gtMap()
	if err != nil {
		t.Fatal(err)
	}
	out := &capability.Map{}
	gtDeepCopy(reflect.ValueOf(out).Elem(), reflect.ValueOf(m).Elem())
	return out
}

// gtDeepCopy copies src into dst, every map, slice and pointer of it anew, an unexported field as it is, like a compiled pattern
func gtDeepCopy(dst, src reflect.Value) {
	switch src.Kind() {
	case reflect.Pointer:
		if !src.IsNil() {
			n := reflect.New(src.Elem().Type())
			gtDeepCopy(n.Elem(), src.Elem())
			dst.Set(n)
		}
	case reflect.Interface:
		if !src.IsNil() {
			n := reflect.New(src.Elem().Type()).Elem()
			gtDeepCopy(n, src.Elem())
			dst.Set(n)
		}
	case reflect.Struct:
		dst.Set(src)
		for i := range src.NumField() {
			if src.Type().Field(i).IsExported() {
				gtDeepCopy(dst.Field(i), src.Field(i))
			}
		}
	case reflect.Slice:
		if !src.IsNil() {
			n := reflect.MakeSlice(src.Type(), src.Len(), src.Len())
			for i := range src.Len() {
				gtDeepCopy(n.Index(i), src.Index(i))
			}
			dst.Set(n)
		}
	case reflect.Map:
		if !src.IsNil() {
			n := reflect.MakeMapWithSize(src.Type(), src.Len())
			for it := src.MapRange(); it.Next(); {
				k, e := reflect.New(src.Type().Key()).Elem(), reflect.New(src.Type().Elem()).Elem()
				gtDeepCopy(k, it.Key())
				gtDeepCopy(e, it.Value())
				n.SetMapIndex(k, e)
			}
			dst.Set(n)
		}
	default:
		dst.Set(src)
	}
}

// check that gtLoad's copy is the map load reads, and that changing it leaves the next copy as it was
func TestGroundTruthLoadCopies(t *testing.T) {
	a := gtLoad(t)
	if !reflect.DeepEqual(a, load(t)) {
		t.Fatal("gtLoad's copy isnt the map load reads")
	}
	if !perturb(a, "eks/translate/loadBalancer/class", true) {
		t.Fatal("no family eks/translate/loadBalancer/class to change")
	}
	if !reflect.DeepEqual(gtLoad(t), load(t)) {
		t.Error("changing one copy changed the next")
	}
}

// gtKeyOnObjects takes the map, the objects and a key family, keys/<platform>/<location>/<entry>, and tells if a key of the objects
// that platform owns sits at that location and is the entry, exactly, by its start, or by its domain's end
func gtKeyOnObjects(m *capability.Map, objs []*unstructured.Unstructured, family string) bool {
	p := strings.SplitN(family, "/", 4)
	if len(p) != 4 {
		return false
	}
	var in []capability.Object
	for _, o := range objs {
		in = append(in, capability.Object{Group: o.GroupVersionKind().Group, Kind: o.GetKind(), Content: o.Object})
	}
	defined := capability.DefinedIn(in)
	for _, o := range in {
		for _, f := range m.Findings(o, defined) {
			if f.Location.Name != p[2] || !slices.Contains(f.Owners, platform.Distribution(p[1])) {
				continue
			}
			dom, _, _ := strings.Cut(f.Key, "/")
			if f.Key == p[3] || strings.HasPrefix(f.Key, p[3]) || dom == p[3] || strings.HasSuffix(dom, "."+p[3]) {
				return true
			}
		}
	}
	return false
}

// gtOnlyMarkers empties every list of every platform's markers but the one of that name
func gtOnlyMarkers(m *capability.Map, name string) {
	for i := range m.Platforms {
		v := reflect.ValueOf(&m.Platforms[i].Markers).Elem()
		for j := range v.NumField() {
			if n, _, _ := strings.Cut(v.Type().Field(j).Tag.Get("json"), ","); n != name {
				v.Field(j).SetZero()
			}
		}
	}
}

// gtRunID is the run id the reads name namespaces with, so a case's {ns} is filled in as run.sh fills it in
const gtRunID = "reads"

// gtClusterScoped are the cluster-scoped kinds a case's manifest may hold, which setdrift export -n leaves out, pkg/collect/cluster.go
var gtClusterScoped = []string{"IngressClass", "IngressClassParams", "StorageClass", "VolumeSnapshotClass", "ClusterSecretStore", "PriorityClass",
	"ClusterRole", "ClusterRoleBinding", "CustomResourceDefinition", "Namespace", "PersistentVolume", "GatewayClass"}

// gtObjects takes a case and gives back its manifest's objects as run.sh's export of the case's namespace holds them
// the AWS Load Balancer Controller's webhook gives a LoadBalancer Service naming no class its own,
// kubernetes-sigs/aws-load-balancer-controller@v3.8.0 webhooks/core/service_mutator.go:42-51
func gtObjects(t *testing.T, c *compare.Case) []*unstructured.Unstructured {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(c.Dir, c.Source.Manifest))
	if err != nil {
		t.Fatal(err)
	}
	var out []*unstructured.Unstructured
	d := k8syaml.NewYAMLOrJSONDecoder(bytes.NewReader(b), 4096)
	for {
		o := map[string]any{}
		if err := d.Decode(&o); errors.Is(err, io.EOF) {
			return out
		} else if err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
		if len(o) == 0 {
			continue
		}
		u := &unstructured.Unstructured{Object: o}
		// run.sh exports the case's namespace alone, setdrift export -n, which skips cluster-scoped kinds,
		// so an IngressClass or StorageClass the manifest applies is never in what translate reads
		if slices.Contains(gtClusterScoped, u.GetKind()) {
			continue
		}
		u.SetNamespace(compare.Namespace(gtRunID, c.ID))
		kind, _, _ := unstructured.NestedString(o, "spec", "type")
		cls, _, _ := unstructured.NestedString(o, "spec", "loadBalancerClass")
		if c.Source.Cloud == "aws" && slices.Contains(c.Source.Needs, "lbc") && u.GetKind() == "Service" && kind == "LoadBalancer" && cls == "" {
			if err := unstructured.SetNestedField(o, "service.k8s.aws/nlb", "spec", "loadBalancerClass"); err != nil {
				t.Fatal(err)
			}
		}
		out = append(out, u)
	}
}

// gtRuns takes a case and gives back its translations as run.sh makes them, a variant target with the profile gt_profile writes
func gtRuns(t *testing.T, c *compare.Case) []gtRun {
	t.Helper()
	m := load(t)
	mode, file := "", ""
	for i := 0; i+1 < len(c.Translate.Args); i += 2 {
		switch c.Translate.Args[i] {
		case "--mode":
			mode = c.Translate.Args[i+1]
		case "--target-profile":
			file = c.Translate.Args[i+1]
		default:
			t.Fatalf("%s: translate flag %s isnt one this reads", c.ID, c.Translate.Args[i])
		}
	}
	var out []gtRun
	for _, r := range compare.Expand(c, gtRunID) {
		p, variant := compare.TargetPlatform(r.Target)
		run := gtRun{to: platform.Distribution(p), src: Source{Mode: mode}, feature: r.Feature, choice: r.Choice, answers: r.Answers}
		var profile []byte
		if file != "" {
			b, err := os.ReadFile(filepath.Join(c.Dir, file))
			if err != nil {
				t.Fatal(err)
			}
			profile = b
		} else if r.Target == "eks/standard" || r.Target == "eks/auto-mode" || r.Target == "gke/autopilot" {
			profile = fmt.Appendf(nil, "apiVersion: setdrift.io/v1alpha1\nkind: TargetProfile\nmetadata:\n  name: sd-gt-reads\ntarget:\n  platform: %s\n  variant: %s\n", p, variant)
		}
		if profile != nil {
			tp, err := targetprofile.Parse(profile, m)
			if err != nil {
				t.Fatalf("%s: %v", c.ID, err)
			}
			run.src.Profile = tp
		}
		out = append(out, run)
	}
	return out
}

// gtTranslate translates the runs, each with its decision answered as run.sh does, and gives back everything they made as one string
// and the features of the decisions asked
func gtTranslate(objs []*unstructured.Unstructured, from platform.Distribution, runs []gtRun, m *capability.Map) (out string, asked []string) {
	out, each := gtTranslateRuns(objs, from, runs, m)
	for _, a := range each {
		asked = append(asked, a...)
	}
	return out, asked
}

// gtTranslateRuns is gtTranslate with the features of the decisions each run asked, one list a run, in the runs' order
func gtTranslateRuns(objs []*unstructured.Unstructured, from platform.Distribution, runs []gtRun, m *capability.Map) (out string, asked [][]string) {
	asked = make([][]string, len(runs))
	var all []any
	// a map with a piece taken away may make translate panic, which is a read of it all the same
	defer func() {
		if p := recover(); p != nil {
			out = fmt.Sprintf("panic: %v", p)
		}
	}()
	for ri, run := range runs {
		var earlier []Decision
		choices := maps.Clone(run.answers)
		if run.feature != "" {
			if choices == nil {
				choices = map[string]string{}
			}
			choices[run.feature] = run.choice
		}
		// as run.sh does, each round makes the choices asked for the first time, until a round makes none, a choice can bring the next decision
		made := map[string]bool{}
		for range len(choices) + 1 {
			in := make([]*unstructured.Unstructured, len(objs))
			for i, o := range objs {
				in[i] = o.DeepCopy()
			}
			r, err := Translate(in, from, run.to, m, earlier, run.src)
			if err != nil {
				all = append(all, err.Error())
				break
			}
			all = append(all, r)
			earlier = slices.Clone(r.Decisions)
			fresh := false
			for i := range earlier {
				f := earlier[i].Feature
				if !slices.Contains(asked[ri], f) {
					asked[ri] = append(asked[ri], f)
				}
				if o, ok := choices[f]; ok {
					earlier[i].Choose = o
					fresh = fresh || !made[f]
					made[f] = true
				}
			}
			if !fresh {
				break
			}
		}
	}
	b, err := json.Marshal(all)
	if err != nil {
		return "unmarshalable: " + err.Error(), asked
	}
	return string(b), asked
}

// perturb takes a map and a family, named as completeness_test.go names it, and takes it out of the map, or with change set changes every value in it
// it gives back false when the map holds no such family
func perturb(m *capability.Map, family string, change bool) bool {
	p := strings.SplitN(family, "/", 4)
	switch {
	case p[0] == "keys" && len(p) == 4:
		return perturbKey(m, platform.Distribution(p[1]), p[2], p[3], change)
	case p[0] == "clouds" && len(p) > 1:
		for i := range m.Clouds {
			if m.Clouds[i].ID == p[1] {
				return perturbValue("clouds/"+p[1], reflect.ValueOf(&m.Clouds[i]).Elem(), family, change)
			}
		}
	}
	for i := range m.Platforms {
		if string(m.Platforms[i].Distribution) == p[0] {
			return perturbValue(p[0], reflect.ValueOf(&m.Platforms[i]).Elem(), family, change)
		}
	}
	return false
}

func perturbKey(m *capability.Map, d platform.Distribution, location, entry string, change bool) bool {
	o, ok := m.Owned[d]
	if !ok {
		return false
	}
	for _, l := range m.Locations.Locations {
		if l.Name != location {
			continue
		}
		var tb *capability.Table
		switch l.Owners {
		case "keys", "parent":
			tb = &o.Keys
		case "values":
			tb = &o.Values
		case "groups":
			tb = &o.Groups
		default:
			return false
		}
		found := false
		for _, list := range []*[]string{&tb.Exact, &tb.Prefixes, &tb.Suffixes} {
			if i := slices.Index(*list, entry); i >= 0 {
				found = true
				*list = slices.Delete(slices.Clone(*list), i, i+1)
				if change {
					*list = append(*list, entry+"~")
				}
			}
		}
		m.Owned[d] = o
		return found
	}
	return false
}

// perturbValue walks v the way completeness_test.go's walk names families, to the one named
func perturbValue(path string, v reflect.Value, family string, change bool) bool {
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return false
		}
		v = v.Elem()
	}
	if path == family {
		if change {
			scramble(v)
		} else {
			v.SetZero()
		}
		return true
	}
	if !strings.HasPrefix(family, path+"/") {
		return false
	}
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			sf := v.Type().Field(i)
			name, _, _ := strings.Cut(sf.Tag.Get("json"), ",")
			if !sf.IsExported() || name == "-" {
				continue
			}
			next := path
			if name != "" || !sf.Anonymous {
				if name == "" {
					name = sf.Name
				}
				next = path + "/" + name
			}
			if perturbValue(next, v.Field(i), family, change) {
				return true
			}
		}
	case reflect.Slice:
		for i := range v.Len() {
			item := path + "/" + gtItemKey(v.Index(i), i)
			if item == family && !change {
				v.Set(reflect.AppendSlice(v.Slice3(0, i, i), v.Slice(i+1, v.Len())))
				return true
			}
			if perturbValue(item, v.Index(i), family, change) {
				return true
			}
		}
	}
	return false
}

// gtItemKey is completeness_test.go's itemKey
func gtItemKey(v reflect.Value, i int) string {
	for v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	if v.Kind() == reflect.Struct {
		for _, f := range []string{"Name", "Tier", "Key", "Annotation", "Kind", "Group", "Family", "Class"} {
			if fv := v.FieldByName(f); fv.IsValid() && fv.Kind() == reflect.String && fv.String() != "" {
				return fv.String()
			}
		}
	}
	return strconv.Itoa(i)
}

// scramble changes every value under v
func scramble(v reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		// an exposure becomes the other one, since a value neither reads the same as external where external writes nothing
		switch v.String() {
		case Internal:
			v.SetString(External)
		case External:
			v.SetString(Internal)
		default:
			v.SetString(v.String() + "~")
		}
	case reflect.Bool:
		v.SetBool(!v.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(v.Int() + 1)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(v.Uint() + 1)
	// a float like a size's MemoryGi
	case reflect.Float32, reflect.Float64:
		v.SetFloat(v.Float() + 1)
	case reflect.Pointer:
		if !v.IsNil() {
			scramble(v.Elem())
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				scramble(v.Field(i))
			}
		}
	case reflect.Slice:
		for i := range v.Len() {
			scramble(v.Index(i))
		}
	case reflect.Map:
		if v.IsNil() {
			return
		}
		out := reflect.MakeMap(v.Type())
		// an empty table, like a platform writing nothing for external, gets an entry, so reading it shows
		if v.Len() == 0 && v.Type().Key().Kind() == reflect.String && v.Type().Elem().Kind() == reflect.String {
			out.SetMapIndex(reflect.ValueOf("acme.com/shop").Convert(v.Type().Key()), reflect.ValueOf("~").Convert(v.Type().Elem()))
		}
		for it := v.MapRange(); it.Next(); {
			k, e := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
			k.Set(it.Key())
			e.Set(it.Value())
			scramble(k)
			scramble(e)
			out.SetMapIndex(k, e)
		}
		v.Set(out)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

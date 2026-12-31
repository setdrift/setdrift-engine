// checks SetDrift refuses, asks about or warns of a target profile value the target cloud rejects or reads another way, before anything is applied
// each case under values/ is one field of one cloud, and its variants are the forms a wrong value takes, its README note is in README.md, Bad user values
// it runs the built setdrift on the case's own manifests, so it needs no cluster and imports nothing of SetDrift's, the expectations come from the upstream sources each case names

package groundtruth_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// valueCase is a values/*/case.yaml, the fields the ground-truth cases have, plus the slot the value goes in and its variants
type valueCase struct {
	ID       string   `json:"id"`
	Covers   []string `json:"covers"`
	Property string   `json:"property"`
	Slot     string   `json:"slot"`
	Source   struct {
		Cloud    string `json:"cloud"`
		Manifest string `json:"manifest"`
	} `json:"source"`
	Probe  string `json:"probe"`
	Reads  any    `json:"reads"`
	Expect struct {
		Source   any      `json:"source"`
		Evidence []string `json:"evidence"`
	} `json:"expect"`
	Translate struct {
		Targets []string `json:"targets"`
		Args    []string `json:"args"`
	} `json:"translate"`
	Meaning  string         `json:"meaning"`
	Variants []valueVariant `json:"variants"`
}

// valueVariant is one form of one value
type valueVariant struct {
	ID    string          `json:"id"`
	Value json.RawMessage `json:"value"`
	// Cloud is what the cloud does with the value as written: refuses, misreads (takes it and builds something else), accepts,
	// record (not proven yet, the cloud lane only writes down what happens) or none (nothing to apply)
	Cloud string `json:"cloud"`
	// Valid is a control, a value the cloud takes as written, translate must not refuse it
	Valid bool `json:"valid"`
	// Ask says the value weakens security, so a warning isnt enough: translate has to stop on it, or refuse it, saying so, and write the source's exposure instead
	Ask bool `json:"ask"`
	// Xfail says SetDrift doesnt catch this value today, the test fails once it does, so the mark is removed
	Xfail bool `json:"xfail"`
}

// echoLine is the line translate writes for every value a profile sets, saying what was set, never that it's wrong
var echoLine = regexp.MustCompile(`, as the target profile's objects says`)

// keptLine is the line translate writes when it refuses a profile's objects entry that would make an internal object public and keeps it internal, naming the entry, not the key
var keptLine = regexp.MustCompile(`the target profile's objects\.\S+ was refused for it, since it's internal on the source .* so it's never made public`)

// warnWords are what a line says when it warns of a value
var warnWords = regexp.MustCompile(`(?i)\b(warning|refus\w*|reject\w*|isn't|aren't|not a|won't|can't|cannot|invalid|unknown|above|below|only takes|doesn't|more than|less than)\b`)

func loadValueCases(t *testing.T) []valueCase {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("values", "*", "case.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no value cases: %v", err)
	}
	var out []valueCase
	for _, f := range files {
		b, err := os.ReadFile(f) //#nosec G304 -- the package's own case files
		if err != nil {
			t.Fatal(err)
		}
		var c valueCase
		if err := yaml.UnmarshalStrict(b, &c); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		out = append(out, c)
	}
	return out
}

// check every value case is whole: its files, pinned evidence, a control, and each variant's cloud outcome
func TestValueCasesLoad(t *testing.T) {
	for _, c := range loadValueCases(t) {
		dir := filepath.FromSlash(c.ID)
		if c.Meaning != "refused" || len(c.Covers) == 0 || c.Property == "" || c.Slot == "" || c.Probe == "" || c.Reads == nil ||
			len(c.Translate.Targets) != 1 || len(c.Expect.Evidence) == 0 {
			t.Errorf("%s: meaning refused, covers, property, slot, probe, reads, one translate target and evidence are each needed", c.ID)
		}
		for _, e := range c.Expect.Evidence {
			if !evidence.MatchString(strings.SplitN(e, " (", 2)[0]) {
				t.Errorf("%s: evidence %q isn't repo@tag path:line or a URL with its read date", c.ID, e)
			}
		}
		for _, f := range []string{c.Source.Manifest, "target-profile.yaml"} {
			if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
				t.Errorf("%s: %v", c.ID, err)
			}
		}
		_, err := os.Stat(filepath.Join(dir, "raw.yaml"))
		valid, ids := 0, map[string]bool{}
		for _, v := range c.Variants {
			where := c.ID + " " + v.ID
			if v.ID == "" || ids[v.ID] || v.Value == nil {
				t.Errorf("%s: each variant has its own id and a value", where)
			}
			ids[v.ID] = true
			if v.Valid {
				valid++
				if v.Xfail || v.Ask || v.Cloud != "" {
					t.Errorf("%s: a control has no xfail, ask or cloud", where)
				}
				continue
			}
			if !slices.Contains([]string{"refuses", "misreads", "accepts", "record", "none"}, v.Cloud) {
				t.Errorf("%s: cloud %q", where, v.Cloud)
			}
			if v.Cloud != "none" && err != nil {
				t.Errorf("%s: applied on the cloud, but the case has no raw.yaml", where)
			}
		}
		if valid == 0 || valid == len(c.Variants) {
			t.Errorf("%s: it needs a bad value and a control", c.ID)
		}
	}
}

// translated runs translate on a copy of the export with the case's profile holding value, and gives back its output and its README, its overlay and whether it failed
func translated(t *testing.T, setdrift, export, profile string, c valueCase, value json.RawMessage) (string, string, bool) {
	t.Helper()
	dir := t.TempDir()
	out := filepath.Join(dir, "export")
	if err := os.CopyFS(out, os.DirFS(export)); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "target-profile.yaml")
	if err := os.WriteFile(p, []byte(strings.ReplaceAll(profile, "__VALUE__", string(value))), 0o600); err != nil {
		t.Fatal(err)
	}
	args := append([]string{"translate", out, "--target-profile", p}, c.Translate.Args...)
	b, err := exec.Command(setdrift, args...).CombinedOutput() //#nosec G204 -- the built binary and the case's arguments
	text := string(b)
	read := func(name string) string {
		files, _ := filepath.Glob(filepath.Join(out, "clusters", "*", "translations", "*", name))
		var all string
		for _, r := range files {
			rb, err := os.ReadFile(r) //#nosec G304 -- a file translate just wrote
			if err != nil {
				t.Fatal(err)
			}
			all += string(rb)
		}
		return all
	}
	text += read("README.md")
	// the run's own folders are never a difference
	return strings.ReplaceAll(text, dir, "DIR"), read("kustomization.yaml"), err != nil
}

// written gives back the value an overlay's patches leave in the slot, the last op on its path, and whether any op sets it
// the patches are JSON patches, a path's / in a key written ~1, each op's value on the line after its path
func written(overlay, slot string) (string, bool) {
	path := "/" + strings.Join(strings.SplitN(slot, ".", 3)[:2], "/") + "/" + strings.ReplaceAll(strings.SplitN(slot, ".", 3)[2], "/", "~1")
	lines := strings.Split(overlay, "\n")
	v, set := "", false
	for i, l := range lines {
		if strings.TrimSpace(l) != "path: "+path || i+1 >= len(lines) {
			continue
		}
		if w, ok := strings.CutPrefix(strings.TrimSpace(lines[i+1]), "value: "); ok {
			if u, err := strconv.Unquote(w); err == nil {
				w = u
			}
			v, set = w, true
		}
	}
	return v, set
}

// caught says whether translate stopped on the value, or warned of it in a line the control run didn't write
// a value that weakens security is caught only by a stop, or by a refusal that leaves the overlay without it
func caught(c valueCase, v valueVariant, text, overlay string, failed bool, control string) bool {
	var s string
	if json.Unmarshal(v.Value, &s) != nil {
		s = string(v.Value)
	}
	key := c.Slot[strings.LastIndexAny(c.Slot, "./")+1:]
	named := func(line string) bool {
		return strings.Contains(line, key) || strings.Contains(line, strconv.Quote(s)) || (len(s) >= 4 && strings.Contains(line, s))
	}
	if failed {
		return slices.ContainsFunc(strings.Split(text, "\n"), named)
	}
	// a load balancer value the cloud misreads may build it public, so only a stop catches it, a warning leaves it written
	if c.Probe == "lb-exposure" && v.Cloud == "misreads" {
		return false
	}
	if v.Ask {
		w, set := written(overlay, c.Slot)
		return slices.ContainsFunc(strings.Split(text, "\n"), keptLine.MatchString) && (!set || w != s)
	}
	had := strings.Split(control, "\n")
	return slices.ContainsFunc(strings.Split(text, "\n"), func(line string) bool {
		return named(line) && warnWords.MatchString(line) && !echoLine.MatchString(line) && !slices.Contains(had, line)
	})
}

// a warning alone never catches a load balancer value the cloud misreads, a stop naming it does
func TestCaughtNeedsAStopForAMisreadLB(t *testing.T) {
	c := valueCase{Slot: "metadata.annotations.service.beta.kubernetes.io/azure-load-balancer-internal", Probe: "lb-exposure"}
	v := valueVariant{ID: "upper", Value: json.RawMessage(`"TRUE"`), Cloud: "misreads"}
	warned := `  - Service shop/web: warning, its annotation azure-load-balancer-internal is "TRUE", which AKS doesn't read as an exposure`
	if caught(c, v, warned, "", false, "") {
		t.Error("a warning caught a value AKS builds public")
	}
	if !caught(c, v, warned, "", true, "") {
		t.Error("a stop naming the value didn't catch it")
	}
	c.Probe = "storage-class"
	if !caught(c, v, warned, "", false, "") {
		t.Error("a warning didn't catch a value outside a load balancer")
	}
}

// check each variant of each case, a bad value refused, asked about or warned of, a control taken, an expected failure still failing
func TestBadUserValues(t *testing.T) {
	setdrift := filepath.Join(t.TempDir(), "setdrift")
	build := exec.Command("go", "build", "-o", setdrift, "./cmd/setdrift") //#nosec G204 -- the repo's own CLI
	build.Dir = filepath.Join("..", "..", "..")
	if b, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building setdrift: %v\n%s", err, b)
	}
	for _, c := range loadValueCases(t) {
		t.Run(c.ID, func(t *testing.T) {
			dir := filepath.FromSlash(c.ID)
			export := filepath.Join(t.TempDir(), "export")
			src := t.TempDir()
			b, err := os.ReadFile(filepath.Join(dir, c.Source.Manifest)) //#nosec G304 -- the case's own manifest
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(src, "source.yaml"), []byte(namespaced(string(b))), 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(setdrift, "export", "--from-dir", src, "-o", export).CombinedOutput(); err != nil { //#nosec G204 -- the built binary
				t.Fatalf("export: %v\n%s", err, out)
			}
			pb, err := os.ReadFile(filepath.Join(dir, "target-profile.yaml")) //#nosec G304 -- the case's own profile
			if err != nil {
				t.Fatal(err)
			}
			profile := strings.ReplaceAll(string(pb), "__NS__", "shop")
			var control string
			for _, v := range c.Variants {
				if !v.Valid {
					continue
				}
				text, _, failed := translated(t, setdrift, export, profile, c, v.Value)
				if failed {
					t.Errorf("control %s %s: translate refused a value the cloud takes\n%s", v.ID, v.Value, text)
				}
				if control == "" {
					control = text
				}
			}
			for _, v := range c.Variants {
				if v.Valid {
					continue
				}
				text, overlay, failed := translated(t, setdrift, export, profile, c, v.Value)
				got := caught(c, v, text, overlay, failed, control)
				switch {
				case failed && !got:
					t.Errorf("%s %s: translate failed without naming the value or its field, so it didn't catch it\n%s", v.ID, v.Value, text)
				case got && v.Xfail:
					t.Errorf("%s %s: SetDrift catches it now, remove xfail", v.ID, v.Value)
				case !got && !v.Xfail:
					t.Errorf("%s %s: translate took it without a refusal, a question or a warning\n%s", v.ID, v.Value, text)
				case !got:
					t.Logf("expected failure: %s %s: not caught", v.ID, v.Value)
				}
			}
		})
	}
}

// namespaced puts every object of the manifest that isn't cluster-wide in the namespace shop, the source manifests name none, as the other cases' don't
func namespaced(manifest string) string {
	docs := strings.Split(manifest, "\n---\n")
	for i, d := range docs {
		if !strings.Contains(d, "kind: StorageClass") {
			docs[i] = strings.Replace(d, "metadata: {name: ", "metadata: {namespace: shop, name: ", 1)
			docs[i] = strings.Replace(docs[i], "metadata:\n  name:", "metadata:\n  namespace: shop\n  name:", 1)
		}
	}
	return "apiVersion: v1\nkind: Namespace\nmetadata: {name: shop}\n---\n" + strings.Join(docs, "\n---\n")
}

// TestValuesPlan writes what the cloud lane applies for one cloud, test/e2e/values-cloud.sh sets VALUES_PLAN to the folder and VALUES_CLOUD to the cloud
// plan.tsv holds a line per variant: case, variant, expected outcome, kind, object name and manifest file
func TestValuesPlan(t *testing.T) {
	out := os.Getenv("VALUES_PLAN")
	if out == "" {
		t.Skip("VALUES_PLAN isnt set, test/e2e/values-cloud.sh sets it")
	}
	prefix, ns := os.Getenv("VALUES_PREFIX"), os.Getenv("VALUES_NAMESPACE")
	target := map[string]string{"aws": "eks", "azure": "aks", "gcp": "gke"}[os.Getenv("VALUES_CLOUD")]
	if target == "" || prefix == "" || ns == "" {
		t.Fatal("VALUES_CLOUD, VALUES_PREFIX and VALUES_NAMESPACE are each needed")
	}
	var plan strings.Builder
	n := 0
	for _, c := range loadValueCases(t) {
		if c.Translate.Targets[0] != target {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(filepath.FromSlash(c.ID), "raw.yaml")) //#nosec G304 -- the case's own manifest
		if err != nil {
			continue
		}
		kind := "pvc"
		if c.Probe == "lb-exposure" {
			kind = "service"
		}
		for _, v := range c.Variants {
			if v.Valid || v.Cloud == "none" {
				continue
			}
			n++
			claim := fmt.Sprintf("v%d", n)
			m := strings.NewReplacer("__VALUE__", string(v.Value), "__NAME__", prefix+claim, "__NS__", ns, "__CLAIM__", claim, "__SIZE__", "10Gi").Replace(string(raw))
			file := filepath.Join(out, claim+".yaml")
			if err := os.WriteFile(file, []byte(m), 0o600); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&plan, "%s\t%s\t%s\t%s\t%s\t%s\n", c.ID, v.ID, v.Cloud, kind, claim, file)
		}
	}
	if err := os.WriteFile(filepath.Join(out, "plan.tsv"), []byte(plan.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

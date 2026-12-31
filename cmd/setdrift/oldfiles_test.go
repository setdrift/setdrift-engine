// tests what this version does with files v0.6.1 wrote, as the security advisory asks users to scan them
// testdata/v061 holds files a v0.6.1 binary wrote: files/ from the manifests in input/, kind/ from a kind cluster those manifests were applied to,
// cluster/, aks/, eks/ and gke/ from the fake API server in fakeapi.py, and in profiles/ the target profile it wrote of each cloud's export
// every value in them is fake

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/internal/untrusted"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/verify"
)

// v061Fixtures holds the exports v0.6.1 wrote, each planted value in them swapped for a marker of its length, so no file in git holds one
// v061Root puts the values back in a copy before a test reads it
const v061Fixtures = "testdata/v061"

// v061Planted are the values v0.6.1 wrote, all fake, each built from two halves so no line here reads as a credential
// the index of each is its marker's, v061Marker, so the order is the one the fixtures were marked in
var v061Planted = []string{
	"Wq3nB8xK2mR7vL4p" + "T9sF6hJ1cY5aE0uZ",
	"k7Pq2Lm9Rv4Tn8Bw" + "3Js6Hd1Fy5Ga0Ec",
	"Mz4Rk8Tw2Qn7Vb3L" + "x9Pj6Hs1Dc5Fa0Gy",
	"Z3JlZXRpbmcgPSBUcjZXbjJLeDhN" + "cTRWcDdMejNCaDlKZjFTZDVHYzBOeQo=",
	"Hp5Ln9Xw3Rk7Tq2V" + "m8Bz4Js1Fd6Gc0Ay",
	"Kd8Vr3Nq7Wx2Lm6T" + "z9Bp4Hs1Fj5Gy0Ca",
	"Rb2Ym7Kx4Wq9Tn3V" + "z8Lp6Hd1Fs5Gc0Ja",
	"Ns6Tw1Qk8Xr4Vm9L" + "b2Pz7Hj3Fd5Gy0Ca",
	"6f1c2d4e-8a3b-" + "4c5d-9e7f-0a1b2c3d4e5f",
}

// v061Quoted is the token the fake API server quoted in the error it gave for Services, v0.6.1 kept the error in a LIST_FAILED finding
var v061Quoted = v061Planted[8]

// v061Marker gives the marker the fixtures hold for planted value i of n bytes, PLANTED and a letter for i, repeated to n, the same length so a protobuf's lengths still hold
func v061Marker(i, n int) string {
	return strings.Repeat("PLANTED"+string(rune('A'+i)), n/8+1)[:n]
}

// v061Root copies the fixtures into a temporary directory with each marker swapped back for its value, giving back the copy, so the files read as v0.6.1 wrote them
// commands that write into an export write into the copy
func v061Root(t *testing.T) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.WalkDir(v061Fixtures, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(v061Fixtures, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for i, v := range v061Planted {
			b = bytes.ReplaceAll(b, []byte(v061Marker(i, len(v))), []byte(v))
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

// v061Value is one class of value the advisory lists, as v0.6.1 kept it: the object it's in, as scan names it, and the text that must never be shown
type v061Value struct {
	// name is the input ConfigMap or CRD the value is in, empty for the error text
	name string
	// object is how scan names the object, like ConfigMap shop/neutral
	object string
	// shown are the strings no output may hold, the value and any encoding of it the file holds
	shown []string
}

// v061Values are the values the v0.6.1 exports kept, one for each class the advisory lists
var v061Values = []v061Value{
	{"neutral", "ConfigMap shop/neutral", []string{v061Planted[0]}},
	{"neutral-escaped", "ConfigMap shop/neutral-escaped", []string{v061Planted[1]}},
	{"neutral-json", "ConfigMap shop/neutral-json", []string{v061Planted[2]}},
	{"neutral-base64", "ConfigMap shop/neutral-base64", []string{"Tr6Wn2Kx8Mq4Vp7L" + "z3Bh9Jf1Sd5Gc0Ny", v061Planted[3]}},
	{"neutral-cert", "ConfigMap shop/neutral-cert", []string{v061Planted[4]}},
	{"escaped", "ConfigMap shop/escaped", []string{v061Planted[5]}},
	{"json-in-string", "ConfigMap shop/json-in-string", []string{v061Planted[6]}},
	{"widgets.acme.io", "CustomResourceDefinition widgets.acme.io", []string{v061Planted[7]}},
	{"", "", []string{v061Quoted}},
}

// v061Cloud are the values each cloud's export, aks/, eks/ and gke/, kept: in its workload identity annotations, escaped and as JSON in a string, and in a StorageClass parameter
var v061Cloud = []v061Value{
	{"orders", "Deployment shop/orders", []string{v061Planted[5]}},
	{"orders", "ServiceAccount shop/orders", []string{v061Planted[6]}},
	{"fast", "StorageClass fast", []string{v061Planted[6]}},
}

// v061Clouds are the exports of a cloud's cluster, each named for its platform
var v061Clouds = []string{"aks", "eks", "gke"}

// v061Kind are the values the kind/ export kept, every class but the error text, which only the fake API server gives
var v061Kind = v061Values[:len(v061Values)-1]

// v061Check takes the test and fails for each value this version's redactor doesn't recognize, judging each input object as scan does and the error text as untrusted.Snapshot does
// every class must be recognized, a class the redactor misses would be shown by every command, so the tests below check every class whatever this gives
func v061Check(t *testing.T, root string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "input", "configmaps.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	// going through each input document, judging it as scanObject does
	for _, doc := range strings.Split(string(b), "\n---\n") {
		var m map[string]any
		if err := yaml.Unmarshal([]byte(doc), &m); err != nil {
			t.Fatal(err)
		}
		name, _, _ := unstructured.NestedString(m, "metadata", "name")
		// invoking redact.Scan and metadataHits, its defined in snapshotscan.go
		found[name] = len(redact.Scan(m))+len(metadataHits(m)) > 0
	}
	for _, v := range v061Values {
		if v.name == "" {
			// invoking redact.Message, its defined in pkg/redact/message.go
			msg := "Internal error occurred: authorizer webhook rejected bearer token " + v061Quoted + " for this request"
			if redact.Message(msg) == msg {
				t.Errorf("redact.Message keeps the token in %q", msg)
			}
			continue
		}
		if !found[v.name] {
			t.Errorf("%s: this version's redactor doesn't recognize it", v.name)
		}
	}
}

// noV061Value takes the test, what a command printed and the values, and fails for each value the output holds
func noV061Value(t *testing.T, what, out string, values []v061Value) {
	t.Helper()
	for _, v := range values {
		for i, s := range v.shown {
			if strings.Contains(out, s) {
				t.Errorf("%s shows %s's value, form %d", what, orElse(v.name, "the error text"), i)
			}
		}
	}
}

// orElse gives back s, or otherwise when s is empty
func orElse(s, otherwise string) string {
	if s == "" {
		return otherwise
	}
	return s
}

// v061Snapshots gives back the snapshot files the v0.6.1 exports wrote, the .pb and the .json of each, of files/ and cluster/ when no export is named
func v061Snapshots(t *testing.T, root string, exports ...string) []string {
	t.Helper()
	if len(exports) == 0 {
		exports = []string{"files", "cluster"}
	}
	var out []string
	for _, export := range exports {
		m, err := filepath.Glob(filepath.Join(root, export, "snapshots", "*"))
		if err != nil || len(m) != 2 {
			t.Fatalf("%s: snapshots %v, %v; want a .pb and a .json", export, m, err)
		}
		out = append(out, m...)
	}
	return out
}

// check that snapshot scan lists each value v0.6.1 kept, in the manifest it wrote and in both snapshots, and never prints one
func TestV061Scan(t *testing.T) {
	root := v061Root(t)
	v061Check(t, root)
	stdout, stderr, err := runCmd(t, "snapshot", "scan", filepath.Join(root, "files"), filepath.Join(root, "cluster"))
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 1 {
		t.Fatalf("err = %v, want exit status 1; stderr %s", err, stderr)
	}
	for _, v := range v061Values {
		// checking if its listed in each file that holds it, the manifest and both snapshots, or both snapshots for the error text
		object, want := v.object, 3
		if v.name == "" {
			object, want = "findings[0].message", 2
		}
		if n := strings.Count(stdout, object); n < want {
			t.Errorf("%s listed %d times, want %d (the manifest and both snapshots):\n%s", orElse(v.name, "the error text"), n, want, stdout)
		}
	}
	noV061Value(t, "scan", stdout+stderr, v061Values)
	// checking the same of what v0.6.1 wrote from a real cluster, kind/, and of each cloud's export, every value listed in its manifest and both snapshots
	for _, c := range append([]v061Export{{"kind", v061Kind}}, v061CloudExports()...) {
		stdout, stderr, err := runCmd(t, "snapshot", "scan", filepath.Join(root, c.export))
		if !errors.As(err, &ee) || ee.code != 1 {
			t.Fatalf("%s: err = %v, want exit status 1; stderr %s", c.export, err, stderr)
		}
		for _, v := range c.values {
			if n := strings.Count(stdout, "  "+v.object+"  "); n < 3 {
				t.Errorf("%s: %s listed %d times, want 3 (the manifest and both snapshots):\n%s", c.export, v.object, n, stdout)
			}
		}
		noV061Value(t, "scan "+c.export, stdout+stderr, c.values)
	}
}

// v061Export is an export in testdata/v061, by its directory, and the values it kept
type v061Export struct {
	export string
	values []v061Value
}

// v061CloudExports gives back each cloud's export with the values it kept
func v061CloudExports() []v061Export {
	var out []v061Export
	for _, c := range v061Clouds {
		out = append(out, v061Export{c, v061Cloud})
	}
	return out
}

// check that snapshot json shows none of the values v0.6.1 kept in its snapshots, and still prints a snapshot
func TestV061SnapshotJSON(t *testing.T) {
	root := v061Root(t)
	v061Check(t, root)
	for _, f := range v061Snapshots(t, root, append([]string{"files", "cluster", "kind"}, v061Clouds...)...) {
		stdout, stderr, err := runCmd(t, "snapshot", "json", f)
		if err != nil {
			t.Fatalf("%s: %v, stderr %s", f, err, stderr)
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(stdout), &doc); err != nil || doc["resources"] == nil {
			t.Errorf("%s: output isn't a snapshot: %v", f, err)
		}
		noV061Value(t, "snapshot json "+filepath.Base(f), stdout+stderr, append(slices.Clone(v061Values), v061Cloud...))
	}
}

// check that diff shows none of the values v0.6.1 kept, in any format, comparing its snapshots with its export, with each other, and with manifests whose values changed
func TestV061Diff(t *testing.T) {
	root := v061Root(t)
	v061Check(t, root)
	snaps := v061Snapshots(t, root)
	// changed is the input with every planted value swapped for another, so each differs between the sides
	changed := t.TempDir()
	b, err := os.ReadFile(filepath.Join(root, "input", "configmaps.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	other := string(b)
	for _, v := range v061Values {
		for _, s := range v.shown {
			other = strings.ReplaceAll(other, s, reverse(s))
		}
	}
	if err := os.WriteFile(filepath.Join(changed, "configmaps.yaml"), []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	export := filepath.Join(root, "files", "clusters", "shop")
	pairs := [][2]string{{snaps[0], export}, {snaps[1], export}, {snaps[0], snaps[1]}, {snaps[0], changed}, {snaps[1], changed}, {snaps[2], snaps[0]}, {snaps[3], snaps[1]}}
	for _, p := range pairs {
		for _, format := range []string{"text", "json", "sarif"} {
			stdout, stderr, err := runCmd(t, "diff", p[0], p[1], "--format", format)
			if err != nil {
				t.Fatalf("diff %s %s --format %s: %v, stderr %s", p[0], p[1], format, err, stderr)
			}
			noV061Value(t, "diff "+filepath.Base(p[0])+" "+filepath.Base(p[1])+" "+format, stdout+stderr, v061Values)
			// the changed values are of the same classes, so none of them is shown either
			for _, v := range v061Values {
				for _, s := range v.shown {
					if strings.Contains(stdout+stderr, reverse(s)) {
						t.Errorf("diff %s %s %s shows %s's changed value", p[0], p[1], format, orElse(v.name, "the error text"))
					}
				}
			}
		}
	}
}

// reverse gives back s backwards
func reverse(s string) string {
	r := []rune(s)
	for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
		r[i], r[j] = r[j], r[i]
	}
	return string(r)
}

// v061Cluster is a cluster verify checks the v0.6.1 export against, each object live with other values, and the dry-run of one rejected with an error quoting the token
type v061Cluster struct {
	live    map[string]*unstructured.Unstructured
	applied *int
}

// Get gives back the live object by name, or not found
func (c v061Cluster) Get(_ context.Context, _ schema.GroupVersionResource, _, name string) (*unstructured.Unstructured, error) {
	if o, ok := c.live[name]; ok {
		return o.DeepCopy(), nil
	}
	return nil, apierrors.NewNotFound(schema.GroupResource{}, name)
}

// DryRunApply gives back the object as the export has it, as an apply would leave it, but for the neutral ConfigMap, whose apply is rejected quoting the token
func (c v061Cluster) DryRunApply(_ context.Context, _ schema.GroupVersionResource, obj *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	if c.applied != nil {
		*c.applied++
	}
	if obj.GetName() == "neutral" {
		return nil, apierrors.NewInternalError(errors.New("authorizer webhook rejected bearer token " + v061Quoted + " for this request"))
	}
	out := obj.DeepCopy()
	out.SetResourceVersion("2")
	return out, nil
}

// check that verify refuses an export v0.6.1 wrote with a value in it, through the command and through DryRunVerifier, so none of its objects is dry-run applied, sent or printed
// the cluster is a fake API server that records each request, a refused export sends it only discovery's reads
func TestV061Verify(t *testing.T) {
	root := v061Root(t)
	v061Check(t, root)
	export := filepath.Join(root, "files", "clusters", "shop")
	var mu sync.Mutex
	var sent []string
	mux := http.NewServeMux()
	serve := func(path string, body any) {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(body)
		})
	}
	serve("/version", map[string]string{"gitVersion": "v1.31.0"})
	serve("/api", metav1.APIVersions{Versions: []string{"v1"}})
	serve("/apis", metav1.APIGroupList{})
	serve("/api/v1", metav1.APIResourceList{GroupVersion: "v1", APIResources: []metav1.APIResource{
		{Name: "configmaps", Kind: "ConfigMap", Namespaced: true, Verbs: []string{"get", "list", "patch"}},
		{Name: "namespaces", Kind: "Namespace", Verbs: []string{"get", "list"}},
	}})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		sent = append(sent, r.Method+" "+r.URL.String()+" "+string(body))
		mu.Unlock()
		if h, p := mux.Handler(r); p == r.URL.Path {
			h.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: "Failure", Reason: metav1.StatusReasonNotFound, Code: http.StatusNotFound})
	}))
	t.Cleanup(s.Close)
	kubeconfig := filepath.Join(t.TempDir(), "config")
	cfg := "apiVersion: v1\nkind: Config\nclusters: [{name: shop, cluster: {server: " + s.URL + "}}]\nusers: [{name: shop, user: {}}]\ncontexts: [{name: shop, context: {cluster: shop, user: shop}}]\ncurrent-context: shop\n"
	if err := os.WriteFile(kubeconfig, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", kubeconfig)
	reportDir := t.TempDir()
	stdout, stderr, err := runCmd(t, "verify", export, "-o", reportDir)
	if err == nil || !strings.Contains(redact.Scrub(err), "none of it is sent to the cluster") {
		t.Fatalf("err = %v, want verify to refuse the export\n%s\n%s", err, stdout, stderr)
	}
	mu.Lock()
	requests := strings.Join(sent, "\n")
	mu.Unlock()
	// checking if any request was more than a read, a dry-run apply is a PATCH
	for _, r := range sent {
		if !strings.HasPrefix(r, "GET ") || strings.Contains(r, "dryRun") {
			t.Errorf("verify sent %q, want only reads before it refuses", strings.SplitN(r, " ", 3)[:2])
		}
	}
	written := ""
	_ = filepath.WalkDir(reportDir, func(p string, d fs.DirEntry, _ error) error {
		if d != nil && !d.IsDir() {
			b, _ := os.ReadFile(p)
			written += string(b)
		}
		return nil
	})
	noV061Value(t, "verify", stdout+stderr+redact.Scrub(err)+requests+written, v061Values)
	// invoking DryRunVerifier.Verify directly too, for a caller that skips the command, its defined in pkg/verify/dryrun.go
	m := meta.NewDefaultRESTMapper(nil)
	m.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	m.Add(schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"}, meta.RESTScopeRoot)
	applied := 0
	cluster := v061Cluster{live: map[string]*unstructured.Unstructured{}, applied: &applied}
	if report, err := (verify.DryRunVerifier{Cluster: cluster, Mapper: m}).Verify(context.Background(), export); err == nil || report != nil || applied != 0 {
		t.Errorf("Verify gave %+v, %v after %d dry-run applies, want the export refused before any", report, err, applied)
	}
}

// check that translate shows none of the values v0.6.1 kept, in what it prints and in every file it writes, its notes, decisions and README
// each cloud's export is translated to the other two: its workload identity annotations and StorageClass parameter aren't what the target takes, so translating quotes or moves them
// the exports of files/ and kind/ come from no cloud
func TestV061Translate(t *testing.T) {
	root := v061Root(t)
	v061Check(t, root)
	cases := []struct {
		export, to string
		values     []v061Value
	}{
		{"files", "aks", v061Values},
		{"files", "eks", v061Values},
		{"kind", "gke", v061Kind},
	}
	for _, from := range v061Clouds {
		for _, to := range v061Clouds {
			if to != from {
				cases = append(cases, struct {
					export, to string
					values     []v061Value
				}{from, to, v061Cloud})
			}
		}
	}
	for _, c := range cases {
		// a fresh copy for each, as translate writes into the export
		export := filepath.Join(v061Root(t), c.export)
		what := "translate " + c.export + " --to " + c.to
		stdout, stderr, err := runCmd(t, "translate", filepath.Join(export, "clusters", "shop"), "--to", c.to)
		// checking if it stopped for decisions, if so choosing each one's first option, as a user would, and translating again
		if err != nil && strings.Contains(err.Error(), "decisions needed") {
			noV061Value(t, what+", stopped for decisions", stdout+stderr, c.values)
			chooseFirst(t, filepath.Join(export, "clusters", "shop"))
			stdout, stderr, err = runCmd(t, "translate", filepath.Join(export, "clusters", "shop"), "--to", c.to)
		}
		if err != nil {
			t.Fatalf("%s: %v, stderr %s", what, err, stderr)
		}
		noV061Value(t, what, stdout+stderr, c.values)
		// checking each file the translation wrote
		written, err := filepath.Glob(filepath.Join(export, "clusters", "shop", "translations", "*"))
		if err != nil || len(written) == 0 {
			t.Fatalf("%s: no translation written: %v", what, err)
		}
		err = filepath.WalkDir(written[0], func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(p)
			noV061Value(t, what+" "+filepath.Base(p), string(b), c.values)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		// comparing through the translation, the export's snapshot against what the translation builds, written out as manifests, base values and all
		pbs, _ := filepath.Glob(filepath.Join(export, "snapshots", "*.pb"))
		if len(pbs) != 1 {
			t.Fatalf("%s: snapshots %v", what, pbs)
		}
		cluster := filepath.Join(export, "clusters", "shop")
		// invoking verify.Build for the objects the translation applies, its defined in pkg/verify/dryrun.go
		built, err := verify.Build(cluster, written[0])
		if err != nil {
			t.Fatal(err)
		}
		target := t.TempDir()
		for i, o := range built {
			b, err := yaml.Marshal(o.Object)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(target, fmt.Sprintf("%02d.yaml", i)), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// checking if the manifests hold a value, so the diff has one to hide
		var held strings.Builder
		for _, o := range built {
			b, _ := yaml.Marshal(o.Object)
			held.Write(b)
		}
		if !slices.ContainsFunc(c.values, func(v v061Value) bool {
			return slices.ContainsFunc(v.shown, func(s string) bool { return strings.Contains(held.String(), s) })
		}) {
			t.Fatalf("%s: the translation's manifests hold no value, so diff has none to hide", what)
		}
		for _, format := range []string{"text", "json", "sarif"} {
			stdout, stderr, err := runCmd(t, "diff", pbs[0], target, "--translation-dir", written[0], "--format", format)
			if err != nil {
				t.Fatalf("%s, diff --translation-dir --format %s: %v, stderr %s", what, format, err, stderr)
			}
			noV061Value(t, what+", diff --translation-dir --format "+format, stdout+stderr, c.values)
		}
	}
}

// check that target-profile shows none of the values v0.6.1 kept, for every export, for its own platform and each other, and that translate --target-profile shows none of those in a profile v0.6.1 wrote
// a cloud's profile for its own platform reads the StorageClass parameter, so its refused, naming the parameter, a profile for another platform reads none of the export's objects
func TestV061TargetProfile(t *testing.T) {
	root := v061Root(t)
	v061Check(t, root)
	all := append(slices.Clone(v061Values), v061Cloud...)
	for _, export := range append([]string{"files", "cluster", "kind"}, v061Clouds...) {
		for _, to := range append([]string{""}, v061Clouds...) {
			what := "target-profile " + export + " --platform " + orElse(to, "(its own)")
			out := filepath.Join(t.TempDir(), "profile.yaml")
			args := []string{"target-profile", filepath.Join(root, export, "clusters", "shop"), "-o", out}
			if to != "" {
				args = append(args, "--platform", to)
			}
			stdout, stderr, err := runCmd(t, args...)
			written, _ := os.ReadFile(out)
			noV061Value(t, what, stdout+stderr+fmt.Sprint(err)+redact.Scrub(err)+string(written), all)
			// checking if its a cloud's export for its own platform, if so it read the parameter and refused it
			if slices.Contains(v061Clouds, export) && (to == "" || to == export) {
				if err == nil || !strings.Contains(err.Error(), "StorageClass/fast.set.parameters.acme.io/settings") || len(written) != 0 {
					t.Errorf("%s: err = %v, %d bytes written; want the parameter refused and nothing written", what, err, len(written))
				}
			}
		}
	}
	// translating each other cloud's export with the profile v0.6.1 wrote of a cloud, the value in it is refused before anything is written
	for _, profile := range v061Clouds {
		for _, export := range v061Clouds {
			if export == profile {
				continue
			}
			what := "translate " + export + " --target-profile profiles/" + profile + ".yaml"
			cluster := filepath.Join(v061Root(t), export, "clusters", "shop")
			stdout, stderr, err := runCmd(t, "translate", cluster, "--target-profile", filepath.Join(root, "profiles", profile+".yaml"))
			if err == nil || !strings.Contains(err.Error(), "looks like a secret value") {
				t.Errorf("%s: err = %v, want the profile refused", what, err)
			}
			noV061Value(t, what, stdout+stderr+fmt.Sprint(err)+redact.Scrub(err), all)
			if m, _ := filepath.Glob(filepath.Join(cluster, "translations", "*")); len(m) != 0 {
				t.Errorf("%s: wrote %v, want nothing", what, m)
			}
		}
	}
}

// v061Readers names, for each command and each flag that takes a path, the test above that runs it on files v0.6.1 wrote, or why it reads none
// a flag is listed as the command and the flag, like setdrift diff --translation-dir
var v061Readers = map[string]string{
	"setdrift diff":                       "TestV061Diff",
	"setdrift diff --translation-dir":     "TestV061Translate",
	"setdrift snapshot json":              "TestV061SnapshotJSON",
	"setdrift snapshot scan":              "TestV061Scan",
	"setdrift target-profile":             "TestV061TargetProfile",
	"setdrift translate":                  "TestV061Translate",
	"setdrift translate --target-profile": "TestV061TargetProfile",
	"setdrift verify":                     "TestV061Verify",
	"setdrift export":                     "exempt: reads a cluster",
	"setdrift export --from-dir":          "TestV061ExportFromDir",
	"setdrift export --helm-repos":        "exempt: a file the user writes, naming chart repositories",
	"setdrift helm-postrender":            "exempt: reads what helm renders, on standard input",
	"setdrift help":                       "exempt: takes a command's name",
	"setdrift version":                    "exempt: takes no path",
	"setdrift diff --kubeconfig":          "exempt: a kubeconfig",
	"setdrift export --kubeconfig":        "exempt: a kubeconfig",
	"setdrift verify --kubeconfig":        "exempt: a kubeconfig",
	"setdrift export --output":            "exempt: written, not read",
	"setdrift export --snapshot":          "exempt: written, not read",
	"setdrift export --snapshot-json":     "exempt: written, not read",
	"setdrift target-profile --output":    "exempt: written, not read",
	"setdrift verify --output":            "exempt: written, not read",
	"setdrift verify --set":               "exempt: names one of the export's sets, its directory read with the export",
	"setdrift target-profile --name":      "exempt: names the profile",
}

// pathWords matches a flag's usage that names a file, directory or path
var pathWords = regexp.MustCompile(`(?i)\b(file|directory|dir|path)\b`)

// check that every command, and every flag that takes a path, has a row in v061Readers, a test here that reads files v0.6.1 wrote with it or a reason it reads none, so a new reader of old files can't be missed
// a row whose command or test is gone fails too
func TestV061EveryReader(t *testing.T) {
	// reading the names of this package's tests, from its test files
	tests := map[string]bool{}
	files, _ := filepath.Glob("*_test.go")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			if name, ok := strings.CutPrefix(line, "func Test"); ok {
				tests["Test"+name[:strings.IndexByte(name, '(')]] = true
			}
		}
	}
	seen := map[string]bool{}
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if c.Runnable() {
			seen[c.CommandPath()] = true
		}
		c.LocalFlags().VisitAll(func(f *pflag.Flag) {
			// checking if the flag takes a path, a string whose usage names a file, directory or path
			if f.Value.Type() == "string" && pathWords.MatchString(f.Usage) {
				seen[c.CommandPath()+" --"+f.Name] = true
			}
		})
		for _, s := range c.Commands() {
			walk(s)
		}
	}
	walk(newRootCmd())
	for k := range seen {
		row, ok := v061Readers[k]
		switch {
		case !ok:
			t.Errorf("%s has no row in v061Readers: name the test that runs it on files v0.6.1 wrote, or why it reads none", k)
		case !strings.HasPrefix(row, "exempt: ") && !tests[row]:
			t.Errorf("%s: its row names %s, which isn't a test here", k, row)
		}
	}
	for k := range v061Readers {
		if !seen[k] {
			t.Errorf("v061Readers has a row for %s, which isn't a command or a flag that takes a path", k)
		}
	}
}

// check that export --from-dir on an export v0.6.1 wrote, of files and of a kind cluster, writes none of the values it kept, in any file, and that what it writes scans clean
func TestV061ExportFromDir(t *testing.T) {
	root := v061Root(t)
	v061Check(t, root)
	for _, c := range []v061Export{{"files", v061Kind}, {"kind", v061Kind}} {
		out := filepath.Join(t.TempDir(), "out")
		stdout, stderr, err := runCmd(t, "export", "--from-dir", filepath.Join(root, c.export, "clusters", "shop"), "--cluster-name", "shop", "-o", out)
		if err != nil {
			t.Fatalf("export --from-dir %s: %v, stderr %s", c.export, err, stderr)
		}
		what := "export --from-dir " + c.export
		noV061Value(t, what, stdout+stderr, c.values)
		n := 0
		err = filepath.WalkDir(out, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			n++
			b, err := os.ReadFile(p)
			noV061Value(t, what+" "+filepath.Base(p), string(b), c.values)
			return err
		})
		if err != nil || n == 0 {
			t.Fatalf("%s: %d files written, %v", what, n, err)
		}
		// invoking snapshot scan on what it wrote, the export and its snapshots, it finds nothing
		stdout, stderr, err = runCmd(t, "snapshot", "scan", out)
		noV061Value(t, what+", scan", stdout+stderr, c.values)
		if err != nil || !strings.Contains(stderr, "nothing found in what was read") {
			t.Errorf("%s: scan of what it wrote: %v\n%s\n%s", what, err, stdout, stderr)
		}
	}
}

// chooseFirst takes the test and an export's cluster directory, and sets each undecided feature in its translation's decisions file to the feature's first option
func chooseFirst(t *testing.T, cluster string) {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(cluster, "translations", "*", "translate-decisions.yaml"))
	if len(files) != 1 {
		t.Fatalf("decisions files %v, want one", files)
	}
	b, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var decisions []map[string]any
	if err := yaml.Unmarshal(b, &decisions); err != nil {
		t.Fatal(err)
	}
	for _, d := range decisions {
		options, _ := d["options"].([]any)
		if d["choose"] == "" && d["default"] == nil && len(options) > 0 {
			d["choose"] = options[0]
		}
	}
	if b, err = yaml.Marshal(decisions); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files[0], b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// check that a file whose name holds a token is listed with the token replaced, in the hits and in what was skipped
func TestSnapshotScanTokenInFileName(t *testing.T) {
	dir := t.TempDir()
	token := "ghp_" + "Zq8xR4mT2vB7nK1pW9sL3dF6hJ0cY5aE8uQi"
	body := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop}\ndata:\n  app.env: |\n    DB_PASS=Hunter2Hunter2\n"
	if err := os.MkdirAll(filepath.Join(dir, token), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, token, "app.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, token+".bin"), []byte{0, 1, 2}, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, _ := runCmd(t, "snapshot", "scan", dir)
	if strings.Contains(stdout+stderr, token) {
		t.Errorf("the output shows the token in a file name:\n%s\n%s", stdout, stderr)
	}
	// checking if the hit and the skipped file are still listed, by the rest of their paths
	if !strings.Contains(stdout, filepath.Join(redact.Placeholder, "app.yaml")) || !strings.Contains(stderr, "1 path skipped") {
		t.Errorf("stdout %s\nstderr %s", stdout, stderr)
	}
}

// check that a file scan runs out of time on is an error, not a clean file, whether it was named or under a directory
func TestSnapshotScanFileBudget(t *testing.T) {
	old := untrusted.Budget
	untrusted.Budget = 0
	t.Cleanup(func() { untrusted.Budget = old })
	dir := t.TempDir()
	body := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop}\ndata:\n  app.env: |\n    DB_PASS=Hunter2Hunter2\n"
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, arg := range []string{dir, filepath.Join(dir, "app.yaml")} {
		_, stderr, err := runCmd(t, "snapshot", "scan", arg)
		if err == nil || !strings.Contains(err.Error(), "wasn't checked and could hold a credential") || strings.Contains(stderr, "nothing found") {
			t.Errorf("%s: err = %v, stderr %s; want the file not checked", arg, err, stderr)
		}
	}
}

// check that diff and snapshot json show nothing of a snapshot they run out of time judging
func TestFileBudgetRefuses(t *testing.T) {
	old := untrusted.Budget
	untrusted.Budget = 0
	t.Cleanup(func() { untrusted.Budget = old })
	snaps := v061Snapshots(t, v061Root(t))
	for _, args := range [][]string{{"snapshot", "json", snaps[0]}, {"diff", snaps[0], snaps[2]}} {
		stdout, _, err := runCmd(t, args...)
		if err == nil || !strings.Contains(err.Error(), "none of it is shown") || stdout != "" {
			t.Errorf("%v: err = %v, stdout %q; want a refusal and nothing shown", args, err, stdout)
		}
	}
}

// check that a credential in a file's name is hidden in every path and link error an error's chain holds, not only the first, and the rest of each path still shown
func TestHidePathsChain(t *testing.T) {
	token := "ghp_" + "Zq8xR4mT2vB7nK1pW9sL3dF6hJ0cY5aE8uQi"
	err := fmt.Errorf("first: %w, then: %w",
		&fs.PathError{Op: "open", Path: filepath.Join("/srv", token, "app.yaml"), Err: fs.ErrNotExist},
		fmt.Errorf("wrapped: %w", &os.LinkError{Op: "symlink", Old: filepath.Join("/srv", token), New: filepath.Join("/opt", token, "link"), Err: fs.ErrExist}))
	got := redact.Scrub(hidePaths(err))
	if strings.Contains(got, token) || strings.Count(got, redact.Placeholder) != 3 || !strings.Contains(got, "app.yaml") || !strings.Contains(got, "link") {
		t.Errorf("hidePaths gave %q, want each name holding the token hidden and the rest shown", got)
	}
	// checking a root path scan can't stat, through the command
	_, stderr, cerr := runCmd(t, "snapshot", "scan", filepath.Join(t.TempDir(), token, "missing.yaml"))
	if cerr == nil || strings.Contains(stderr+cerr.Error()+redact.Scrub(cerr), token) {
		t.Errorf("err = %v, stderr %s; want an error without the token", cerr, stderr)
	}
}

// check that an error whose token Scrub hides by itself isnt taken for one with nothing to hide, which would keep the token in it
func TestNothingHiddenScrubbedToken(t *testing.T) {
	token := "ghp_" + "Zq8xR4mT2vB7nK1pW9sL3dF6hJ0cY5aE8uQi"
	err := fmt.Errorf("reading key %s: not found", token)
	hide := func(s string) string { return strings.ReplaceAll(s, token, redact.Placeholder) }
	if nothingHidden(err, hide(redact.ScrubHiding(err, hide)), hide) {
		t.Error("an error holding the token is taken for one with nothing hidden")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

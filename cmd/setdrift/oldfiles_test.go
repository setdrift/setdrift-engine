// tests what this version does with files v0.6.1 wrote, as the security advisory asks users to scan them
// testdata/v061 holds exports a v0.6.1 binary wrote: files/ from the manifests in input/, cluster/ and aks/ from the fake API server in fakeapi.py
// every value in them is fake

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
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

// v061AKS are the values the AKS export in aks/ kept, in Azure Workload Identity's token expiration annotations, escaped and as JSON in a string
var v061AKS = []v061Value{
	{"orders", "Deployment shop/orders", []string{v061Planted[5]}},
	{"orders", "ServiceAccount shop/orders", []string{v061Planted[6]}},
}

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
		for _, s := range v.shown {
			if strings.Contains(out, s) {
				t.Errorf("%s shows %s's value %s", what, orElse(v.name, "the error text"), s)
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

// v061Snapshots gives back the snapshot files the v0.6.1 exports wrote, the .pb and the .json of each
func v061Snapshots(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	for _, export := range []string{"files", "cluster"} {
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
}

// check that snapshot json shows none of the values v0.6.1 kept in its snapshots, and still prints a snapshot
func TestV061SnapshotJSON(t *testing.T) {
	root := v061Root(t)
	v061Check(t, root)
	for _, f := range v061Snapshots(t, root) {
		stdout, stderr, err := runCmd(t, "snapshot", "json", f)
		if err != nil {
			t.Fatalf("%s: %v, stderr %s", f, err, stderr)
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(stdout), &doc); err != nil || doc["resources"] == nil {
			t.Errorf("%s: output isn't a snapshot: %v", f, err)
		}
		noV061Value(t, "snapshot json "+filepath.Base(f), stdout+stderr, v061Values)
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
	live map[string]*unstructured.Unstructured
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
	if obj.GetName() == "neutral" {
		return nil, apierrors.NewInternalError(errors.New("authorizer webhook rejected bearer token " + v061Quoted + " for this request"))
	}
	out := obj.DeepCopy()
	out.SetResourceVersion("2")
	return out, nil
}

// check that verify shows none of the values v0.6.1 kept in its export, in the terminal, the report and its JSON, when every one differs from the cluster's
func TestV061Verify(t *testing.T) {
	root := v061Root(t)
	v061Check(t, root)
	export := filepath.Join(root, "files", "clusters", "shop")
	// invoking verify.Build for the objects the export applies, its defined in pkg/verify/dryrun.go
	objs, err := verify.Build(export, export)
	if err != nil {
		t.Fatal(err)
	}
	live := map[string]*unstructured.Unstructured{}
	// the live objects hold other values everywhere the export holds one, so each field differs
	for _, o := range objs {
		l := o.DeepCopy()
		l.SetResourceVersion("1")
		if data, ok := l.Object["data"].(map[string]any); ok {
			for k := range data {
				data[k] = "other"
			}
		}
		if len(l.GetAnnotations()) > 0 {
			l.SetAnnotations(map[string]string{"acme.io/cfg": "other"})
		}
		live[o.GetName()] = l
	}
	m := meta.NewDefaultRESTMapper(nil)
	m.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	m.Add(schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"}, meta.RESTScopeRoot)
	report, err := verify.DryRunVerifier{Cluster: v061Cluster{live: live}, Mapper: m}.Verify(context.Background(), export)
	if err != nil {
		t.Fatal(err)
	}
	// checking if the fields differ, so a value would be printed if it werent hidden
	if len(report.Diffs) < 2 {
		t.Fatalf("diffs %+v, want each object changed", report.Diffs)
	}
	d := verifyDocument{Cluster: "shop", Report: *report}
	var b bytes.Buffer
	// invoking printVerify and verifyMarkdown, theyre defined in verifyreport.go
	printVerify(&b, d, export, "shop")
	j, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	noV061Value(t, "verify", b.String()+string(verifyMarkdown(d))+string(j), v061Values)
}

// check that translate shows none of the values v0.6.1 kept, in what it prints and in every file it writes, its notes, decisions and README
// the AKS export's token expiration annotations aren't numbers, so translating off AKS quotes them in a note, the export of files/ comes from no known cloud
func TestV061Translate(t *testing.T) {
	root := v061Root(t)
	v061Check(t, root)
	for _, c := range []struct {
		export, to string
		values     []v061Value
	}{
		{"aks", "eks", v061AKS},
		{"aks", "gke", v061AKS},
		{"files", "aks", v061Values},
		{"files", "eks", v061Values},
	} {
		// a fresh copy for each, as translate writes into the export
		export := filepath.Join(v061Root(t), c.export)
		stdout, stderr, err := runCmd(t, "translate", filepath.Join(export, "clusters", "shop"), "--to", c.to)
		if err != nil {
			t.Fatalf("%s to %s: %v, stderr %s", c.export, c.to, err, stderr)
		}
		what := "translate " + c.export + " --to " + c.to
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

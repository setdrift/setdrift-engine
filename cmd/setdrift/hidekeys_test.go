// tests end to end that no key that looks like a secret is shown in anything SetDrift writes, export, translate, target-profile, diff and verify, what each prints and every file each writes
// the only places the key is written as it is are the objects themselves and the patch ops that remove or rename it, listed in keyCarriers

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
	"weak"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/verify"
)

// plantedPart is a random-looking, made-up key part, every key below holds it, so finding it anywhere is finding a key shown
// livePart is another, for keys only the live cluster has, sharing no part with plantedPart, so only the live object's keys can hide it
// each is built in two parts so secret scanners dont flag this file
const (
	plantedPart = "Zq8xT2vLm9Rk" + "4Wc7Np3Hb6Yd"
	livePart    = "Hk3mPq7Ws9Lx" + "2Vb5Nc8Rt4Jy"
)

// keyFixture is a cluster with the key part in every place a key sits: an annotation's domain and name, ConfigMap data keys whose values are addresses, one in the Service range, a cloud annotation
// a workload label, a Pod annotation, a node selector, a toleration key, a finalizer and a StorageClass parameter, each named apart by what follows the part
const keyFixture = `apiVersion: v1
kind: Namespace
metadata:
  name: shop
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: cfg
  namespace: shop
  annotations:
    acme.com/TOK: "a"
data:
  TOK-addr: "upstream 10.8.0.7:8080"
  TOK-range: "10.20.0.0/16"
  TOK-svc: "https://10.100.4.5:443"
  plain: "x"
---
apiVersion: networking.k8s.io/v1
kind: ServiceCIDR
metadata:
  name: kubernetes
spec:
  cidrs: [10.100.0.0/16]
---
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: shop
  annotations:
    service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing
    service.beta.kubernetes.io/aws-load-balancer-TOK: "on"
spec:
  type: LoadBalancer
  selector: {app: web}
  loadBalancerSourceRanges: [203.0.113.0/24]
  ports: [{port: 80}]
---
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: web
  namespace: shop
  annotations:
    alb.ingress.kubernetes.io/scheme: internet-facing
    alb.ingress.kubernetes.io/TOK: "on"
    alb.ingress.kubernetes.io/conditions.TOK: "on"
spec:
  ingressClassName: alb
  rules: [{http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 80}}}}]}}]
---
apiVersion: v1
kind: ServiceAccount
metadata:
  name: web
  namespace: shop
  labels:
    eks.amazonaws.com/TOK-sa: "x"
  annotations:
    eks.amazonaws.com/role-arn: arn:aws:iam::111122223333:role/web
    eks.amazonaws.com/TOK: "x"
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: shop
  labels: {app: web, TOK-l: "v"}
spec:
  selector: {matchLabels: {app: web}}
  template:
    metadata:
      labels: {app: web}
      annotations: {acme.com/TOK-pod: "x"}
    spec:
      serviceAccountName: web
      nodeSelector: {eks.amazonaws.com/nodegroup: ng-1, TOK-sel: "x"}
      tolerations: [{key: TOK-t, operator: Exists}]
      containers: [{name: web, image: nginx:1.25}]
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: data
  namespace: shop
  finalizers: [kubernetes.io/pvc-protection, TOK-f]
spec:
  storageClassName: gp3
  accessModes: [ReadWriteOnce]
  resources: {requests: {storage: 1Gi}}
---
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: gp3
provisioner: ebs.csi.aws.com
parameters:
  type: gp3
  TOK-param: g
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: wm
  namespace: shop
data:
  plain: "x"
`

// wholeMapB is the annotations side B adds to ConfigMap wm, a whole map only B has, its first key long enough that diff cuts its value inside the key
var wholeMapB = "  annotations:\n    " + strings.Repeat("a", 38) + ".example.com/" + livePart + "-w: \"v\"\n    zz: \"1\"\n"

// keyCarriers lists every file whose text may hold a key as it is, with why, all others must hold none
// an object is written whole so it applies as it was, and a patch op names the key it changes, those are a cluster's input and not a text for people
var keyCarriers = []struct {
	why   string
	match func(rel string, b []byte) bool
	// rest gives back the part of the file that must still hold no key, nil when none must
	rest func(t *testing.T, b []byte) []byte
}{
	{"a snapshot keeps the objects whole, its text for people, like findings, hides them", func(rel string, _ []byte) bool {
		return strings.HasPrefix(rel, "snapshots/")
	}, withoutManifests},
	{"a kustomization's patch ops name the keys they remove or rename", func(rel string, _ []byte) bool {
		return filepath.Base(rel) == "kustomization.yaml"
	}, withoutPatchOps},
	{"an object file, a manifest, a redacted manifest, a restore step's object or a target profile, is the object as it applies", func(rel string, b []byte) bool {
		return objectFile(rel, b)
	}, nil},
}

// objectFile tells if a file holds only Kubernetes objects, or is a target profile, which lists them, and not one of SetDrift's own files
func objectFile(rel string, b []byte) bool {
	if ext := filepath.Ext(rel); ext != ".yaml" && ext != ".yml" && ext != ".redacted" {
		return false
	}
	d := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(b), 4096)
	docs := 0
	for {
		var obj map[string]any
		err := d.Decode(&obj)
		if errors.Is(err, io.EOF) {
			return docs > 0
		}
		if err != nil || obj == nil {
			return false
		}
		api, _ := obj["apiVersion"].(string)
		kind, _ := obj["kind"].(string)
		// checking if its a target profile, the objects of the target under objects
		if _, ok := obj["objects"]; ok && obj["target"] != nil {
			docs++
			continue
		}
		if api == "" || kind == "" || kind == "Kustomization" || strings.Contains(api, "setdrift.io") {
			return false
		}
		docs++
	}
}

// withoutPatchOps gives back a kustomization with each patch's text left out, the rest of it must name no key
func withoutPatchOps(t *testing.T, b []byte) []byte {
	t.Helper()
	var k map[string]any
	if err := yaml.Unmarshal(b, &k); err != nil {
		t.Fatalf("kustomization: %v", err)
	}
	ps, _ := k["patches"].([]any)
	for _, p := range ps {
		if m, ok := p.(map[string]any); ok {
			delete(m, "patch")
		}
	}
	out, err := yaml.Marshal(k)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// withoutManifests takes a snapshot file and gives back its JSON without the objects' manifests and the inventory, which keep their keys as data translate reads back, a protobuf snapshot gives back nothing
func withoutManifests(t *testing.T, b []byte) []byte {
	t.Helper()
	var s map[string]any
	// checking if its the protobuf snapshot, if so its not read here, the JSON one holds the same
	if json.Unmarshal(b, &s) != nil {
		return nil
	}
	delete(s, "inventory")
	rs, _ := s["resources"].([]any)
	for _, r := range rs {
		if m, ok := r.(map[string]any); ok {
			delete(m, "manifestJson")
			delete(m, "manifest_json")
			delete(m, "manifest")
		}
	}
	out, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// partShown takes where a text came from and the text, and fails the test if either half of a key part is in it, as a key cut short shows
func partShown(t *testing.T, where, text string) {
	t.Helper()
	for _, tok := range []string{plantedPart, livePart} {
		for _, half := range []string{tok[:len(tok)/2], tok[len(tok)/2:]} {
			if i := strings.Index(text, half); i >= 0 {
				t.Errorf("%s shows part of a key: ...%s...", where, text[max(0, i-60):min(len(text), i+len(half)+10)])
			}
		}
	}
}

// keyShown takes where a text came from and the text, and fails the test with each place the key part is in it
func keyShown(t *testing.T, where string, text []byte) int {
	t.Helper()
	n := 0
	for _, tok := range []string{plantedPart, livePart} {
		for i := 0; ; {
			j := bytes.Index(text[i:], []byte(tok))
			if j < 0 {
				break
			}
			at := i + j
			n++
			if n <= 3 {
				lo, hi := max(0, at-60), min(len(text), at+len(tok)+20)
				t.Errorf("%s shows a key: ...%s...", where, strings.ReplaceAll(string(text[lo:hi]), "\n", "⏎"))
			}
			i = at + len(tok)
		}
	}
	return n
}

// scanTree takes a directory and checks every file in it, a file in keyCarriers only by its part that must hold no key, and gives back how many files and how many carriers
func scanTree(t *testing.T, root string) (files, carriers int) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		// checking if the walk failed here or its a directory, if so the error is given back or the directory passed over
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path) // #nosec G304 -- a file the test's own commands wrote
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		files++
		for _, c := range keyCarriers {
			if c.match(rel, b) {
				carriers++
				if c.rest != nil {
					keyShown(t, rel+" (past its patch ops)", c.rest(t, b))
				}
				return nil
			}
		}
		keyShown(t, rel, b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files, carriers
}

// fillDecisions takes an export's cluster directory and chooses each decision's first option in every translation, as a person would before translating again
func fillDecisions(t *testing.T, cluster string) {
	t.Helper()
	paths, _ := filepath.Glob(filepath.Join(cluster, "translations", "*", "translate-decisions.yaml"))
	for _, p := range paths {
		b, err := os.ReadFile(p) // #nosec G304 -- a file the test's own translate wrote
		if err != nil {
			t.Fatal(err)
		}
		var ds []map[string]any
		if err := yaml.Unmarshal(b, &ds); err != nil {
			t.Fatal(err)
		}
		for _, d := range ds {
			if opts, _ := d["options"].([]any); len(opts) > 0 && (d["choose"] == nil || d["choose"] == "") {
				d["choose"] = opts[0]
			}
		}
		out, err := yaml.Marshal(ds)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, out, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// writeKeyFixture takes a directory and the cluster's manifests with an edit, and writes them with the key part in place
func writeKeyFixture(t *testing.T, dir, extra string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "all.yaml"), []byte(strings.ReplaceAll(keyFixture+extra, "TOK", plantedPart)), 0o600); err != nil {
		t.Fatal(err)
	}
}

// check that no key holding a secret-looking part is shown by export, translate to two clouds and with decisions made, target-profile or diff, in what each prints, its error or any file it writes
func TestNoSecretKeyShown(t *testing.T) {
	setClock(t, time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC))
	in, out := t.TempDir(), t.TempDir()
	writeKeyFixture(t, in, "")
	printed := func(where, stdout, stderr string, err error) {
		t.Helper()
		keyShown(t, where+" stdout", []byte(stdout))
		keyShown(t, where+" stderr", []byte(stderr))
		// the error as exit prints it, the text that reaches the terminal, its defined in main.go
		if err != nil {
			keyShown(t, where+" error", []byte(exited(err)))
		}
	}
	stdout, stderr, err := runCmd(t, "export", "--from-dir", in, "--cluster-name", "prod", "-o", out)
	if err != nil {
		t.Fatalf("export: %v\n%s", err, stderr)
	}
	printed("export", stdout, stderr, err)
	cluster := filepath.Join(out, "clusters", "prod")
	for _, to := range []string{"gke", "aks"} {
		// the first run writes the decisions, the next translate with them made, a choice can raise another
		for range 4 {
			stdout, stderr, err = runCmd(t, "translate", cluster, "--to", to)
			printed("translate --to "+to, stdout, stderr, err)
			if err == nil {
				break
			}
			// the decisions file a stopped run writes, before the next run writes it again
			for _, f := range mustGlobFiles(t, filepath.Join(cluster, "translations", "*", "translate-decisions.yaml")) {
				keyShown(t, f+" as a stopped run wrote it", mustRead(os.ReadFile(f))) // #nosec G304 -- a file the test's own translate wrote
			}
			fillDecisions(t, cluster)
		}
		if err != nil {
			t.Fatalf("translate --to %s: %v\n%s", to, err, stderr)
		}
		printed("translate --to "+to+" with decisions", stdout, stderr, err)
	}
	// export --to translates as it exports, its stdout carries both
	outTo := t.TempDir()
	stdout, stderr, err = runCmd(t, "export", "--from-dir", in, "--cluster-name", "prod", "-o", outTo, "--to", "gke")
	printed("export --to gke", stdout, stderr, err)
	partShown(t, "export --to gke stdout", stdout)
	if !strings.Contains(stdout, "translate-decisions.yaml") {
		t.Errorf("export --to gke didnt translate:\n%s", stdout)
	}
	stdout, stderr, err = runCmd(t, "translate", cluster, "--to", "eks", "--unmatched", "leave-out")
	printed("translate --to eks", stdout, stderr, err)
	prof := filepath.Join(out, "aks-profile.yaml")
	stdout, stderr, err = runCmd(t, "target-profile", cluster, "--platform", "aks", "-o", prof)
	printed("target-profile", stdout, stderr, err)

	// a second cluster with a value under a key changed and a key of its own, for diff
	inB, outB := t.TempDir(), t.TempDir()
	// side B's own keys hold livePart, so only B's keys can hide them
	writeKeyFixture(t, inB, "---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: only-b, namespace: shop, annotations: {acme.com/"+livePart+"-b: \"b\"}}\ndata: {"+livePart+"-b: \"10.30.0.0/16\"}\n")
	if err := os.WriteFile(filepath.Join(inB, "all.yaml"), bytes.ReplaceAll(mustRead(os.ReadFile(filepath.Join(inB, "all.yaml"))), []byte(plantedPart+`-range: "10.20.0.0/16"`), []byte(plantedPart+`-range: "10.20.0.0/16"`+"\n  "+livePart+`-new: "q"`)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inB, "all.yaml"), bytes.ReplaceAll(mustRead(os.ReadFile(filepath.Join(inB, "all.yaml"))), []byte(plantedPart+`-param: g`), []byte(plantedPart+`-param: h`)), 0o600); err != nil {
		t.Fatal(err)
	}
	// ConfigMap wm gets a whole annotations map only B has, so only B's keys can hide it, and a long first key diff cuts short
	if err := os.WriteFile(filepath.Join(inB, "all.yaml"), bytes.ReplaceAll(mustRead(os.ReadFile(filepath.Join(inB, "all.yaml"))), []byte("  name: wm\n  namespace: shop\n"), []byte("  name: wm\n  namespace: shop\n"+wholeMapB)), 0o600); err != nil {
		t.Fatal(err)
	}
	setClock(t, time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC))
	if _, stderr, err := runCmd(t, "export", "--from-dir", inB, "--cluster-name", "prod-b", "-o", outB); err != nil {
		t.Fatalf("export B: %v\n%s", err, stderr)
	}
	snapA, _ := filepath.Glob(filepath.Join(out, "snapshots", "*.pb"))
	snapB, _ := filepath.Glob(filepath.Join(outB, "snapshots", "*.pb"))
	if len(snapA) != 1 || len(snapB) != 1 {
		t.Fatalf("snapshots: %v %v", snapA, snapB)
	}
	diffs := 0
	for _, args := range [][]string{
		{"diff", snapA[0], snapB[0]},
		{"diff", snapA[0], snapB[0], "--format", "json"},
		{"diff", snapA[0], snapB[0], "--format", "sarif"},
		{"diff", snapA[0], inB},
		{"diff", snapA[0], snapB[0], "--exit-code"},
	} {
		stdout, stderr, err = runCmd(t, args...)
		printed(strings.Join(args[3:], " ")+" diff", stdout, stderr, err)
		// a value cut short shows only the start of a key, so each half of the parts is looked for too
		partShown(t, strings.Join(args[3:], " ")+" diff stdout", stdout)
		if !strings.Contains(stdout, "wm") {
			t.Errorf("%s diff doesnt name ConfigMap wm, so B's whole map wasnt in it to hide", strings.Join(args[3:], " "))
		}
		if strings.Contains(stdout, "redacted-key") {
			diffs++
		}
	}
	if diffs == 0 {
		t.Errorf("no diff output named a stand-in, so the keys werent in it to hide")
	}

	files, carriers := 0, 0
	for _, root := range []string{out, outB} {
		f, c := scanTree(t, root)
		files, carriers = files+f, carriers+c
	}
	// checking that enough was written for the scan to mean something, every translation and each README among it
	for _, want := range []string{"README.md", "RESTORE.md", "cluster_profile/README.md", "cluster_profile/profile.json"} {
		if _, err := os.Stat(filepath.Join(cluster, want)); err != nil {
			t.Errorf("%s wasnt written: %v", want, err)
		}
	}
	readmes, _ := filepath.Glob(filepath.Join(cluster, "translations", "*", "README.md"))
	// the address list names the ConfigMap's field, data.<key>, the place the old writers showed the key
	if len(readmes) > 0 && !strings.Contains(string(mustRead(os.ReadFile(readmes[0]))), "Addresses the export names") { // #nosec G304 -- a file the test's own translate wrote
		t.Errorf("%s has no address list, so the field it names wasnt tried", readmes[0])
	}
	if len(readmes) < 2 || files < 30 || carriers == 0 {
		t.Fatalf("%d translation READMEs, %d files, %d carriers: the commands didnt run as expected", len(readmes), files, carriers)
	}
	// the export and its translations show one key as one stand-in, the salt the export wrote with is the one translate reads it with
	param, ok := kustomize.ExportHider(cluster).StandIn(plantedPart + "-param")
	if !ok {
		t.Fatalf("the StorageClass parameter's key wasnt taken as a secret")
	}
	for _, f := range append([]string{filepath.Join(cluster, "cluster_profile", "README.md")}, readmes...) {
		if !strings.Contains(string(mustRead(os.ReadFile(f))), param) { // #nosec G304 -- a file the test's own commands wrote
			t.Errorf("%s doesnt show the parameter's key as %s", f, param)
		}
	}
	shown := 0
	for _, r := range readmes {
		shown += len(standInPattern.FindAll(mustRead(os.ReadFile(r)), -1)) // #nosec G304 -- a file the test's own translate wrote
	}
	if shown == 0 {
		t.Errorf("no README named a stand-in, so the keys werent in them to hide")
	}
	t.Logf("%d files scanned, %d carry keys as objects or patch ops, %d stand-ins in the translation READMEs", files, carriers, shown)
}

// standInPattern matches a stand-in
var standInPattern = regexp.MustCompile(`redacted-key-[0-9]{6}`)

// mustGlobFiles gives back the files matching a pattern
func mustGlobFiles(t *testing.T, pattern string) []string {
	t.Helper()
	fs, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

// mustRead gives back b, failing on err, for a file the test wrote
func mustRead(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}

// liveCluster is a cluster whose live objects differ from the export's under keys holding the key part, one only the live object has
// reject names objects whose apply the cluster turns down with an error naming a live key, as an admission webhook can
type liveCluster struct {
	live   map[string]*unstructured.Unstructured
	reject map[string]string
}

// Get gives back the live object by kind and name
func (c liveCluster) Get(_ context.Context, gvr schema.GroupVersionResource, _, name string) (*unstructured.Unstructured, error) {
	if o, ok := c.live[gvr.Resource+"/"+name]; ok {
		return o.DeepCopy(), nil
	}
	return nil, apierrors.NewNotFound(gvr.GroupResource(), name)
}

// DryRunApply gives back the object applied, as a cluster that takes it whole would
func (c liveCluster) DryRunApply(_ context.Context, gvr schema.GroupVersionResource, obj *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	if key, ok := c.reject[gvr.Resource+"/"+obj.GetName()]; ok {
		return nil, apierrors.NewInvalid(obj.GroupVersionKind().GroupKind(), obj.GetName(), field.ErrorList{field.Required(field.NewPath("metadata", "annotations").Key(key), "set by the cluster's policy")})
	}
	return obj.DeepCopy(), nil
}

// check that verify shows no key, the export's or one only the live cluster has, in what it prints, its report files or its SARIF, with the hider verify's command sets up
func TestVerifyHidesKeys(t *testing.T) {
	in, out := t.TempDir(), t.TempDir()
	writeKeyFixture(t, in, "")
	if _, stderr, err := runCmd(t, "export", "--from-dir", in, "--cluster-name", "prod", "-o", out); err != nil {
		t.Fatalf("export: %v\n%s", err, stderr)
	}
	root := filepath.Join(out, "clusters", "prod")
	cm := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "cfg", "namespace": "shop", "resourceVersion": "9",
			"annotations": map[string]any{"acme.com/" + plantedPart: "changed", "acme.com/" + livePart + "-live": "only live"}},
		"data": map[string]any{plantedPart + "-addr": "upstream 10.9.0.7:8080", livePart + "-live": "x", "plain": "x"}}}
	sa := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ServiceAccount",
		"metadata": map[string]any{"name": "web", "namespace": "shop", "resourceVersion": "4",
			"annotations": map[string]any{"eks.amazonaws.com/" + livePart + "-sa": "x"}}}}
	cluster := liveCluster{
		live:   map[string]*unstructured.Unstructured{"configmaps/cfg": cm, "serviceaccounts/web": sa},
		reject: map[string]string{"serviceaccounts/web": "eks.amazonaws.com/" + livePart + "-sa"},
	}
	m := meta.NewDefaultRESTMapper(nil)
	for _, k := range []string{"ConfigMap", "Service", "ServiceAccount", "PersistentVolumeClaim"} {
		m.Add(schema.GroupVersionKind{Version: "v1", Kind: k}, meta.RESTScopeNamespace)
	}
	m.Add(schema.GroupVersionKind{Version: "v1", Kind: "Namespace"}, meta.RESTScopeRoot)
	m.Add(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}, meta.RESTScopeNamespace)
	m.Add(schema.GroupVersionKind{Group: "networking.k8s.io", Version: "v1", Kind: "Ingress"}, meta.RESTScopeNamespace)
	m.Add(schema.GroupVersionKind{Group: "storage.k8s.io", Version: "v1", Kind: "StorageClass"}, meta.RESTScopeRoot)
	// the hider verify's command makes from the export, its defined in pkg/emit/kustomize/hidekeys.go
	hide := kustomize.ExportHider(root)
	v := verify.DryRunVerifier{Cluster: cluster, Mapper: m, Hide: hide}
	report, err := v.Verify(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	doc := verifyDocument{Cluster: "prod", Report: *report}
	var raw, text, sarif bytes.Buffer
	printVerify(&raw, doc, root, "prod")
	// the paths name the keys by their place, data["redacted-key"], as a report gives them back (pkg/redact/reported.go), so the keys reached the output
	if !strings.Contains(raw.String(), `data["redacted-key`) {
		t.Fatalf("no key of the ConfigMap is in verify's output, so the test shows nothing:\n%s", raw.String())
	}
	// the cluster's rejection names the live key, verify words it by its kind and keeps none of its text, so the output holds the key only if a later change brings the text back
	printVerify(hide.Writer(&text), doc, root, "prod")
	keyShown(t, "verify's output", text.Bytes())
	if err := writeSARIF(hide.Writer(&sarif), verifySARIF(doc, root, root)); err != nil {
		t.Fatal(err)
	}
	keyShown(t, "verify's sarif", sarif.Bytes())
	dir := filepath.Join(t.TempDir(), "verify")
	if _, err := writeVerifyReport(dir, doc, time.Now(), true, hide.HideBytes); err != nil {
		t.Fatal(err)
	}
	files, _ := scanTree(t, dir)
	if files < 2 {
		t.Errorf("%d report files, output:\n%s", files, text.String())
	}
	// the cluster's own error, as exit prints it after hideError, keeps its status and shows no key
	root2 := newRootCmd()
	hideOutput(root2, hide)
	err = hideError(root2, &exitError{code: 3, err: errors.New("ConfigMap shop/cfg: field data." + livePart + "-live is immutable")})
	var printed bytes.Buffer
	if code := exit(&printed, err); code != 3 || strings.Contains(printed.String(), livePart) || !strings.Contains(printed.String(), "is immutable") || !standInPattern.Match(printed.Bytes()) {
		t.Errorf("exit %d printed %q", code, printed.String())
	}
	// an error with no status of its own, and what a command prints to stderr once its handed its hider over
	root3 := newRootCmd()
	var errOut bytes.Buffer
	root3.SetErr(&errOut)
	hideOutput(root3, hide)
	if p := exited(hideError(root3, errors.New("annotation acme.com/"+livePart+"-live: refused"))); strings.Contains(p, livePart) || !strings.Contains(p, "refused") || !standInPattern.MatchString(p) {
		t.Errorf("printed %q", p)
	}
	fmt.Fprintf(root3.ErrOrStderr(), "warning: data.%s-live\n", livePart)
	keyShown(t, "stderr", errOut.Bytes())
	if !standInPattern.Match(errOut.Bytes()) {
		t.Errorf("stderr: %q", errOut.String())
	}
}

// check that a decision about a ServiceAccount whose name holds a key's secret-looking part keeps its feature as the export names it, so the choice made in it holds on the next translate
func TestDecisionOnKeyShapedName(t *testing.T) {
	// hexPart is a made-up hex part with digits, the shape taken as a secret, in two parts so secret scanners dont flag this file
	const hexPart = "9f86d081884c" + "7d659a2feaa0"
	in, out := t.TempDir(), t.TempDir()
	fixture := "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: shop\n---\n" +
		"apiVersion: v1\nkind: ServiceAccount\nmetadata:\n  name: web-" + hexPart + "\n  namespace: shop\n  annotations:\n    eks.amazonaws.com/role-arn: arn:aws:iam::111122223333:role/web\n---\n" +
		"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cfg\n  namespace: shop\n  annotations:\n    acme.com/" + hexPart + ": \"a\"\ndata:\n  plain: \"x\"\n"
	if err := os.WriteFile(filepath.Join(in, "all.yaml"), []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := runCmd(t, "export", "--from-dir", in, "--cluster-name", "prod", "-o", out); err != nil {
		t.Fatalf("export: %v\n%s", err, stderr)
	}
	cluster := filepath.Join(out, "clusters", "prod")
	// the key is taken as a secret, or the test shows nothing
	if _, ok := kustomize.ExportHider(cluster).StandIn("acme.com/" + hexPart); !ok {
		t.Fatalf("acme.com/%s wasnt taken as a secret-looking key", hexPart)
	}
	_, _, _ = runCmd(t, "translate", cluster, "--to", "gke")
	paths := mustGlobFiles(t, filepath.Join(cluster, "translations", "*", "translate-decisions.yaml"))
	if len(paths) != 1 {
		t.Fatalf("decisions files: %v", paths)
	}
	var ds []map[string]any
	if err := yaml.Unmarshal(mustRead(os.ReadFile(paths[0])), &ds); err != nil { // #nosec G304 -- a file the test's own translate wrote
		t.Fatal(err)
	}
	feature := ""
	// choosing leave-out for the ServiceAccount's identity, as a person would
	for _, d := range ds {
		if f, _ := d["feature"].(string); strings.HasPrefix(f, "identity/") {
			feature = f
			d["choose"] = "leave-out"
		}
	}
	if want := "identity/shop/web-" + hexPart; feature != want {
		t.Fatalf("the identity's feature is %q, want %q as the export names it", feature, want)
	}
	b, err := yaml.Marshal(ds)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths[0], b, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runCmd(t, "translate", cluster, "--to", "gke")
	if strings.Contains(stdout+stderr, "Dropped") {
		t.Errorf("translate dropped the decision:\n%s%s", stdout, stderr)
	}
	// the choice is still leave-out in the file the second run wrote
	if got := string(mustRead(os.ReadFile(paths[0]))); !strings.Contains(got, "choose: leave-out") { // #nosec G304 -- a file the test's own translate wrote
		t.Errorf("the decision isnt leave-out after the second translate (err %v):\n%s", err, got)
	}
}

// exited takes a command's error and gives back what exit prints for it, the text that reaches the terminal
func exited(err error) string {
	var b bytes.Buffer
	exit(&b, err)
	return b.String()
}

// check that what exit prints for a command's error, the text that reaches the terminal, shows each key its KeyHider hides as its stand-in, however the error wraps it, and keeps the status the command picked
// a bare UUID is a key Scrub keeps, as an object's name holds one, so only hideError can hide it, which is what this pins
func TestHiddenErrorPrinted(t *testing.T) {
	// a UUID is an identifier every judge keeps, one assigned to a secret-like name is a credential
	const uid = "0de928ac-9e9c-c2eb-5558-" + "b5ffbb40a5d5"
	for _, key := range []string{"token." + uid, "acme.com/token-" + uid, "acme.com/" + livePart} {
		hide := redact.NewKeyHider("salt")
		hide.AddKey(key)
		if _, ok := hide.StandIn(key); !ok {
			t.Fatalf("%s isnt taken for a secret, the test shows nothing", key)
		}
		inner := errors.New("boom")
		for _, c := range []struct {
			err  error
			code int
		}{
			{fmt.Errorf("annotation %s: refused", key), 1},
			{fmt.Errorf("reading %s: %w", key, inner), 1},
			{fmt.Errorf("export: %w", fmt.Errorf("key %q is immutable", key)), 1},
			{errors.Join(inner, fmt.Errorf("label %s=x", key)), 1},
			{&exitError{code: 3, err: fmt.Errorf("annotation %s: refused", key)}, 3},
			{fmt.Errorf("diff: %w", &exitError{code: 2, err: fmt.Errorf("annotation %s: refused", key)}), 2},
		} {
			root := newRootCmd()
			hideOutput(root, hide)
			var b bytes.Buffer
			code := exit(&b, hideError(root, c.err))
			if strings.Contains(b.String(), uid) || strings.Contains(b.String(), livePart) || !standInPattern.MatchString(b.String()) || code != c.code {
				t.Errorf("%s: exit %d printed %q", key, code, b.String())
			}
		}
	}
	// an error with no key in it is given back as it is, so all it unwraps to still counts
	root := newRootCmd()
	hide := redact.NewKeyHider("salt")
	hide.AddKey("acme.com/" + livePart)
	hideOutput(root, hide)
	if err := hideError(root, fmt.Errorf("export: %w", context.Canceled)); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
}

// check that a command tree only cobra ran, which never reaches hideError, drops out of outputHiders once its gone, so they never pile up across a test binary
func TestOutputHidersDropGoneTrees(t *testing.T) {
	for range 50 {
		hideOutput(newRootCmd(), redact.NewKeyHider("salt"))
	}
	runtime.GC()
	outputHiders.Lock()
	n := len(liveHiders())
	outputHiders.Unlock()
	// other tests in the package may hold a tree still, never 50
	if n >= 50 {
		t.Errorf("%d trees still held", n)
	}
}

// check that verify's command hands the export's KeyHider over before it reaches the cluster, so its output and its error go through it, no cluster needed as the hider is set up first
func TestVerifyHandsHiderOver(t *testing.T) {
	in, out := t.TempDir(), t.TempDir()
	writeKeyFixture(t, in, "")
	if _, stderr, err := runCmd(t, "export", "--from-dir", in, "--cluster-name", "prod", "-o", out); err != nil {
		t.Fatalf("export: %v\n%s", err, stderr)
	}
	root := newRootCmd()
	var errOut bytes.Buffer
	root.SetErr(&errOut)
	root.SetOut(io.Discard)
	// a kubeconfig that isnt there, so verify stops at connect, after the hider is handed over
	root.SetArgs([]string{"verify", filepath.Join(out, "clusters", "prod"), "--kubeconfig", filepath.Join(t.TempDir(), "none")})
	// running through cobra alone, not execute, so hideError doesnt forget the hiders before theyre looked at
	cmd, err := root.ExecuteC()
	if err == nil {
		t.Fatal("verify reached a cluster that isnt there")
	}
	outputHiders.Lock()
	hs := liveHiders()[weak.Make(root)]
	outputHiders.Unlock()
	if len(hs) == 0 {
		t.Fatal("verify handed no KeyHider over")
	}
	// the export's key in what verify writes to stderr, and in its error as exit prints it
	fmt.Fprintf(cmd.ErrOrStderr(), "warning: acme.com/%s\n", plantedPart)
	if keyShown(t, "verify's stderr", errOut.Bytes()); !standInPattern.Match(errOut.Bytes()) {
		t.Errorf("stderr: %q", errOut.String())
	}
	if p := exited(hideError(root, fmt.Errorf("annotation acme.com/%s: refused", plantedPart))); strings.Contains(p, plantedPart) || !standInPattern.MatchString(p) {
		t.Errorf("printed %q", p)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

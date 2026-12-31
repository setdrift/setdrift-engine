// tests snapshot scan, which lists values in files an export wrote that look like credentials, without printing them

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that an export this version wrote scans clean, the golden secrets case has a credential in a ConfigMap already replaced
// testdata/cleankind is an export this version wrote of a kind cluster, with its snapshot, .pb and .json, and a translation for EKS in it, so the ids and names SetDrift writes are read too
func TestSnapshotScanCleanExport(t *testing.T) {
	if m, _ := filepath.Glob("testdata/cleankind/snapshots/*"); len(m) != 2 {
		t.Fatalf("testdata/cleankind snapshots %v, want a .pb and a .json", m)
	}
	for _, dir := range []string{"../../testdata/corpus/secrets/expected", "testdata/cleankind"} {
		_, stderr, err := runCmd(t, "snapshot", "scan", dir)
		// checking if it found nothing and said so, the export's README.md and RESTORE.md are skipped, so it speaks for what was read only
		if err != nil {
			t.Fatalf("%s: scan: %v, stderr %s", dir, err, stderr)
		}
		if !strings.Contains(stderr, "nothing found in what was read. 2 paths skipped") || strings.Contains(stderr, "no value looks like a credential") {
			t.Errorf("%s: stderr = %q", dir, stderr)
		}
	}
}

// check that the fields SetDrift fills in itself in .setdrift-export, a snapshot's random id, its file name, the kube-system uid and the version, aren't read as credentials, for many ids, as export writes them
// and that a credential put in one of them by hand, or under another key, is still listed
func TestSnapshotScanOwnFields(t *testing.T) {
	// a fixed seed, so the ids are the same on every run
	rng := rand.New(rand.NewPCG(1, 2))
	hexOf := func(n int) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = "0123456789abcdef"[rng.IntN(16)]
		}
		return string(b)
	}
	info := func(id, snapshot, extra string) string {
		return "# Written by setdrift export and read by setdrift verify: the cluster this\n# export came from. Not a Kubernetes manifest.\ncluster: shop\n" +
			"exportedAt: \"2026-12-31T05:22:29Z\"\nkubeSystemUID: " + hexOf(8) + "-" + hexOf(4) + "-4" + hexOf(3) + "-a" + hexOf(3) + "-" + hexOf(12) + "\n" +
			"movedSecrets: []\nsetdriftVersion: v0.7.1-0.20261231050737-" + hexOf(12) + "\nsnapshot: " + snapshot + "\nsnapshotId: " + id + "\n" + extra
	}
	dir := t.TempDir()
	files := map[string]string{}
	// 200 exports' files, about 1 in 5 of these ids read as random-looking without ownFields
	for i := range 200 {
		id := hexOf(32)
		files[fmt.Sprintf("%03d/.setdrift-export", i)] = info(id, "2026-12-31T052229Z-shop-303-"+id[:4]+".pb", "")
	}
	writeFiles(t, dir, files)
	_, stderr, err := runCmd(t, "snapshot", "scan", dir)
	if err != nil || !strings.Contains(stderr, "200 files scanned, no value looks like a credential") {
		t.Fatalf("err = %v, stderr %s; want 200 files of SetDrift's own fields clean", err, stderr)
	}
	token := "ghp_" + "Zq8xR4mT2vB7nK1pW9sL3dF6hJ0cY5aE8uQi"
	id := hexOf(32)
	for name, body := range map[string]string{
		"a token as the id":            info(token, "2026-12-31T052229Z-shop-303-"+id[:4]+".pb", ""),
		"a token in the snapshot name": info(id, "2026-12-31T052229Z-"+token+"-303-"+id[:4]+".pb", ""),
		"a password under another key": info(id, "2026-12-31T052229Z-shop-303-"+id[:4]+".pb", "password: Hunter2Hunter2\n"),
		"a token in the version":       strings.Replace(info(id, "2026-12-31T052229Z-shop-303-"+id[:4]+".pb", ""), "setdriftVersion: v0.7.1-", "setdriftVersion: v0.7.1-"+token+"-", 1),
	} {
		d := t.TempDir()
		writeFiles(t, d, map[string]string{".setdrift-export": body})
		stdout, stderr, err := runCmd(t, "snapshot", "scan", d)
		wantExit1(t, name, err)
		noneOf(t, name, stdout+stderr, token, "Hunter2Hunter2")
	}
}

// check that files an older version could have written are scanned, a manifest, a .redacted copy and a readable snapshot
// each hit is listed by rule with its file, object and path, the status is 1, and no value is printed
func TestSnapshotScanFindsOldValues(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"namespaces/shop/configmap/app.yaml":                    "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop}\ndata:\n  app.env: |\n    LOG_LEVEL=info\n    DB_PASS=Hunter2Hunter2\n",
		"redacted/namespaces/shop/deployment/api.yaml.redacted": "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: api, namespace: shop}\nspec:\n  template:\n    spec:\n      containers:\n      - name: api\n        image: acme/shop:1.0\n        env:\n        - {name: PGPASSWORD, value: Hunter2Hunter2}\n",
		"snapshots/old.json":                                    `{"id":"old","resources":[{"kind":"ConfigMap","manifest":{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"settings","namespace":"shop"},"data":{"settings.yaml":"database:\n  pass: Hunter2Hunter2\n"}}}]}`,
		"README.md":                                             "read as text, as its not at an export's root",
	}
	// writing each file
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
	var ee *exitError
	// checking if it ended with status 1
	if !errors.As(err, &ee) || ee.code != 1 {
		t.Fatalf("err = %v, want exit status 1", err)
	}
	// checking if each object and path is listed
	for _, want := range []string{"ConfigMap shop/app  data.app.env", "Deployment shop/api  spec.template.spec.containers[api].env[PGPASSWORD].value", "ConfigMap shop/settings  data.settings.yaml"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	// checking if the value appears anywhere
	if strings.Contains(stdout+stderr, "Hunter2") {
		t.Error("the output holds the value")
	}
	if !strings.Contains(stderr, "4 files scanned, 3 values look like credentials") {
		t.Errorf("stderr = %q", stderr)
	}
}

// check that one file and one value read in the singular, "1 file scanned", not "1 files scanned"
func TestSnapshotScanSingular(t *testing.T) {
	dir := t.TempDir()
	body := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop}\ndata:\n  app.env: |\n    DB_PASS=Hunter2Hunter2\n"
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, _ := runCmd(t, "snapshot", "scan", dir)
	if !strings.Contains(stderr, "1 file scanned, 1 value looks like a credential. It is in the files") {
		t.Errorf("stderr = %q", stderr)
	}
	// checking a clean file too
	clean := t.TempDir()
	if err := os.WriteFile(filepath.Join(clean, "app.yaml"), []byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, err := runCmd(t, "snapshot", "scan", clean)
	if err != nil || !strings.Contains(stderr, "1 file scanned, no value looks like a credential") {
		t.Errorf("err = %v, stderr = %q", err, stderr)
	}
}

// check that a file that doesnt parse, with a duplicate key or a tab in its indentation, is an error naming the file, never scanned and clean
// a valid YAML file that holds no object, like a list, is still read and clean
func TestSnapshotScanUnparseable(t *testing.T) {
	for name, body := range map[string]string{
		"duplicate key": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\ndata:\n  DB_PASSWORD: Hunter2Hunter2\n  DB_PASSWORD: x\n",
		"tab":           "apiVersion: v1\nkind: ConfigMap\nmetadata:\n\tname: app\n",
		"second doc":    "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: ok}\n---\nkind: [\n",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, stderr, err := runCmd(t, "snapshot", "scan", dir)
		// checking if its an error that names the file and says it wasnt scanned, and isnt called clean
		if err == nil || !strings.Contains(err.Error(), "app.yaml: can't be read as YAML or JSON, so it wasn't scanned") {
			t.Errorf("%s: err = %v, want the file named as unreadable", name, err)
		}
		if strings.Contains(stderr, "no value looks like a credential") {
			t.Errorf("%s: stderr = %q, said clean", name, stderr)
		}
		// checking if the error holds no value
		if err != nil && strings.Contains(err.Error(), "Hunter2Hunter2") {
			t.Errorf("%s: err = %v, printed the value", name, err)
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "list.yaml"), []byte("- a\n- b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := runCmd(t, "snapshot", "scan", dir); err != nil || !strings.Contains(stderr, "1 file scanned, no value looks like a credential") {
		t.Errorf("a list: err = %v, stderr = %q", err, stderr)
	}
}

// check that a file that doesnt parse, alone, is never called clean, it isnt counted as scanned and the scan ends with an error
func TestSnapshotScanUnparseableAlone(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\ndata:\n  level: [info\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
	if err == nil || !strings.Contains(err.Error(), "app.yaml: can't be read as YAML or JSON, so it wasn't scanned: document 1 doesn't parse at line 6") {
		t.Fatalf("err = %v, want the file named as unreadable", err)
	}
	if stdout != "" || !strings.Contains(stderr, "0 files scanned, 0 values look like credentials, 1 path wasn't scanned") {
		t.Errorf("stdout = %q, stderr = %q", stdout, stderr)
	}
}

// check that a file that doesnt parse is still read line by line as text, so a credential in it is listed by line and key, never the value
func TestSnapshotScanUnparseableFindsValues(t *testing.T) {
	dir := t.TempDir()
	body := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\ndata:\n  aws: AKIA" + "SHOPDEMO7KEY2345\n  password: Hunter2Hunter2\n  level: [info\n" +
		"spec:\n  containers:\n  - name: api\n    env:\n    - name: PGPASSWORD\n      value: Hunter2Hunter2\n    - {name: DB_PASS, value: Hunter2Hunter2}\n"
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.json"), []byte(`{"token": "ghp_abcdefghijklmnopqrstuvwxyz0123456789",`), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
	if err == nil || !strings.Contains(err.Error(), "app.yaml: can't be read as YAML or JSON, so it wasn't scanned") {
		t.Fatalf("err = %v, want the file named as unreadable", err)
	}
	// checking if each value is listed by its line and key
	for _, want := range []string{"app.yaml  line 6  read as text", "app.yaml  line 7  read as text", "app.yaml  line 14  read as text", "app.yaml  line 15  read as text", "b.json  line 1  read as text"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	if !strings.Contains(stderr, "0 files scanned, 5 values look like credentials, 2 paths weren't scanned") {
		t.Errorf("stderr = %q", stderr)
	}
	for _, v := range []string{"AKIA" + "SHOPDEMO7KEY2345", "Hunter2", "ghp_"} {
		if strings.Contains(stdout+stderr+err.Error(), v) {
			t.Errorf("the output holds %q", v)
		}
	}
}

// check that a key in JSON text that itself looks like a credential is never shown in the rule, in a broken file or a parsed one
func TestSnapshotScanJSONKeyLeftOut(t *testing.T) {
	key := "secret wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
	for name, c := range map[string][2]string{
		"broken": {"x.json", `"cfg": {"` + key + `": "s3cr3tVal"},` + "\n"},
		"parsed": {"cm.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: cm, namespace: shop}\ndata:\n  cfg: '{\"" + key + "\": \"s3cr3tVal\"}'\n"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, c[0]), []byte(c[1]), 0o600); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
		if err == nil {
			t.Errorf("%s: exit status 0, stdout = %q", name, stdout)
			continue
		}
		if !strings.Contains(stdout, "in JSON text") {
			t.Errorf("%s: stdout = %q, want the JSON key rule", name, stdout)
		}
		if out := stdout + stderr + err.Error(); strings.Contains(out, "wJalrXUtnFEMI") || strings.Contains(out, "s3cr3tVal") {
			t.Errorf("%s: the output holds the key or value: %s", name, out)
		}
	}
}

// check that good and broken files together are each reported, the good ones scanned, the broken ones named and read as text, and the scan isnt clean
func TestSnapshotScanGoodAndBroken(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"clean.yaml":    "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: clean, namespace: shop}\ndata:\n  level: info\n",
		"hit.yaml":      "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: hit, namespace: shop}\ndata:\n  app.env: DB_PASS=Hunter2Hunter2\n",
		"broken.yaml":   "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: broken\ndata:\n  key: AKIA" + "SHOPDEMO7KEY2345\n",
		"empty-ish.yml": "kind: [\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
	if err == nil {
		t.Fatalf("exit status 0, stdout = %q, stderr = %q", stdout, stderr)
	}
	for _, want := range []string{"broken.yaml: can't be read", "empty-ish.yml: can't be read"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err lacks %q: %v", want, err)
		}
	}
	for _, want := range []string{"hit.yaml  ConfigMap shop/hit  data.app.env", "broken.yaml  line 5  read as text"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	if !strings.Contains(stderr, "2 files scanned, 2 values look like credentials, 2 paths weren't scanned") {
		t.Errorf("stderr = %q", stderr)
	}
	if strings.Contains(stdout+stderr+err.Error(), "Hunter2") || strings.Contains(stdout+stderr+err.Error(), "AKIA"+"SHOPDEMO7KEY2345") {
		t.Error("the output holds a value")
	}
}

// check that a document the parser quotes a value from is an error with the document and line only, never the value
// a null key, a list as a key and a value with the wrong tag each put the value in the parser's error
func TestSnapshotScanErrorLeavesValueOut(t *testing.T) {
	head := "apiVersion: v1\nkind: Secret\nmetadata: {name: db, namespace: shop}\n"
	for name, body := range map[string]string{
		"null key":   head + "stringData:\n  ~: hunter2-s3cr3t\n",
		"list key":   head + "stringData:\n  ? [hunter2-s3cr3t]\n  : x\n",
		"int tag":    head + "data:\n  p: !!int hunter2-s3cr3t\n",
		"float tag":  head + "data:\n  p: !!float hunter2-s3cr3t\n",
		"second doc": "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: ok}\n---\n" + head + "data:\n  p: !!int hunter2-s3cr3t\n",
		"separator":  "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: ok}\n--- hunter2-s3cr3t\n",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "db.yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
		// checking if its an error naming the file and its document
		if err == nil || !strings.Contains(err.Error(), "db.yaml: can't be read as YAML or JSON, so it wasn't scanned: document ") {
			t.Errorf("%s: err = %v, want the file and document named", name, err)
			continue
		}
		// checking if the value appears anywhere
		if strings.Contains(stdout+stderr+err.Error(), "hunter2") {
			t.Errorf("%s: err = %v, printed the value", name, err)
		}
	}
}

// check that valid YAML export reads is scanned, a document of only tabs and spaces, and a merge key a key of its own overrides
// a key given twice in one mapping is still an error, with its line
func TestSnapshotScanValidYAML(t *testing.T) {
	for name, body := range map[string]string{
		"blank doc":         "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop}\n---\n\t\n  \n---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: b, namespace: shop}\n",
		"merge":             "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: api\n  namespace: shop\n  labels: &l {app: api, tier: web}\nspec:\n  selector:\n    matchLabels:\n      <<: *l\n      tier: api\n",
		"merge list":        "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: api\n  namespace: shop\n  labels: &l {app: api, tier: web}\n  annotations: &a {tier: x}\nspec:\n  selector:\n    matchLabels:\n      <<: [*l, *a]\n      tier: api\n      team: shop\n",
		"inline no overlap": "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop}\ndata:\n  <<: {a: b}\n  c: d\n",
		"quoted words":      "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop}\ndata:\n  \"yes\": a\n  \"true\": b\n  \"1\": c\n  \"0x1\": d\n",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, stderr, err := runCmd(t, "snapshot", "scan", dir); err != nil || !strings.Contains(stderr, "1 file scanned, no value looks like a credential") {
			t.Errorf("%s: err = %v, stderr = %q", name, err, stderr)
		}
	}
	dir := t.TempDir()
	body := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app}\ndata:\n  <<: {a: b}\n  DB_PASSWORD: Hunter2Hunter2\n  DB_PASSWORD: x\n"
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := runCmd(t, "snapshot", "scan", dir)
	// checking if the duplicate is named by its line, not its key or value
	if err == nil || !strings.Contains(err.Error(), "document 1, line 7 has a key its mapping already has") || strings.Contains(err.Error(), "DB_PASSWORD") {
		t.Errorf("duplicate key: err = %v", err)
	}
}

// check that two keys sigs.k8s.io/yaml reads as one JSON key are an error, never clean, as the first value is dropped
// it reads keys YAML 1.1 style, so 1 and 0x1, or true and yes, are one key, an alias key is its anchor, and a !!binary key the string it holds
func TestSnapshotScanKeysThatCollide(t *testing.T) {
	head := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop}\ndata:\n"
	cases := map[string]string{
		"alias":  head + "  &k DB_PASSWORD: Hunter2Hunter2\n  *k : x\n",
		"binary": head + "  DB_PASSWORD: Hunter2Hunter2\n  !!binary REJfUEFTU1dPUkQ=: x\n",
		"ab":     head + "  ab: \"DB_PASS=Hunter2Hunter2\"\n  !!binary YWI=: x\n",
	}
	for _, pair := range [][2]string{{"1", "0x1"}, {"true", "yes"}, {"true", "on"}, {"8", "010"}, {"1", "+1"}, {"0", "-0"}, {"1000", "1_000"}, {".inf", ".Inf"}, {"1", "1.0"}, {"1", `"1"`}} {
		cases[pair[0]+" and "+pair[1]] = head + "  " + pair[0] + ": \"DB_PASS=Hunter2Hunter2\"\n  " + pair[1] + ": x\n"
	}
	for name, body := range cases {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
		// checking if its the duplicate key error, and the value appears nowhere
		if err == nil || !strings.Contains(err.Error(), "app.yaml: can't be read as YAML or JSON, so it wasn't scanned: document 1, line 6 has a key its mapping already has") {
			t.Errorf("%s: err = %v, stderr = %q, want a duplicate key", name, err, stderr)
			continue
		}
		if strings.Contains(stdout+stderr+err.Error(), "Hunter2") || strings.Contains(err.Error(), "DB_PASS") {
			t.Errorf("%s: err = %v, printed the value", name, err)
		}
	}
}

// check that a << merge that hides a value is an error, a merged inline mapping a key of its own or a later merge overrides
// a key of its own a merge after it overrides too, as yaml v2 sets the merged keys over it
func TestSnapshotScanMergeHidesValue(t *testing.T) {
	head := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop}\ndata:\n"
	for name, body := range map[string]string{
		"inline":           head + "  <<: {DB_PASSWORD: Hunter2Hunter2}\n  DB_PASSWORD: x\n",
		"anchored inline":  head + "  <<: &a {DB_PASSWORD: Hunter2Hunter2}\n  DB_PASSWORD: x\n",
		"merge tag":        head + "  !!merge <<: {DB_PASSWORD: Hunter2Hunter2}\n  DB_PASSWORD: x\n",
		"two merges":       head + "  <<: {DB_PASSWORD: Hunter2Hunter2}\n  <<: {DB_PASSWORD: x}\n",
		"merge list":       head + "  <<: [{DB_PASSWORD: x}, {DB_PASSWORD: Hunter2Hunter2}]\n",
		"nested merge":     head + "  <<: {<<: {DB_PASSWORD: Hunter2Hunter2}}\n  DB_PASSWORD: x\n",
		"own before alias": "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop, labels: &l {DB_PASSWORD: x}}\ndata:\n  DB_PASSWORD: Hunter2Hunter2\n  <<: *l\n",
		"colliding keys":   head + "  <<: {1: \"DB_PASS=Hunter2Hunter2\"}\n  0x1: x\n",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
		// checking if its the merge error, and the value appears nowhere
		if err == nil || !strings.Contains(err.Error(), "app.yaml: can't be read as YAML or JSON, so it wasn't scanned: document 1, line ") || !strings.Contains(err.Error(), "has a << merge that hides a value") {
			t.Errorf("%s: err = %v, stderr = %q, want a merge that hides a value", name, err, stderr)
			continue
		}
		if strings.Contains(stdout+stderr+err.Error(), "Hunter2") || strings.Contains(err.Error(), "DB_PASS") {
			t.Errorf("%s: err = %v, printed the value", name, err)
		}
	}
}

// check that a key that overrides one merged from an alias is an error when yaml v2 reads the two as different keys, as 8080 and "8080", or "true" and on
// yaml v2 keeps both and sigs.k8s.io/yaml keeps one at random, so run it with -count=50 to show it always fails, the same key read the same way still passes
func TestSnapshotScanAliasKeyTypes(t *testing.T) {
	head := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\n  namespace: shop\n"
	for name, body := range map[string]string{
		"own after alias":       head + "  annotations: &b {\"8080\": \"x\"}\ndata:\n  <<: *b\n  8080: \"DB_PASS=Hunter2Hunter2\"\n",
		"inline after alias":    head + "  annotations: &b {\"8080\": \"x\"}\ndata:\n  <<: *b\n  <<: {8080: \"DB_PASS=Hunter2Hunter2\"}\n",
		"inline before alias":   head + "  annotations: &b {\"1\": \"x\"}\ndata:\n  <<: [{1: \"DB_PASS=Hunter2Hunter2\"}, *b]\n",
		"anchor built by merge": head + "  annotations: &A1 {on: \"x\"}\n  labels: &A2 {<<: *A1}\ndata:\n  <<: *A2\n  \"true\": \"DB_PASS=Hunter2Hunter2\"\n",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
		// checking if its the merge error, and no key or value appears
		if err == nil || !strings.Contains(err.Error(), "app.yaml: can't be read as YAML or JSON, so it wasn't scanned: document 1, line ") || !strings.Contains(err.Error(), "has a << merge that hides a value") {
			t.Errorf("%s: err = %v, stderr = %q, want a merge that hides a value", name, err, stderr)
			continue
		}
		// leaving out the temp folder's path, its random number can hold 8080 or true
		out := strings.ReplaceAll(stdout+stderr+err.Error(), dir, "")
		if strings.Contains(out, "Hunter2") || strings.Contains(out, "DB_PASS") || strings.Contains(out, "8080") || strings.Contains(out, "true") {
			t.Errorf("%s: err = %v, printed a key or value", name, err)
		}
	}
	for name, body := range map[string]string{
		"int over int":       head + "  annotations: &b {8080: \"x\"}\ndata:\n  <<: *b\n  8080: \"y\"\n",
		"string over string": head + "  annotations: &b {\"8080\": \"x\"}\ndata:\n  <<: *b\n  \"8080\": \"y\"\n",
		"bool over bool":     head + "  annotations: &b {on: \"x\"}\ndata:\n  <<: *b\n  true: \"y\"\n",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, stderr, err := runCmd(t, "snapshot", "scan", dir); err != nil || !strings.Contains(stderr, "1 file scanned, no value looks like a credential") {
			t.Errorf("%s: err = %v, stderr = %q", name, err, stderr)
		}
	}
}

// check that a --- the document reader doesnt split on, as with only carriage returns, is an error too, named as a --- line
func TestSnapshotScanUnsplitSeparator(t *testing.T) {
	dir := t.TempDir()
	body := "apiVersion: v1\rkind: ConfigMap\rmetadata: {name: ok, namespace: shop}\r---\rapiVersion: v1\rkind: ConfigMap\rmetadata: {name: app, namespace: shop}\rdata:\r  DB_PASSWORD: Hunter2Hunter2\r"
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
	if err == nil || !strings.Contains(err.Error(), "document 1 has another document after a ... or --- line in it") {
		t.Errorf("err = %v, stderr = %q, want another document named", err, stderr)
	} else if strings.Contains(stdout+stderr+err.Error(), "Hunter2") {
		t.Errorf("err = %v, printed the value", err)
	}
}

// check that a document after a bare ... is an error, as the parse reads only the first, and ... then --- still reads both
func TestSnapshotScanAfterDocumentEnd(t *testing.T) {
	first := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: ok, namespace: shop}\n"
	second := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop}\ndata:\n  DB_PASSWORD: Hunter2Hunter2\n"
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(first+"...\n"+second), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
	// checking if its the error, and the value appears nowhere
	if err == nil || !strings.Contains(err.Error(), "app.yaml: can't be read as YAML or JSON, so it wasn't scanned: document 1 has another document after a ... or --- line in it") {
		t.Errorf("err = %v, stderr = %q, want another document named", err, stderr)
	} else if strings.Contains(stdout+stderr+err.Error(), "Hunter2") {
		t.Errorf("err = %v, printed the value", err)
	}
	// checking if ... then --- reads both, and the second's value is found
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(first+"...\n---\n"+second), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, _, err = runCmd(t, "snapshot", "scan", dir)
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 1 || !strings.Contains(stdout, "ConfigMap shop/app  data.DB_PASSWORD") {
		t.Errorf("... then ---: err = %v, stdout = %q", err, stdout)
	}
}

// scanFails writes body to name in a new directory, scans it and checks it ended with a non-zero status and no output holds Hunter2 or any of keys
func scanFails(t *testing.T, label, name, body string, keys ...string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
	if err == nil {
		t.Errorf("%s: exit status 0, stdout = %q, stderr = %q", label, stdout, stderr)
		return stdout, err
	}
	out := stdout + stderr + err.Error()
	for _, k := range append(keys, "Hunter2") {
		if strings.Contains(out, k) {
			t.Errorf("%s: output holds %q: %s", label, k, out)
		}
	}
	return stdout, err
}

// check that -0 and 0 as float keys collide, as yaml v2 keeps them as one key while their JSON keys are -0 and 0, in each way -0 is written
// as two keys of a mapping, and as a key merged over another
func TestSnapshotScanNegativeZeroKeys(t *testing.T) {
	head := "kind: Shop\nmetadata: {name: shop}\nspec:\n"
	for _, neg := range []string{"-0.0", "-0e0", "-0.", "-.0", "!!float -0"} {
		_, err := scanFails(t, neg+" then 0.0", "shop.yaml", head+"  "+neg+": {password: Hunter2Hunter2}\n  0.0: {}\n")
		if err != nil && !strings.Contains(err.Error(), "line 5 has a key its mapping already has") {
			t.Errorf("%s then 0.0: err = %v", neg, err)
		}
		_, err = scanFails(t, "0.0 then merged "+neg, "shop.yaml", head+"  0.0: {password: Hunter2Hunter2}\n  <<: {"+neg+": {}}\n")
		if err != nil && !strings.Contains(err.Error(), "line 5 has a << merge that hides a value") {
			t.Errorf("0.0 then merged %s: err = %v", neg, err)
		}
	}
	// checking that one -0 key beside another key still scans
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "shop.yaml"), []byte(head+"  -0.0: {a: b}\n  1.0: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := runCmd(t, "snapshot", "scan", dir); err != nil || !strings.Contains(stderr, "no value looks like a credential") {
		t.Errorf("one -0: err = %v, stderr = %q", err, stderr)
	}
}

// check that a .pb that holds JSON the snapshot decoder refuses is an error that quotes no key or value
// the decoder's own text quotes the value of a field with the wrong type, and the name of a field it doesnt know
func TestSnapshotScanSnapshotErrorLeavesContentOut(t *testing.T) {
	for name, body := range map[string]string{
		"wrong type":    `{"sequence":"Hunter2Hunter2"}`,
		"unknown field": `{"Hunter2Hunter2":"x"}`,
		"not json":      `{Hunter2Hunter2`,
	} {
		_, err := scanFails(t, name, "old.pb", body)
		if err != nil && !strings.Contains(err.Error(), "old.pb: doesn't parse as a snapshot, so it wasn't scanned") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// check that every value in a file is scanned, not only its objects, an anchor defined outside them and a list's keys beside its items
// a value merged from that anchor and overridden in an object is found where the anchor is, so the scan never ends clean
func TestSnapshotScanValuesOutsideObjects(t *testing.T) {
	for name, body := range map[string]string{
		"anchor outside": "kind: List\nx: &d {password: Hunter2Hunter2}\nitems: [{kind: Shop, metadata: {name: shop}, spec: {<<: *d, password: \"\"}}]\n",
		"key beside":     "kind: List\nx: {password: Hunter2Hunter2}\nitems: [{kind: Shop, metadata: {name: shop}}]\n",
		"no kind":        "spec: {password: Hunter2Hunter2}\n",
		"top list":       "- &d {password: Hunter2Hunter2}\n- kind: Shop\n  metadata: {name: shop}\n  spec: {<<: *d, password: \"\"}\n",
		"snapshot":       `{"id":"old","extra":{"password":"Hunter2Hunter2"},"resources":[{"kind":"Shop","manifest":{"kind":"Shop","metadata":{"name":"shop"}}}]}`,
	} {
		stdout, err := scanFails(t, name, "shop.yaml", body)
		var ee *exitError
		if !errors.As(err, &ee) || ee.code != 1 || !strings.Contains(stdout, "document 1, outside its objects") {
			t.Errorf("%s: err = %v, stdout = %q, want a hit outside the objects", name, err, stdout)
		}
	}
}

// pbFile takes a snapshot and gives back its protobuf bytes, and its zstd when zst is set, as export and the agent write them
func pbFile(t *testing.T, s *snapshotv1alpha1.Snapshot, zst bool) string {
	t.Helper()
	s.SchemaVersion = snapshot.SchemaVersion
	b, err := snapshot.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	// checking if its the agent's .pb.zst
	if zst {
		if b, err = snapshot.Compress(b); err != nil {
			t.Fatal(err)
		}
	}
	return string(b)
}

// check that a manifest in a .pb with a key given twice is an error, in the JSON and in protobuf, as json.Unmarshal keeps only the last
func TestSnapshotScanSnapshotDuplicateKey(t *testing.T) {
	dup := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop"},"data":{"password":"Hunter2Hunter2","password":"x"}}`
	bin := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{{Kind: "ConfigMap", ManifestJson: dup}}}
	for name, body := range map[string]string{
		"json":     `{"schemaVersion":"` + snapshot.SchemaVersion + `","resources":[{"kind":"ConfigMap","manifest":` + dup + `}]}`,
		"protobuf": pbFile(t, bin, false),
	} {
		_, err := scanFails(t, name, "old.pb", body)
		if err != nil && !strings.Contains(err.Error(), "has a key its mapping already has") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	_, err := scanFails(t, "zstd", "old.pb.zst", pbFile(t, bin, true))
	if err != nil && !strings.Contains(err.Error(), "resource 1's manifest, line 1 has a key its mapping already has") {
		t.Errorf("zstd: err = %v", err)
	}
}

// check that the values of a .pb outside its manifests are scanned, findings and cluster strings, in the JSON and in protobuf
func TestSnapshotScanSnapshotOutsideManifests(t *testing.T) {
	msg := "password=Hunter2Hunter2 AKIA" + "SHOPDEMO7KEY2345"
	bin := &snapshotv1alpha1.Snapshot{
		Findings: []*snapshotv1alpha1.Finding{{Code: "X", Message: msg}},
		Cluster:  &snapshotv1alpha1.Cluster{Name: "AKIA" + "SHOPDEMO7KEY2345"},
	}
	for name, body := range map[string]string{
		"json":     `{"schemaVersion":"` + snapshot.SchemaVersion + `","findings":[{"code":"X","message":"` + msg + `"}],"resources":[]}`,
		"protobuf": pbFile(t, bin, false),
		"zstd":     pbFile(t, bin, true),
	} {
		file := "old.pb"
		if name == "zstd" {
			file = "old.pb.zst"
		}
		stdout, err := scanFails(t, name, file, body, "AKIA")
		var ee *exitError
		if !errors.As(err, &ee) || ee.code != 1 || !strings.Contains(stdout, "the snapshot, outside its manifests  findings[0].message") {
			t.Errorf("%s: err = %v, stdout = %q, want a hit in the finding", name, err, stdout)
		}
	}
}

// check that a JSON .pb with a key given twice outside a manifest is an error, the decoder keeps only the last resources or manifest
func TestSnapshotScanSnapshotDuplicateOutside(t *testing.T) {
	sv := `"schemaVersion":"` + snapshot.SchemaVersion + `"`
	secret := `{"kind":"ConfigMap","manifest":{"kind":"ConfigMap","metadata":{"name":"shop"},"data":{"password":"Hunter2Hunter2"}}}`
	for name, body := range map[string]string{
		"resources": `{` + sv + `,"resources":[` + secret + `],"resources":[]}`,
		"manifest":  `{` + sv + `,"resources":[{"kind":"ConfigMap","manifest":{"kind":"ConfigMap","data":{"password":"Hunter2Hunter2"}},"manifest":{"kind":"ConfigMap"}}]}`,
	} {
		_, err := scanFails(t, name, "old.pb", body, "password")
		if err != nil && !strings.Contains(err.Error(), "old.pb: can't be read as YAML or JSON, so it wasn't scanned: document 1, line 1 has a key its mapping already has") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// check that a directory scan goes on past a file that errors, lists each error and each hit, and is never called clean
func TestSnapshotScanKeepsGoing(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"a.yaml": "kind: ConfigMap\nmetadata: {name: a}\ndata:\n  password: Hunter2Hunter2\n  password: x\n",
		"b.pb":   `{"Hunter2Hunter2":"x"}`,
		"c.yaml": "kind: ConfigMap\nmetadata: {name: c, namespace: shop}\ndata:\n  app.env: DB_PASS=Hunter2Hunter2\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stdout, stderr, err := runCmd(t, "snapshot", "scan", dir, filepath.Join(dir, "missing"))
	if err == nil {
		t.Fatalf("exit status 0, stdout = %q, stderr = %q", stdout, stderr)
	}
	// checking if each error and the hit are listed, and no value
	for _, want := range []string{"a.yaml: can't be read", "b.pb: doesn't parse as a snapshot", "missing"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err lacks %q: %v", want, err)
		}
	}
	// a.yaml doesnt parse, so its lines are read as text and its value found by line
	for _, want := range []string{"ConfigMap shop/c  data.app.env", "a.yaml  line 4  read as text"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
	}
	if !strings.Contains(stderr, "1 file scanned, 2 values look like credentials, 3 paths weren't scanned") {
		t.Errorf("stderr = %q", stderr)
	}
	if strings.Contains(stdout+stderr+err.Error(), "Hunter2") {
		t.Error("the output holds the value")
	}
}

// check that a real snapshot as sealed protobuf and zstd scans clean, so the values outside its manifests, like hashes, arent taken for credentials
func TestSnapshotScanSealedClean(t *testing.T) {
	b, err := os.ReadFile("../../testdata/corpus/secrets/expected/snapshot.json")
	if err != nil {
		t.Fatal(err)
	}
	s, err := snapshot.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := snapshot.Seal(s, snapshot.Chain{Fingerprint: "6f1c2d3e-0000-4000-8000-000000000001", Sequence: 2, Previous: snapshot.SHA256([]byte("acme")), ClusterID: "shop", OrgID: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	zst, err := snapshot.Compress(sealed)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, body := range map[string][]byte{"s.pb": sealed, "s.pb.zst": zst} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if stdout, stderr, err := runCmd(t, "snapshot", "scan", dir); err != nil || !strings.Contains(stderr, "2 files scanned, no value looks like a credential") {
		t.Errorf("err = %v, stdout = %q, stderr = %q", err, stdout, stderr)
	}
}

// wireFile takes a snapshot and protobuf fields to put after it, and gives back the protobuf, and its zstd when zst is set
func wireFile(t *testing.T, s *snapshotv1alpha1.Snapshot, extra []byte, zst bool) string {
	t.Helper()
	b := append([]byte(pbFile(t, s, false)), extra...)
	// checking if its the agent's .pb.zst
	if zst {
		var err error
		if b, err = snapshot.Compress(b); err != nil {
			t.Fatal(err)
		}
	}
	return string(b)
}

// wireMessage takes a field number and a message and gives back the field, as protobuf
func wireMessage(t *testing.T, num protowire.Number, b []byte) []byte {
	t.Helper()
	return protowire.AppendBytes(protowire.AppendTag(nil, num, protowire.BytesType), b)
}

// check that a .pb with a field given twice is an error that quotes no value, as protobuf keeps only the last, or merges a message
// a manifest given twice in one resource, the cluster given twice, a map key given twice, and two resources fields given twice in a nested message
func TestSnapshotScanFieldTwice(t *testing.T) {
	secret := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop"},"data":{"password":"Hunter2Hunter2"}}`
	clean := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop"}}`
	// the resource, its manifest given first with the value and again without
	res := protowire.AppendString(protowire.AppendTag(nil, 6, protowire.BytesType), secret)
	res = protowire.AppendString(protowire.AppendTag(res, 6, protowire.BytesType), clean)
	res = protowire.AppendString(protowire.AppendTag(res, 2, protowire.BytesType), "ConfigMap")
	// the cluster given twice, the first named with the value, a message given twice is merged, so the second's name wins
	cluster := append(wireMessage(t, 4, protowire.AppendString(protowire.AppendTag(nil, 1, protowire.BytesType), "Hunter2Hunter2")),
		wireMessage(t, 4, protowire.AppendString(protowire.AppendTag(nil, 1, protowire.BytesType), "shop"))...)
	// a provenance evidence map with its key given twice, the first value hidden
	entry := func(v string) []byte {
		e := protowire.AppendString(protowire.AppendTag(nil, 1, protowire.BytesType), "token")
		return wireMessage(t, 3, protowire.AppendString(protowire.AppendTag(e, 2, protowire.BytesType), v))
	}
	prov := append(entry("Hunter2Hunter2"), entry("x")...)
	mapRes := append(protowire.AppendString(protowire.AppendTag(nil, 6, protowire.BytesType), clean), wireMessage(t, 7, prov)...)
	base := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{{Kind: "ConfigMap", ManifestJson: clean}}}
	for name, c := range map[string]struct {
		extra []byte
		want  string
	}{
		"manifest": {wireMessage(t, 6, res), "resource 2 has a field given twice"},
		"cluster":  {cluster, "the snapshot has a field given twice"},
		"map key":  {wireMessage(t, 6, mapRes), "resource 2 has a field given twice"},
	} {
		for _, zst := range []bool{false, true} {
			file := "old.pb"
			if zst {
				file = "old.pb.zst"
			}
			_, err := scanFails(t, name+" "+file, file, wireFile(t, base, c.extra, zst), "password", "token")
			if err != nil && !strings.Contains(err.Error(), file+": can't be read as a snapshot, so it wasn't scanned: "+c.want) {
				t.Errorf("%s %s: err = %v", name, file, err)
			}
		}
	}
}

// check that a .pb with a field this version doesnt know is an error that quotes no value, as the scan reads the snapshot as JSON, which leaves it out
// one at the top of the snapshot and one in a resource's provenance
func TestSnapshotScanUnknownField(t *testing.T) {
	unknown := protowire.AppendString(protowire.AppendTag(nil, 99, protowire.BytesType), "password=Hunter2Hunter2")
	clean := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop"}}`
	res := append(protowire.AppendString(protowire.AppendTag(nil, 6, protowire.BytesType), clean), wireMessage(t, 7, unknown)...)
	base := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{{Kind: "ConfigMap", ManifestJson: clean}}}
	for name, c := range map[string]struct {
		extra []byte
		want  string
	}{
		"snapshot":   {unknown, "the snapshot has a field this version of setdrift doesn't know"},
		"provenance": {wireMessage(t, 6, res), "resource 2 has a field this version of setdrift doesn't know"},
	} {
		for _, zst := range []bool{false, true} {
			file := "old.pb"
			if zst {
				file = "old.pb.zst"
			}
			_, err := scanFails(t, name+" "+file, file, wireFile(t, base, c.extra, zst), "password")
			if err != nil && !strings.Contains(err.Error(), file+": can't be read as a snapshot, so it wasn't scanned: "+c.want) {
				t.Errorf("%s %s: err = %v", name, file, err)
			}
		}
	}
}

// check that a map entry in a .pb with a field other than its key and value, or a key or value given with the wrong wire type, is an error that quotes no value
// the parse drops each without keeping it as unknown, so it would never be scanned
func TestSnapshotScanMapEntryHides(t *testing.T) {
	clean := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop"}}`
	key := func(e []byte) []byte {
		return protowire.AppendString(protowire.AppendTag(e, 1, protowire.BytesType), "token")
	}
	// the resource with a provenance evidence map holding the entry
	withEntry := func(e []byte) []byte {
		res := append(protowire.AppendString(protowire.AppendTag(nil, 6, protowire.BytesType), clean), wireMessage(t, 7, wireMessage(t, 3, e))...)
		return wireMessage(t, 6, res)
	}
	base := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{{Kind: "ConfigMap", ManifestJson: clean}}}
	for name, e := range map[string][]byte{
		"field 3":          protowire.AppendString(protowire.AppendTag(key(nil), 3, protowire.BytesType), "Hunter2Hunter2"),
		"field before key": key(protowire.AppendString(protowire.AppendTag(nil, 9, protowire.BytesType), "password=Hunter2Hunter2")),
		"value as varint":  protowire.AppendVarint(protowire.AppendTag(key(nil), 2, protowire.VarintType), 0x3272657461656848),
		"value as fixed64": protowire.AppendFixed64(protowire.AppendTag(key(nil), 2, protowire.Fixed64Type), 0x3272657461656848),
		"key as varint":    protowire.AppendString(protowire.AppendTag(protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), 5), 2, protowire.BytesType), "Hunter2Hunter2"),
	} {
		for _, zst := range []bool{false, true} {
			file := "old.pb"
			if zst {
				file = "old.pb.zst"
			}
			_, err := scanFails(t, name+" "+file, file, wireFile(t, base, withEntry(e), zst), "password", "token")
			if err != nil && !strings.Contains(err.Error(), file+": can't be read as a snapshot, so it wasn't scanned: resource 2 has a field this version of setdrift doesn't know") {
				t.Errorf("%s %s: err = %v", name, file, err)
			}
		}
	}
}

// check that a known field given with a wire type its kind doesnt have is an error that quotes no value, the cluster's name as fixed64 and a resource as a varint
func TestSnapshotScanWrongWireType(t *testing.T) {
	clean := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop"}}`
	base := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{{Kind: "ConfigMap", ManifestJson: clean}}}
	for name, c := range map[string]struct {
		extra []byte
		want  string
	}{
		"cluster name": {wireMessage(t, 4, protowire.AppendFixed64(protowire.AppendTag(nil, 1, protowire.Fixed64Type), 0x3272657461656848)), "the snapshot has a field this version of setdrift doesn't know"},
		"resource":     {protowire.AppendVarint(protowire.AppendTag(nil, 6, protowire.VarintType), 7), "resource 2 has a field this version of setdrift doesn't know"},
	} {
		_, err := scanFails(t, name, "old.pb", wireFile(t, base, c.extra, false), "password")
		if err != nil && !strings.Contains(err.Error(), "old.pb: can't be read as a snapshot, so it wasn't scanned: "+c.want) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// check that a .pb.zst that isnt one zstd frame is an error that quotes no value, a skippable frame, a second frame, and bytes after the frame
// the decoder skips a skippable frame, so a value in one would never be scanned
func TestSnapshotScanZstdFrames(t *testing.T) {
	clean := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{{Kind: "ConfigMap", ManifestJson: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop"}}`}}}
	secret := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{{Kind: "ConfigMap", ManifestJson: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop"},"data":{"password":"Hunter2Hunter2"}}`}}}
	z := pbFile(t, clean, true)
	payload := "password: Hunter2Hunter2"
	skip := make([]byte, 8)
	binary.LittleEndian.PutUint32(skip, 0x184D2A50)
	binary.LittleEndian.PutUint32(skip[4:], uint32(len(payload)))
	// bytes after the frame dont decode, so the parse refuses them first
	for name, c := range map[string]struct {
		body, want string
	}{
		"skippable frame": {z + string(skip) + payload, "can't be read as a snapshot, so it wasn't scanned: its zstd isn't one frame"},
		"second frame":    {z + pbFile(t, secret, true), "can't be read as a snapshot, so it wasn't scanned: its zstd isn't one frame"},
		"bytes after":     {z + payload, "doesn't parse as a snapshot"},
	} {
		_, err := scanFails(t, name, "old.pb.zst", c.body, "password")
		if err != nil && !strings.Contains(err.Error(), "old.pb.zst: "+c.want) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// check that a readable snapshot with a resource given both manifest and manifestJson is an error that quotes no value, as one would replace the other
func TestSnapshotScanBothManifests(t *testing.T) {
	esc := strings.ReplaceAll(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop"},"data":{"password":"Hunter2Hunter2"}}`, `"`, `\"`)
	clean := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop"}}`
	body := `{"schemaVersion":"` + snapshot.SchemaVersion + `","resources":[{"kind":"ConfigMap","manifestJson":"` + esc + `","manifest":` + clean + `}]}`
	scanFails(t, "both manifests", "old.pb", body, "password")
}

// check that each corpus snapshot as sealed protobuf and zstd scans clean, so a real snapshot has no field given twice or unknown
func TestSnapshotScanCorpusProtobuf(t *testing.T) {
	paths, err := filepath.Glob("../../testdata/corpus/*/expected/snapshot.json")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no corpus snapshots: %v", err)
	}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		s, err := snapshot.Parse(b)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		sealed, err := snapshot.Seal(s, snapshot.Chain{Fingerprint: "6f1c2d3e-0000-4000-8000-000000000001", Sequence: 2, Previous: snapshot.SHA256([]byte("acme")), ClusterID: "shop", OrgID: "acme"})
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		zst, err := snapshot.Compress(sealed)
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		for name, body := range map[string][]byte{"s.pb": sealed, "s.pb.zst": zst} {
			if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if stdout, stderr, err := runCmd(t, "snapshot", "scan", dir); err != nil || !strings.Contains(stderr, "2 files scanned, no value looks like a credential") {
			t.Errorf("%s: err = %v, stdout = %q, stderr = %q", p, err, stdout, stderr)
		}
	}
}

// fakeParts are made-up credentials and secret-looking names the scan tests use, none may be printed
var fakeParts = []string{"Hunter2", "AKIASHOPDEMO7", "ghp_", "eyJ", "wJalr", "postgres://"}

// noFake fails the test when the output holds any of fakeParts
func noFake(t *testing.T, label string, out ...string) {
	t.Helper()
	all := strings.Join(out, "")
	for _, part := range fakeParts {
		if strings.Contains(all, part) {
			t.Errorf("%s: the output holds %q:\n%s", label, part, all)
		}
	}
}

// check that a credential left in a comment is found, in a manifest, a document of only comments, and a text file, never called clean
func TestSnapshotScanComments(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"cm.yaml":   "# a ConfigMap\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop}\ndata:\n  # password: Hunter2Hunter2\n  host: db  # ghp_abcdefghijklmnopqrstuvwxyz0123456789\n",
		"only.yaml": "# aws: AKIA" + "SHOPDEMO7KEY2345\n",
		"run.sh":    "# AKIA" + "SHOPDEMO7KEY2345\nexport A=1\n",
	})
	stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
	wantExit1(t, "comments", err)
	for _, want := range []string{"secret-like key password\n  " + filepath.Join(dir, "cm.yaml") + "  line 6, a comment  read as text", "a GitHub token\n  " + filepath.Join(dir, "cm.yaml") + "  line 7, a comment", "only.yaml  line 1, a comment  read as text", "run.sh  line 1  read as text"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stderr, "no value looks like a credential") {
		t.Errorf("stderr = %q, said clean", stderr)
	}
	noFake(t, "comments", stdout, stderr)
}

// check that a key holding a credential between dots and slashes is never shown in part, and a secret-looking kind, namespace or name isnt shown either
func TestSnapshotScanSecretNames(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"keys.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, namespace: shop}\ndata:\n" +
			"  \"eyJ" + "hbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9" + ".eyJ" + "zdWIiOiIxMjM0NTY3ODkwIn0" + "." + "dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U\": AKIA" + "SHOPDEMO7KEY2345\n" +
			"  \"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY\": AKIA" + "SHOPDEMO7KEY2345\n" +
			"  \"https://admin:Hunter2Hunter2@db.example.com/x\": AKIA" + "SHOPDEMO7KEY2345\n",
		"values.yaml": "creds:\n  \"postgres://admin:Hunter2Hunter2@db.example.com/app\": {password: Hunter2Hunter2}\n",
		"names.yaml":  "kind: \"postgres://admin:Hunter2Hunter2@db/x\"\nmetadata:\n  name: ghp_abcdefghijklmnopqrstuvwxyz0123456789\n  namespace: AKIA" + "SHOPDEMO7KEY2345\ndata:\n  password: Hunter2Hunter2\n",
	})
	stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
	wantExit1(t, "names", err)
	for _, want := range []string{"ConfigMap shop/app  data.redacted-key\n", "ConfigMap shop/app  data.redacted-key-3\n", "outside its objects  creds.redacted-key.password", "names.yaml  redacted-key redacted-key-2/redacted-key-3  data.password"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	noFake(t, "names", stdout, stderr)
}

// sparse takes a path and a size and makes a file of that size without writing it
func sparse(t *testing.T, p string, size int64) {
	t.Helper()
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// check that a file over its cap, 64 MiB for a manifest or text and 512 MiB for a snapshot, is listed as not scanned under a directory, fails --strict, and is an error named on its own
func TestSnapshotScanTooBig(t *testing.T) {
	underCeiling(t, 384, filesTooBig)
}

func filesTooBig(t *testing.T) {
	// the caps are lowered so no file here is large
	lowerCap(t, &textCap, 4<<20)
	lowerCap(t, &snapshotCap, 8<<20)
	dir := t.TempDir()
	big := filepath.Join(dir, "dump.json")
	sparse(t, big, textCap+1)
	sparse(t, filepath.Join(dir, "old.pb"), snapshotCap+1)
	if err := os.WriteFile(filepath.Join(dir, "list.yaml"), []byte("- a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, err := runCmd(t, "snapshot", "scan", dir)
	if err != nil || !strings.Contains(stderr, "dump.json (over 4 MiB)") || !strings.Contains(stderr, "old.pb (over 8 MiB)") {
		t.Errorf("a directory: err = %v, stderr = %q", err, stderr)
	}
	var ee *exitError
	if _, _, err := runCmd(t, "snapshot", "scan", "--strict", dir); !errors.As(err, &ee) || ee.code != 1 {
		t.Errorf("--strict: err = %v, want exit status 1", err)
	}
	if _, _, err := runCmd(t, "snapshot", "scan", big); err == nil || !strings.Contains(err.Error(), "dump.json: is over 4 MiB, so it wasn't scanned, scan reads a file up to 8 MiB, and only text over 4 MiB") {
		t.Errorf("named: err = %v", err)
	}
}

// check that a YAML document over docCap isnt parsed and is listed, the file's other documents are scanned, a file of only that document is skipped whole, and so is a .pb of readable JSON over it
// a snapshot's readable JSON, by its schema, is pointed to the .pb.zst, any other JSON isnt, even with a .pb or .pb.zst beside it, and --strict fails on each
func TestSnapshotScanBigDocument(t *testing.T) {
	heavy(t)
	old := docCap
	docCap = 1 << 20
	t.Cleanup(func() { docCap = old })
	dir := t.TempDir()
	pad := strings.Repeat("a", 1<<20)
	huge := "---\nkind: ConfigMap\ndata:\n  blob: " + pad + "\n"
	writeFiles(t, dir, map[string]string{
		"mixed.yaml": scanSecret + huge, "huge.yaml": huge, "snap.pb": "{" + strings.Repeat(" ", 1<<20) + "}",
		"prod.json": `{"schemaVersion": "setdrift.snapshot.v1alpha2", "pad": "` + pad + `"}`,
		"shop.json": `{"pad": "` + pad + `"}`, "shop.pb.zst": "", "acme.json": `{"pad": "` + pad + `"}`, "acme.pb": "",
		"other.json": `{"pad": "` + pad + `"}`,
	})
	stdout, stderr, err := runCmd(t, "snapshot", "scan", dir)
	wantExit1(t, "mixed", err)
	text := " is over 1 MiB, not parsed, only read line by line as text"
	pbzst := text + ", scan its .pb.zst instead"
	for _, want := range []string{
		"mixed.yaml (document 2" + text + ")",
		"huge.yaml (the document" + text + ")",
		"snap.pb (the snapshot's readable JSON" + text + ")",
		"prod.json (the document" + pbzst + ")",
		"shop.json (the document" + text + ")",
		"acme.json (the document" + text + ")",
		"other.json (the document" + text + ")",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr is missing %q:\n%s", want, stderr)
		}
	}
	if !strings.Contains(stdout, "data.DB_PASSWORD") {
		t.Errorf("the mixed file's other document wasn't scanned: %q", stdout)
	}
	if strings.Count(stderr, "scan its .pb.zst") != 1 {
		t.Errorf("the .pb.zst hint is for the snapshot's JSON only: %q", stderr)
	}
	// a directory of only skipped files, so --strict is what fails it
	only := t.TempDir()
	writeFiles(t, only, map[string]string{"other.json": `{"pad": "` + pad + `"}`, "list.yaml": "- a\n"})
	if _, _, err := runCmd(t, "snapshot", "scan", only); err != nil {
		t.Errorf("without --strict: err = %v", err)
	}
	var ee *exitError
	if _, _, err := runCmd(t, "snapshot", "scan", "--strict", only); !errors.As(err, &ee) || ee.code != 1 {
		t.Errorf("--strict: err = %v, want exit status 1", err)
	}
	for name, want := range map[string]string{
		"mixed.yaml": "mixed.yaml: document 2" + text,
		"huge.yaml":  "huge.yaml: the document" + text,
		"prod.json":  "prod.json: the document" + pbzst,
	} {
		if _, _, err := runCmd(t, "snapshot", "scan", filepath.Join(dir, name)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("named %s: err = %v, want %q", name, err, want)
		}
	}
}

// endless is a reader that never ends, like a file written to faster than its read
type endless struct{}

func (endless) Read(b []byte) (int, error) {
	for i := range b {
		b[i] = 'a'
	}
	return len(b), nil
}

// untouched is a reader that fails the test if its read
type untouched struct{ t *testing.T }

func (u untouched) Read([]byte) (int, error) {
	u.t.Error("read a file whose size was over the cap")
	return 0, io.EOF
}

// check that the read stops one byte past the cap whatever the file's size said, so a file that grows while its read cant fill the memory
func TestReadUpToGrowing(t *testing.T) {
	underCeiling(t, 128, readUpToGrowing)
}

func readUpToGrowing(t *testing.T) {
	// invoking readUpTo on a reader that never ends, its defined in snapshotscan.go
	b, over, err := readUpTo(endless{}, 1<<10)
	if err != nil || !over || len(b) != 1<<10+1 {
		t.Errorf("got %d bytes, over %v, err %v, want the cap plus one and over", len(b), over, err)
	}
	b, over, err = readUpTo(strings.NewReader("kind: ConfigMap\n"), 1<<10)
	if err != nil || over || string(b) != "kind: ConfigMap\n" {
		t.Errorf("a small file: %q %v %v", b, over, err)
	}
}

// check each of cappedRead's checks on its own, a size over the cap refuses before any read, and a file that grew past the cap after its size was read is refused by the read
func TestCappedRead(t *testing.T) {
	const max = 1 << 20
	// invoking cappedRead with a size over the cap, its defined in snapshotscan.go
	if b, why, err := cappedRead(untouched{t}, max+1, max); b != nil || why != "over 1 MiB" || err != nil {
		t.Errorf("size over: %d bytes, %q, %v", len(b), why, err)
	}
	// a file whose size was read small, then grew past the cap before the read
	p := filepath.Join(t.TempDir(), "cm.yaml")
	if err := os.WriteFile(p, []byte("kind: ConfigMap\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(strings.Repeat("a", max+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, why, err := cappedRead(f, fi.Size(), max); b != nil || why != "over 1 MiB" || err != nil {
		t.Errorf("grew: %d bytes, %q, %v", len(b), why, err)
	}
	if b, why, err := cappedRead(strings.NewReader("kind: ConfigMap\n"), 16, max); string(b) != "kind: ConfigMap\n" || why != "" || err != nil {
		t.Errorf("small: %q, %q, %v", b, why, err)
	}
}

// check that a link to /dev/zero is refused as a special file before its opened, not read without end
func TestScanFileLinkToDevZero(t *testing.T) {
	underCeiling(t, 256, linkToDevZero)
}

func linkToDevZero(t *testing.T) {
	if _, err := os.Stat("/dev/zero"); err != nil {
		t.Skip("no /dev/zero here")
	}
	link := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.Symlink("/dev/zero", link); err != nil {
		t.Skip(err)
	}
	// invoking scanFile directly, as the walk would after its look at a regular file, its defined in snapshotscan.go
	if why, _, err := scanFile(&scanOut{}, link); err != nil || why != specialFile {
		t.Errorf("got %q %v, want %q", why, err, specialFile)
	}
	// invoking readCapped on the device itself, as a link swapped after scanFile resolved it would be
	if _, why, err := readCapped("/dev/zero", textCap); err != nil || why != specialFile {
		t.Errorf("readCapped: got %q %v, want %q", why, err, specialFile)
	}
}

// check that UTF-16 decodes a surrogate pair, and refuses a lone surrogate and a NUL
func TestTextOfUTF16(t *testing.T) {
	// invoking textOf, its defined in snapshotscan.go
	if b, why := textOf([]byte{0xff, 0xfe, 'a', 0, 0x3d, 0xd8, 0x00, 0xde}); string(b) != "a\U0001F600" || why != "" {
		t.Errorf("pair: %q %q", b, why)
	}
	for name, b := range map[string][]byte{"lone": {0xff, 0xfe, 0x3d, 0xd8, 'a', 0}, "end": {0xff, 0xfe, 'a', 0, 0x3d, 0xd8}, "nul": {0xfe, 0xff, 0, 0}} {
		if _, why := textOf(b); why != "not UTF-8 or UTF-16 text" {
			t.Errorf("%s: %q", name, why)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

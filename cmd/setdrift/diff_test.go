// tests the diff command end to end, on directories of manifests, snapshots over time, namespace mapping and argument checks

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/diff"
	"setdrift.io/setdrift-engine/pkg/profile"
	"setdrift.io/setdrift-engine/pkg/resource"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// copyCorpus takes a name, copies the corpus input into a new temp directory by that name and gives back its path, so a test can change it and name its side
func copyCorpus(t *testing.T, name string) string {
	t.Helper()
	// the directory is named for the side, since diff labels a directory by its name
	dst := filepath.Join(t.TempDir(), name)
	if err := os.CopyFS(dst, os.DirFS(corpusInput)); err != nil {
		t.Fatal(err)
	}
	return dst
}

// runDiff takes the diff arguments, runs setdrift diff with them and gives back what it printed and its error, so each test reads as the command line it runs
func runDiff(t *testing.T, args ...string) (string, error) {
	t.Helper()
	// invoking runCmd with diff in front of the arguments, its defined in cmd_test.go
	out, _, err := runCmd(t, append([]string{"diff"}, args...)...)
	return out, err
}

// check that two directories of manifests diff clean when identical, and show changed fields, redacted secrets and the --exit-code status when not
func TestDiffDirectories(t *testing.T) {
	a, b := copyCorpus(t, "staging"), copyCorpus(t, "prod")

	// comparing the two copies before either changes
	out, err := runDiff(t, a, b, "--exit-code")
	if err != nil {
		t.Fatalf("identical inputs: %v\n%s", err, out)
	}
	// checking if identical inputs say so
	if !strings.Contains(out, "No differences.") {
		t.Errorf("identical inputs:\n%s", out)
	}

	// changing the replicas and image of the web Deployment in prod
	web := filepath.Join(b, "web.yaml")
	raw, err := os.ReadFile(web)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(strings.Replace(string(raw), "replicas: 3", "replicas: 6", 1), "web:1.4.2", "web:1.5.0", 1)
	if err := os.WriteFile(web, []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	// adding a key to the Secret in prod, its value must show as redacted
	secret := filepath.Join(b, "secret.yaml")
	if raw, err = os.ReadFile(secret); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte(strings.Replace(string(raw), "  username: YXBw", "  username: YXBw\n  password_ro: eA==", 1)), 0o644); err != nil {
		t.Fatal(err)
	}

	// comparing again, now with differences
	out, err = runDiff(t, a, b, "--exit-code")
	var ee *exitError
	// checking if --exit-code exits 1 with no message
	if !errors.As(err, &ee) || ee.code != 1 || ee.err != nil {
		t.Fatalf("--exit-code with differences: err = %v, want exit 1", err)
	}
	// going through the lines the text output must have
	for _, want := range []string{
		"Comparing staging with prod",
		"shop/web Deployment.apps  (Argo CD shop-web)",
		"spec.replicas: 3 -> 6",
		`spec.template.spec.containers[web].image: "ghcr.io/example/web:1.4.2" -> "ghcr.io/example/web:1.5.0"`,
		"data.password_ro: (none) -> (redacted)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	// checking if a secret value, as is or base64, reached the output
	if strings.Contains(out, "hunter2") || strings.Contains(out, "aHVudGVyMg") {
		t.Errorf("a secret value reached the output:\n%s", out)
	}

	// checking if without --exit-code the differences still give no error
	if _, err := runDiff(t, a, b); err != nil {
		t.Errorf("without --exit-code: %v", err)
	}

	// checking if --format json gives a result that reads back with the same counts and labels
	out, err = runDiff(t, a, b, "--format", "json")
	if err != nil {
		t.Fatal(err)
	}
	var r diff.Result
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	if d, _ := r.Counts(); d != 2 || r.A.Label != "staging" {
		t.Errorf("json: %d differ, label %q; want 2, staging", d, r.A.Label)
	}

	// checking if -n limits both sides, a namespace neither has leaves none in both
	out, err = runDiff(t, a, b, "-n", "nothing-here")
	if err != nil || !strings.Contains(out, "0 in both") {
		t.Errorf("-n: %v\n%s", err, out)
	}
}

// check that two snapshots of the same cluster are labeled by when they were taken and show no differences
func TestDiffSnapshotOverTime(t *testing.T) {
	dir := t.TempDir()
	// export runs setdrift export of the corpus as cluster prod and writes its snapshot to pb
	export := func(pb string) {
		root := newRootCmd()
		root.SetArgs([]string{"export", "--from-dir", corpusInput,
			"--cluster-name", "prod", "-o", filepath.Join(dir, filepath.Base(pb)+".out"), "--snapshot", pb})
		root.SetOut(&bytes.Buffer{})
		if err := root.Execute(); err != nil {
			t.Fatal(err)
		}
	}
	before, after := filepath.Join(dir, "before.pb"), filepath.Join(dir, "after.pb")
	// exporting twice, so the two snapshots are one cluster at two times
	export(before)
	export(after)
	out, err := runDiff(t, before, after)
	if err != nil {
		t.Fatal(err)
	}
	// checking if each side is labeled by its time and they match
	if !strings.Contains(out, "Comparing prod snapshot ") || !strings.Contains(out, "No differences.") {
		t.Errorf("one cluster at two times:\n%s", out)
	}
}

// check that comparing a source with itself needs --map-namespace, and then each side reads only its mapped namespace
func TestDiffNamespacesOfOneCluster(t *testing.T) {
	a := copyCorpus(t, "c")
	// a second namespace, prod, holding only a ConfigMap shop doesnt have
	extra := "---\napiVersion: v1\nkind: Namespace\nmetadata: {name: prod}\n---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: only-prod, namespace: prod}\ndata: {x: \"1\"}\n"
	if err := os.WriteFile(filepath.Join(a, "prod.yaml"), []byte(extra), 0o644); err != nil {
		t.Fatal(err)
	}
	// checking if comparing the directory with itself without a map is refused
	if _, err := runDiff(t, a, a); err == nil || !strings.Contains(err.Error(), "with itself: to compare two of its namespaces") {
		t.Errorf("itself without a map: %v", err)
	}
	// comparing namespace shop with namespace prod of the one directory
	out, err := runDiff(t, a, a, "--map-namespace", "shop=prod")
	if err != nil {
		t.Fatal(err)
	}
	// going through the lines the output must have
	for _, want := range []string{"Comparing c (shop) with c (prod)", "Only in c (prod) (1):", "prod, applied by hand: ConfigMap only-prod"} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q:\n%s", want, out)
		}
	}
}

// check that bad flags, missing files, unknown contexts and an unreadable snapshot fail with a clear message, and exit 2 under --exit-code
func TestDiffArgs(t *testing.T) {
	a := copyCorpus(t, "a")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{a, a, "--format", "yaml"}, "--format yaml: use text, json or sarif"},
		{[]string{a, a, "-o", "json"}, "unknown shorthand flag: 'o'"},
		{[]string{a, a, "--map-namespace", "shop"}, "--map-namespace shop: use A_NS=B_NS"},
		{[]string{a, filepath.Join(t.TempDir(), "missing.pb")}, "missing.pb: no such file or directory"},
		{[]string{a, "prod", "--kubeconfig", filepath.Join(t.TempDir(), "none")}, "prod is neither a file or directory here nor a kubeconfig context: --kubeconfig"},
	} {
		// checking if each bad argument fails with its message
		_, err := runDiff(t, tc.args...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: err = %v, want %q", tc.args, err, tc.want)
		}
	}
	// writing a .pb file that isnt a snapshot
	notSnapshot := filepath.Join(t.TempDir(), "x.pb")
	if err := os.WriteFile(notSnapshot, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	// checking if a flag or argument error under --exit-code exits 2, not the 1 of "they differ", wherever --exit-code is on the line
	for _, args := range [][]string{
		{a, a, "--exit-code", "-n", ""},
		{a, a, "--exit-code", "-n", "Shop"},
		{a, a, "-n", "Shop", "--exit-code"},
		{a, a, "--exit-code", "-o", "json"},
		{a, a, "-o", "json", "--exit-code"},
		{a, "--exit-code"},
		{a, a, "--exit-code=true", "--format", "yaml"},
		{a, a, "--exit-code=bogus"},
		{a, a, "-o", "json", "--exit-code=bogus"},
	} {
		_, err := runDiff(t, args...)
		var ee *exitError
		if !errors.As(err, &ee) || ee.code != 2 || ee.err == nil {
			t.Errorf("%q: err = %v, want exit 2 with the error", args, err)
		}
	}
	// checking if --exit-code given as another flag's value isnt read as on, whether the flags parse or not
	for _, args := range [][]string{
		{a, a, "--format", "--exit-code"},
		{a, a, "-n", "--exit-code"},
		{a, "prod", "--kubeconfig", "--exit-code"},
		{a, a, "-o", "json", "--format", "--exit-code"},
		{a, a, "-o", "json", "-n", "--exit-code"},
	} {
		_, err := runDiff(t, args...)
		if err == nil || errors.As(err, new(*exitError)) {
			t.Errorf("%q: err = %v, want a plain error", args, err)
		}
	}
	// checking if a flag error with --exit-code turned back off keeps the plain error
	if _, err := runDiff(t, a, a, "--exit-code", "--exit-code=false", "-n", ""); err == nil || errors.As(err, new(*exitError)) {
		t.Errorf("--exit-code=false: err = %v, want a plain error", err)
	}
	_, err := runDiff(t, a, notSnapshot, "--exit-code")
	var ee *exitError
	// checking if a terminal error under --exit-code exits 2
	if !errors.As(err, &ee) || ee.code != 2 || !strings.Contains(err.Error(), "not a snapshot") {
		t.Errorf("bad snapshot with --exit-code: %v, want exit 2", err)
	}
}

// check that both arguments are checked before either is read, a json snapshot reads like its .pb, a mapped namespace must exist on its side, and an unreadable file says permission denied
func TestDiffArgumentChecks(t *testing.T) {
	dir := t.TempDir()
	// checking if both missing files are reported together
	_, err := runDiff(t, filepath.Join(dir, "foo.pb"), filepath.Join(dir, "prod.json"))
	if err == nil || !strings.Contains(err.Error(), "foo.pb: no such file") || !strings.Contains(err.Error(), "prod.json: no such file") {
		t.Errorf("both missing: %v", err)
	}

	// exporting the corpus to get a .pb and a .json snapshot of one cluster
	root := newRootCmd()
	out := filepath.Join(dir, "out")
	root.SetArgs([]string{"export", "--from-dir", corpusInput, "--cluster-name", "prod", "-o", out})
	root.SetOut(&bytes.Buffer{})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	pb, err := filepath.Glob(filepath.Join(out, "snapshots", "*.pb"))
	if err != nil {
		t.Fatal(err)
	}
	js, err := filepath.Glob(filepath.Join(out, "snapshots", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	// checking if the export wrote one snapshot of each format
	if len(pb) != 1 || len(js) != 1 {
		t.Fatalf("snapshots: %v %v", pb, js)
	}
	// checking if the .pb and its .json compare identical
	text, err := runDiff(t, pb[0], js[0])
	if err != nil || !strings.Contains(text, "No differences.") {
		t.Errorf(".pb against its .json: %v\n%s", err, text)
	}

	// checking if a mapped namespace the side lacks is refused with the ones it has
	_, err = runDiff(t, pb[0], js[0], "--map-namespace", "shpo=shop")
	if err == nil || !strings.Contains(err.Error(), "has no namespace shpo; its namespaces are shop") {
		t.Errorf("mapping a namespace the side lacks: %v", err)
	}

	// checking if file modes apply here, not on windows and not as root, if so an unreadable file must say permission denied
	if runtime.GOOS != "windows" && os.Getuid() != 0 {
		locked := filepath.Join(dir, "locked.pb")
		if err := os.WriteFile(locked, []byte("x"), 0o000); err != nil {
			t.Fatal(err)
		}
		if _, err := runDiff(t, locked, pb[0]); err == nil || !strings.Contains(err.Error(), "can't read it (permission denied)") {
			t.Errorf("unreadable: %v", err)
		}
	}
}

// check that a bare name thats both a directory and a kubeconfig context is an error, while ./name is the directory and context:name the context
func TestDiffResolveAmbiguity(t *testing.T) {
	dir := t.TempDir()
	// writing a kubeconfig with a context named prod and one named by an ARN
	kubeconfig := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(kubeconfig, []byte(`apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: "https://127.0.0.1:1"}}]
users: [{name: u, user: {token: x}}]
contexts: [{name: prod, context: {cluster: c, user: u}}, {name: "arn:aws:eks:us-east-2:111122223333:cluster/prod", context: {cluster: c, user: u}}]
current-context: prod
`), 0o600); err != nil {
		t.Fatal(err)
	}
	// making a directory prod, which clashes with the context, and staging, which doesnt
	if err := os.Mkdir(filepath.Join(dir, "prod"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "staging"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	o := &diffOptions{kubeconfig: kubeconfig}

	// checking if the bare name prod is refused as both
	if _, err := o.resolve("prod"); err == nil || !strings.Contains(err.Error(),
		"prod is both a directory here and a kubeconfig context: write ./prod for the directory, or context:prod for the cluster") {
		t.Errorf("ambiguous: %v", err)
	}
	// checking if each path form names the directory
	for _, arg := range []string{"./prod", "prod/", filepath.Join(dir, "prod")} {
		if sd, err := o.resolve(arg); err != nil || !sd.dir || sd.context != "" {
			t.Errorf("%s: %+v %v, want the directory", arg, sd, err)
		}
	}
	// checking if a bare name that is only a directory is the directory
	if sd, err := o.resolve("staging"); err != nil || !sd.dir {
		t.Errorf("a directory only: %+v %v", sd, err)
	}
	// checking if context: names the context, even with a directory by that name
	if sd, err := o.resolve("context:prod"); err != nil || sd.context != "prod" || sd.path != "" {
		t.Errorf("context:prod: %+v %v", sd, err)
	}
	// checking if only the first context: is stripped, so an ARN context keeps its colons
	if sd, err := o.resolve("context:arn:aws:eks:us-east-2:111122223333:cluster/prod"); err != nil ||
		sd.context != "arn:aws:eks:us-east-2:111122223333:cluster/prod" {
		t.Errorf("an ARN context: %+v %v", sd, err)
	}
	// checking if context: with no name is refused
	if _, err := o.resolve("context:"); err == nil || !strings.Contains(err.Error(), "name the context") {
		t.Errorf("empty context: %v", err)
	}
	// checking if an unknown context is refused
	if _, err := o.resolve("context:nope"); err == nil || !strings.Contains(err.Error(), `no context "nope"`) {
		t.Errorf("unknown context: %v", err)
	}
	// checking if same matches one directory by two paths, and never a directory with a context
	a, _ := o.resolve("./prod")
	b, _ := o.resolve(filepath.Join(dir, "prod"))
	c, _ := o.resolve("context:prod")
	if !a.same(b) || a.same(c) || !c.same(c) {
		t.Error("same: the same directory by two paths is one side; a directory and a context are not")
	}
}

// check that the text output lists lost access apart, with where and how many, and the not compared note with the other limits
func TestPrintLostAccess(t *testing.T) {
	r := diff.Result{A: diff.Side{Label: "then"}, B: diff.Side{Label: "now"}, Identical: 1,
		Limited:    []string{"not compared: ClusterRole, ServiceCIDR, now read with -n"},
		LostAccess: []diff.LostAccess{{Side: "now", Listed: "then", Type: diff.Type{Group: "rbac.authorization.k8s.io", Kind: "RoleBinding"}, Namespace: "shop", Objects: 2}, {Side: "now", Listed: "then", Type: diff.Type{Kind: "Secret"}, Objects: 5}}}
	var out bytes.Buffer
	printDiff(&out, r, 5, false)
	// checking each line the output should have
	for _, want := range []string{"  not compared: ClusterRole, ServiceCIDR, now read with -n\n",
		"Lost access since the earlier snapshot, so these weren't compared:\n  RoleBinding in shop (2 in then)\n  Secret everywhere (5 in then)\n", "No differences."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

// check that the text output names the API groups an agent couldn't read, with the fix, and a control character in them prints as a space
func TestPrintUnreadGroups(t *testing.T) {
	r := diff.Result{A: diff.Side{Label: "then"}, B: diff.Side{Label: "now"}, Identical: 1,
		UnreadGroups: []string{"now: the agent can't read 1 API group: shop.acme.example.com. To read it, run helm upgrade setdrift-agent <chart> -n setdrift --reuse-values\x1b[2J"}}
	var out bytes.Buffer
	printDiff(&out, r, 5, false)
	want := "Not readable by the agent, so not compared:\n  now: the agent can't read 1 API group: shop.acme.example.com. To read it, run helm upgrade setdrift-agent <chart> -n setdrift --reuse-values [2J\n"
	if !strings.Contains(out.String(), want) {
		t.Errorf("output lacks %q:\n%s", want, out.String())
	}
}

// check that the text output lists the ingress classes, CSI drivers and workload identity under the cluster profile, after the counts, as not counted
func TestPrintProfileClasses(t *testing.T) {
	r := diff.Result{A: diff.Side{Label: "eks-prod"}, B: diff.Side{Label: "aks-prod"}, Identical: 1,
		Profile: []diff.NodeChange{{What: "ingress classes", A: "alb, nginx", B: "nginx"}, {What: "default ingress class", A: "alb", B: "nginx"},
			{What: "CSI drivers", A: "ebs.csi.aws.com", B: "disk.csi.azure.com"}, {What: "workload identity", A: "IRSA", B: "Azure Workload Identity"}}}
	var out bytes.Buffer
	printDiff(&out, r, 5, true)
	want := "Cluster profile (shown, not counted as a difference: each cluster has its own infrastructure):\n" +
		"  ingress classes        alb, nginx -> nginx\n" +
		"  default ingress class  alb -> nginx\n" +
		"  CSI drivers            ebs.csi.aws.com -> disk.csi.azure.com\n" +
		"  workload identity      IRSA -> Azure Workload Identity\n"
	// checking if the profile lists them and the comparison still has no differences
	if !strings.Contains(out.String(), want) || !strings.Contains(out.String(), "No differences.") {
		t.Errorf("output lacks %q:\n%s", want, out.String())
	}
}

// writeFeatureSnapshot writes a snapshot of a cluster on a platform known with confidence, with the profile's components given by role and name, and gives back its path
func writeFeatureSnapshot(t *testing.T, name, dist string, comps ...[2]string) string {
	t.Helper()
	p := &snapshotv1alpha1.Profile{}
	for _, c := range comps {
		p.Components = append(p.Components, &snapshotv1alpha1.ProfileComponent{Role: c[0], Name: c[1]})
	}
	s := &snapshotv1alpha1.Snapshot{SchemaVersion: snapshot.SchemaVersion,
		Cluster:   &snapshotv1alpha1.Cluster{Name: name, Classification: &snapshotv1alpha1.Platform{Distribution: dist, Confidence: "high"}},
		Inventory: &snapshotv1alpha1.Inventory{Profile: p}}
	b, err := snapshot.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), name+".pb")
	writeFile(t, path, string(b))
	return path
}

// check that diff of two clouds pairs a feature with its counterpart, and lists one without a counterpart with the other cloud's equivalent, counted by --exit-code and in the SARIF
func TestDiffFeaturePairs(t *testing.T) {
	gmp, amp := [2]string{"observability", "gke-managed-prometheus"}, [2]string{"observability", "azure-managed-prometheus"}
	gke := writeFeatureSnapshot(t, "gke-prod", "gke", gmp, [2]string{"service-mesh", "gke-cloud-service-mesh"})
	aks := writeFeatureSnapshot(t, "aks-dr", "aks", amp)
	out, err := runDiff(t, gke, aks, "--exit-code")
	var ee *exitError
	// checking if the mesh without a counterpart makes --exit-code exit 1
	if !errors.As(err, &ee) || ee.code != 1 {
		t.Fatalf("err = %v, want exit 1:\n%s", err, out)
	}
	want := "No counterpart on the other cloud (1), features one side runs that the other doesn't:\n" +
		"  gke-cloud-service-mesh (GKE's Cloud Service Mesh), in gke-prod, none in aks-dr (aks)\n" +
		"      equivalent on aks: AKS's Istio-based service mesh add-on, turned on with `az aks mesh enable`\n"
	// checking if it says the mesh, and the Prometheus pair shows nowhere
	if !strings.Contains(out, want) || strings.Contains(out, "prometheus") {
		t.Errorf("output lacks %q, or shows the Prometheus pair:\n%s", want, out)
	}
	// the SARIF has the mesh under its own rule
	out, _ = runDiff(t, gke, aks, "--format", "sarif")
	if r, ok := byRule(checkSARIF(t, out))["diff/no-counterpart"]; !ok || !strings.Contains(r.Message.Text, "gke-cloud-service-mesh in gke-prod has no counterpart in aks-dr") {
		t.Errorf("diff/no-counterpart = %+v", r)
	}
	// a counterpart a snapshot can't show is said and not counted
	eks := writeFeatureSnapshot(t, "eks-dr", "eks")
	out, err = runDiff(t, writeFeatureSnapshot(t, "gke-prod", "gke", gmp), eks, "--exit-code")
	if err != nil || !strings.Contains(out, "Counterpart not confirmed (1), shown, not counted:\n  gke-managed-prometheus") ||
		!strings.Contains(out, "equivalent on eks: Amazon Managed Service for Prometheus") || !strings.Contains(out, "No differences.") {
		t.Errorf("err = %v:\n%s", err, out)
	}
}

// writeIdentitySnapshot writes a snapshot of a cluster on a platform known with confidence, with the shop/orders ServiceAccount carrying the annotation given, none when its empty, and gives back its path
func writeIdentitySnapshot(t *testing.T, name, dist, annotation, value string) string {
	t.Helper()
	return writeIdentityInventory(t, name, dist, annotation, value, nil)
}

// writeIdentityInventory writes the snapshot writeIdentitySnapshot does, with the inventory given, and gives back its path
//
//revive:disable-next-line:argument-limit the snapshot's name, platform, annotation and inventory, each case sets them
func writeIdentityInventory(t *testing.T, name, dist, annotation, value string, inv *snapshotv1alpha1.Inventory) string {
	t.Helper()
	meta := `"labels":{"app":"orders"},"name":"orders","namespace":"shop"`
	// checking if it has an identity annotation, if so its set
	if annotation != "" {
		meta = `"annotations":{"` + annotation + `":"` + value + `"},` + meta
	}
	s := &snapshotv1alpha1.Snapshot{SchemaVersion: snapshot.SchemaVersion,
		Cluster: &snapshotv1alpha1.Cluster{Name: name, Classification: &snapshotv1alpha1.Platform{Distribution: dist, Confidence: "high"}},
		Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "v1", Kind: "ServiceAccount", Namespace: "shop", Name: "orders",
			ManifestJson: `{"apiVersion":"v1","kind":"ServiceAccount","metadata":{` + meta + `}}`,
			Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED}}},
		Inventory: inv}
	b, err := snapshot.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), name+".pb")
	writeFile(t, path, string(b))
	return path
}

// check that diff of two clouds pairs a ServiceAccount bound on both sides, not counted, and counts one bound on one side only, in text, JSON and SARIF
func TestDiffIdentityPairs(t *testing.T) {
	eks := writeIdentitySnapshot(t, "eks-prod", "eks", "eks.amazonaws.com/role-arn", "arn:aws:iam::111122223333:role/orders")
	gke := writeIdentitySnapshot(t, "gke-dr", "gke", "iam.gke.io/gcp-service-account", "orders@example-project.iam.gserviceaccount.com")
	out, err := runDiff(t, eks, gke, "--exit-code")
	// checking if the pair isnt counted, and the text names it as bound on both sides
	if err != nil || !strings.Contains(out, "1 differ only in each cluster's own values (name, region, account, workload identity)") || !strings.Contains(out, "No differences.") {
		t.Errorf("err = %v:\n%s", err, out)
	}
	// the JSON keeps both annotations as each cluster's own values, with the reason
	out, _ = runDiff(t, eks, gke, "--format", "json")
	var r diff.Result
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
	if len(r.Changed) != 1 || len(r.Changed[0].EnvFields) != 2 || len(r.Changed[0].Fields) != 0 ||
		!slices.Contains(r.Changed[0].Reasons, "identity bound on both sides: IRSA in eks-prod, GKE Workload Identity in gke-dr") {
		t.Errorf("changed %+v", r.Changed)
	}
	// bound on the EKS side only, it counts, and says the GKE side's direct grants weren't read
	gke = writeIdentitySnapshot(t, "gke-dr", "gke", "", "")
	out, err = runDiff(t, eks, gke, "--exit-code")
	var ee *exitError
	want := "  shop/orders ServiceAccount  (applied by hand)\n" +
		"      identity bound in eks-prod only (IRSA), gke-dr binds none, though its snapshot didn't read Google Cloud (--cloud), so a role GKE grants it directly can't be seen\n" +
		"      metadata.annotations: {\"eks.amazonaws.com/role-arn\":\"arn:aws:iam::111122223333:role/orders\"} -> (none)\n"
	if !errors.As(err, &ee) || ee.code != 1 || !strings.Contains(out, want) {
		t.Errorf("err = %v, output lacks %q:\n%s", err, want, out)
	}
	out, _ = runDiff(t, eks, gke, "--format", "sarif")
	if r, ok := byRule(checkSARIF(t, out))["diff/changed"]; !ok || !strings.Contains(r.Message.Text, "ServiceAccount shop/orders differs between eks-prod and gke-dr: metadata.annotations") {
		t.Errorf("diff/changed = %+v", r)
	}
	// bound by an EKS Pod Identity association, the manifests match and the binding shows as a field of its own
	eks = writeIdentityInventory(t, "eks-prod", "eks", "", "", &snapshotv1alpha1.Inventory{Aws: &snapshotv1alpha1.AwsInventory{
		PodIdentityAssociations: []*snapshotv1alpha1.PodIdentityAssociation{{Namespace: "shop", ServiceAccount: "orders", RoleArn: "arn:aws:iam::111122223333:role/orders"}}}})
	aks := writeIdentitySnapshot(t, "aks-dr", "aks", "", "")
	out, err = runDiff(t, eks, aks, "--exit-code")
	want = "  shop/orders ServiceAccount  (applied by hand)\n" +
		"      identity bound in eks-prod only (EKS Pod Identity), aks-dr binds none\n" +
		"      (identity) binding: \"EKS Pod Identity\" -> (none)\n"
	if !errors.As(err, &ee) || ee.code != 1 || !strings.Contains(out, want) {
		t.Errorf("err = %v, output lacks %q:\n%s", err, want, out)
	}
}

// check that the text output marks a resource whose identity was paired in the list of those differing only in each cluster's own values
func TestPrintIdentityPaired(t *testing.T) {
	sa := diff.Object{Key: diff.Key{Kind: "ServiceAccount", Namespace: "shop", Name: "orders"}}
	r := diff.Result{A: diff.Side{Label: "eks-prod"}, B: diff.Side{Label: "aks-dr"},
		Changed: []diff.Change{{A: sa, B: sa, EnvFields: []diff.Field{{Path: "metadata.annotations"}}, Reasons: []string{diff.IdentityPaired + ": IRSA in eks-prod, Azure Workload Identity in aks-dr"}}},
		OnlyA:   []diff.Object{{Key: diff.Key{Kind: "ConfigMap", Namespace: "shop", Name: "web"}, Manager: "applied by hand"}}}
	var out bytes.Buffer
	printDiff(&out, r, 5, false)
	// checking if the count line and the list both say it
	for _, want := range []string{"1 differ only in each cluster's own values (name, region, account, workload identity)",
		"Differ only in each cluster's own values (1): shop/orders ServiceAccount (identity bound on both sides)\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

// writeCloudSnapshot writes a snapshot of a cluster on a platform known with confidence, with the shop resources given as kind and manifest, and gives back its path
func writeCloudSnapshot(t *testing.T, name, dist string, objs ...[2]string) string {
	t.Helper()
	s := &snapshotv1alpha1.Snapshot{SchemaVersion: snapshot.SchemaVersion,
		Cluster: &snapshotv1alpha1.Cluster{Name: name, Classification: &snapshotv1alpha1.Platform{Distribution: dist, Confidence: "high"}},
		// read across the whole cluster, so a side with no IngressClass holds none for certain
		Scope: &snapshotv1alpha1.ReadScope{Mode: snapshot.ScopeCluster}}
	// a GKE side read its cluster from the cloud, with the HttpLoadBalancing add-on on, so its Ingress controller runs
	if dist == "gke" {
		s.Inventory = &snapshotv1alpha1.Inventory{Gcp: &snapshotv1alpha1.GcpInventory{KubernetesVersion: "1.33.5-gke.1000", Addons: []string{"httpLoadBalancing"}}}
	}
	for _, o := range objs {
		api := map[string]string{"Ingress": "networking.k8s.io/v1"}[o[0]]
		if api == "" {
			api = "v1"
		}
		s.Resources = append(s.Resources, &snapshotv1alpha1.Resource{ApiVersion: api, Kind: o[0], Namespace: "shop", Name: "web", ManifestJson: o[1],
			Provenance: &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED}})
	}
	b, err := snapshot.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), name+".pb")
	writeFile(t, path, string(b))
	return path
}

// check that diff of two clouds sets apart a claim's class of the same tier, a counterpart ingress class and each cloud's load balancer settings, and names them in the text
func TestDiffCloudPairs(t *testing.T) {
	pvc := func(cls string) [2]string {
		return [2]string{"PersistentVolumeClaim", `{"apiVersion":"v1","kind":"PersistentVolumeClaim","metadata":{"name":"web","namespace":"shop"},"spec":{"storageClassName":"` + cls + `"}}`}
	}
	ing := func(meta, spec string) [2]string {
		return [2]string{"Ingress", `{"apiVersion":"networking.k8s.io/v1","kind":"Ingress","metadata":{` + meta + `"name":"web","namespace":"shop"},"spec":{` + spec + `"rules":[]}}`}
	}
	eks := writeCloudSnapshot(t, "eks-prod", "eks", pvc("gp3"), ing(`"annotations":{"alb.ingress.kubernetes.io/scheme":"internet-facing"},`, `"ingressClassName":"alb",`))
	gke := writeCloudSnapshot(t, "gke-dr", "gke", pvc("standard-rwo"), ing(`"annotations":{"kubernetes.io/ingress.class":"gce"},`, ""))
	out, err := runDiff(t, eks, gke, "--exit-code")
	if want := "2 differ only in each cluster's own values (name, region, account, storage class, ingress class, load balancer settings)"; err != nil || !strings.Contains(out, want) || !strings.Contains(out, "No differences.") {
		t.Errorf("err = %v, output lacks %q:\n%s", err, want, out)
	}
	// with a ConfigMap in one side only, the list of those differing only in each cluster's own values names what each pairing set apart
	eks = writeCloudSnapshot(t, "eks-prod", "eks", pvc("gp3"), ing(`"annotations":{"alb.ingress.kubernetes.io/scheme":"internet-facing"},`, `"ingressClassName":"alb",`),
		[2]string{"ConfigMap", `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"web","namespace":"shop"}}`})
	out, _ = runDiff(t, eks, gke)
	for _, want := range []string{"shop/web Ingress.networking.k8s.io (ingress class paired) (each cloud's load balancer settings)", "shop/web PersistentVolumeClaim (storage class paired)"} {
		if !strings.Contains(out, want) {
			t.Errorf("err = %v, output lacks %q:\n%s", err, want, out)
		}
	}
	// a premium class against a general one counts, and says both tiers
	gke = writeCloudSnapshot(t, "gke-dr", "gke", pvc("premium-rwo"))
	eks = writeCloudSnapshot(t, "eks-prod", "eks", pvc("gp3"))
	out, err = runDiff(t, eks, gke, "--exit-code")
	want := "      storage tier differs: gp3 is general-ssd in eks-prod, premium-rwo is premium-ssd in gke-dr\n"
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 1 || !strings.Contains(out, want) {
		t.Errorf("err = %v, output lacks %q:\n%s", err, want, out)
	}
}

// check that the text output lists node pools under the cluster profile, the pools paired by taints or by a spot label across clouds named as such, and not counted
func TestPrintProfilePools(t *testing.T) {
	r := diff.Result{A: diff.Side{Label: "eks-prod"}, B: diff.Side{Label: "aks-prod"}, Identical: 1,
		Profile: []diff.NodeChange{{What: "node pools", A: "batch", B: "spot"}, {What: "node pool paired by taints", A: "system", B: "agentpool"},
			{What: "node pool paired by spot label", A: "batch-spot", B: "spotpool"},
			{What: "node pool gpu taints", A: "nvidia.com/gpu:NoSchedule", B: "nvidia.com/gpu:NoSchedule, sku=gpu:NoSchedule"}}}
	var out bytes.Buffer
	printDiff(&out, r, 5, true)
	want := "Cluster profile (shown, not counted as a difference: each cluster has its own infrastructure):\n" +
		"  node pools                      batch -> spot\n" +
		"  node pool paired by taints      system -> agentpool\n" +
		"  node pool paired by spot label  batch-spot -> spotpool\n" +
		"  node pool gpu taints            nvidia.com/gpu:NoSchedule -> nvidia.com/gpu:NoSchedule, sku=gpu:NoSchedule\n"
	// checking if the profile lists the pools and the comparison still has no differences
	if !strings.Contains(out.String(), want) || !strings.Contains(out.String(), "No differences.") {
		t.Errorf("output lacks %q:\n%s", want, out.String())
	}
}

// check that on one EKS cluster at two times, a Karpenter NodePool moved from spot to on-demand counts as a difference on that NodePool
// the cluster profile leaves Karpenter pools out of its spot row (spot_varies), so this counted difference is what shows the change
func TestDiffNodePoolCapacityType(t *testing.T) {
	// snap writes a snapshot of eks-prod holding the batch NodePool with the given capacity type and gives back its path
	snap := func(name, capacity string) string {
		manifest := `{"apiVersion":"karpenter.sh/v1","kind":"NodePool","metadata":{"name":"batch"},"spec":{"template":{"spec":{` +
			`"nodeClassRef":{"group":"karpenter.k8s.aws","kind":"EC2NodeClass","name":"default"},"requirements":[` +
			`{"key":"karpenter.sh/capacity-type","operator":"In","values":["` + capacity + `"]},` +
			`{"key":"kubernetes.io/arch","operator":"In","values":["amd64"]}]}}}}`
		s := &snapshotv1alpha1.Snapshot{SchemaVersion: snapshot.SchemaVersion,
			Cluster: &snapshotv1alpha1.Cluster{Name: "eks-prod", Classification: &snapshotv1alpha1.Platform{Distribution: "eks", Confidence: "high"}},
			Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "karpenter.sh/v1", Kind: "NodePool", Name: "batch", ManifestJson: manifest,
				Provenance: &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED}}}}
		b, err := snapshot.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), name+".pb")
		writeFile(t, path, string(b))
		return path
	}
	before, after := snap("before", "spot"), snap("after", "on-demand")
	out, err := runDiff(t, before, after, "--format", "json")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var r diff.Result
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	// checking if the NodePool is the one counted difference
	if d, _ := r.Counts(); d != 1 || len(r.Changed) != 1 || r.Changed[0].A.Key.Kind != "NodePool" || r.Changed[0].A.Key.Name != "batch" {
		t.Fatalf("want the batch NodePool as the one difference, got %d:\n%s", d, out)
	}
	// checking if the text output names the NodePool and its capacity type going from spot to on-demand
	text, err := runDiff(t, before, after, "--exit-code")
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 1 {
		t.Errorf("--exit-code: err = %v, want exit 1", err)
	}
	for _, want := range []string{"NodePool.karpenter.sh batch", `spec.template.spec.requirements[0].values[0]: "spot" -> "on-demand"`} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
}

// check that a change to an EKS Auto Mode built-in NodePool is held as EKS's own and not counted, while the same change to a NodePool of yours is
// the built-in general-purpose pool is as AWS documents it, https://docs.aws.amazon.com/eks/latest/userguide/set-builtin-node-pools.html and https://docs.aws.amazon.com/eks/latest/best-practices/automode.html,
// on-demand C, M and R instances on amd64 Linux, a 10% disruption budget, the default NodeClass, and the docs give its instance generation as both 4 and 5, so the change is AWS moving it from 4 to 5
// its markers are the ones eksEvidence in pkg/provenance/provenance.go reads, the managed-by label set to eks and the eks-auto-mode field manager, the Karpenter Auto Mode runs, see eksManagers there
func TestDiffAutoModeBuiltinNodePool(t *testing.T) {
	// pool writes the general-purpose NodePool with the given instance generation, as EKS sets it when builtin, or as your own after the built-in pools are off
	pool := func(generation string, builtin bool) string {
		meta := "  name: general-purpose\n"
		if builtin {
			meta += "  labels:\n    app.kubernetes.io/managed-by: eks\n" +
				"  managedFields:\n  - manager: eks-auto-mode\n    operation: Apply\n    apiVersion: karpenter.sh/v1\n    fieldsType: FieldsV1\n" +
				"    fieldsV1: {\"f:metadata\": {\"f:labels\": {\"f:app.kubernetes.io/managed-by\": {}}}, \"f:spec\": {}}\n"
		}
		return "apiVersion: karpenter.sh/v1\nkind: NodePool\nmetadata:\n" + meta + `spec:
  disruption:
    budgets:
    - nodes: 10%
    consolidateAfter: 30s
    consolidationPolicy: WhenEmptyOrUnderutilized
  template:
    spec:
      expireAfter: 336h
      nodeClassRef:
        group: eks.amazonaws.com
        kind: NodeClass
        name: default
      requirements:
      - {key: karpenter.sh/capacity-type, operator: In, values: [on-demand]}
      - {key: eks.amazonaws.com/instance-category, operator: In, values: [c, m, r]}
      - {key: eks.amazonaws.com/instance-generation, operator: Gt, values: ["` + generation + `"]}
      - {key: kubernetes.io/arch, operator: In, values: [amd64]}
      - {key: kubernetes.io/os, operator: In, values: [linux]}
      terminationGracePeriod: 24h0m0s
`
	}
	// dir writes a directory of the shop's manifests holding the NodePool and gives back its path
	dir := func(nodePool string) string {
		d := t.TempDir()
		writeFile(t, filepath.Join(d, "nodepool.yaml"), nodePool)
		writeFile(t, filepath.Join(d, "shop.yaml"), "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: shop-settings\n  namespace: shop\ndata:\n  currency: USD\n")
		return d
	}
	// going over the built-in pool and your own of the same name, and how many differences each change counts
	for name, tc := range map[string]struct {
		builtin  bool
		want     int
		platform int
	}{
		"built-in": {true, 0, 1},
		"your own": {false, 1, 0},
	} {
		t.Run(name, func(t *testing.T) {
			before, after := dir(pool("4", tc.builtin)), dir(pool("5", tc.builtin))
			out, err := runDiff(t, before, after, "--format", "json")
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			var r diff.Result
			if err := json.Unmarshal([]byte(out), &r); err != nil {
				t.Fatalf("not JSON: %v\n%s", err, out)
			}
			// checking if the change counts as it should, and if the built-in pool is counted as EKS's own on each side
			if d, _ := r.Counts(); d != tc.want || r.A.PlatformObjects != tc.platform || r.B.PlatformObjects != tc.platform {
				t.Fatalf("differences = %d, platform objects = %d and %d, want %d and %d:\n%s", d, r.A.PlatformObjects, r.B.PlatformObjects, tc.want, tc.platform, out)
			}
			// checking if a counted difference is the NodePool
			if tc.want == 1 && (len(r.Changed) != 1 || r.Changed[0].A.Key.Kind != "NodePool" || r.Changed[0].A.Key.Name != "general-purpose") {
				t.Fatalf("want the general-purpose NodePool as the one difference:\n%s", out)
			}
			// checking if --exit-code agrees, 0 when the only change is EKS's, 1 when its yours
			text, err := runDiff(t, before, after, "--exit-code")
			var ee *exitError
			if tc.want == 0 && (err != nil || !strings.Contains(text, "No differences.")) {
				t.Errorf("--exit-code: err = %v, want none and no differences:\n%s", err, text)
			}
			if tc.want == 1 && (!errors.As(err, &ee) || ee.code != 1 || !strings.Contains(text, "NodePool.karpenter.sh general-purpose")) {
				t.Errorf("--exit-code: err = %v, want exit 1 naming the NodePool:\n%s", err, text)
			}
		})
	}
}

// check that two snapshots of one EKS cluster from a build past v0.6.1's tag, as make build stamps them, show ACK's Route 53 controller in the components line
// git describe reads as a pre-release of v0.6.1, which records no features, so this is what keeps a dev build's features from being left out
func TestDiffDevBuildFeatures(t *testing.T) {
	// snap writes a snapshot of eks-prod stamped with a build past v0.6.1, holding the shop HostedZone when zone is set, and gives back its path
	snap := func(name string, zone bool) string {
		s := &snapshotv1alpha1.Snapshot{SchemaVersion: snapshot.SchemaVersion,
			Producer: &snapshotv1alpha1.Producer{Name: "setdrift-cli", Version: "v0.6.1-57-g1234abc"},
			Cluster:  &snapshotv1alpha1.Cluster{Name: "eks-prod", Classification: &snapshotv1alpha1.Platform{Distribution: "eks", Confidence: "high"}}}
		var objs []*resource.Object
		if zone {
			manifest := `{"apiVersion":"route53.services.k8s.aws/v1alpha1","kind":"HostedZone","metadata":{"name":"shop","namespace":"shop"},"spec":{"name":"shop.acme.example"}}`
			s.Resources = append(s.Resources, &snapshotv1alpha1.Resource{ApiVersion: "route53.services.k8s.aws/v1alpha1", Kind: "HostedZone", Namespace: "shop", Name: "shop",
				ManifestJson: manifest, Provenance: &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED}})
			objs = append(objs, resource.New(&unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "route53.services.k8s.aws/v1alpha1", "kind": "HostedZone", "metadata": map[string]any{"name": "shop", "namespace": "shop"},
			}}))
		}
		// invoking profile.Build for the profile a snapshot of these objects keeps, its defined in pkg/profile/profile.go
		s.Inventory = &snapshotv1alpha1.Inventory{Profile: profile.Build(objs)}
		b, err := snapshot.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), name+".pb")
		writeFile(t, path, string(b))
		return path
	}
	out, err := runDiff(t, snap("before", false), snap("after", true), "--format", "json")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var r diff.Result
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	// checking if the components line shows ACK's Route 53 controller on the later side
	if !slices.ContainsFunc(r.Profile, func(c diff.NodeChange) bool {
		return c.What == "components" && strings.Contains(c.B, "dns-records: ack-route53") && !strings.Contains(c.A, "ack-route53")
	}) {
		t.Errorf("want the dns-records component change, got %+v", r.Profile)
	}
}

// writeSnap takes a test, a file name, a snapshot's version, cloud and objects, and writes the snapshot of a cluster on that cloud holding the profile the current code builds from them, giving back its path
// AKS's coredns-custom is listed as the pipeline lists it, after the platform is known
//
//revive:disable-next-line:argument-limit the snapshot's file, version, cloud and objects, each test's sides differ in all of them
func writeSnap(t *testing.T, name, version, cloud string, objs ...map[string]any) string {
	t.Helper()
	cluster := &snapshotv1alpha1.Cluster{Name: "shop-prod", Classification: &snapshotv1alpha1.Platform{Distribution: cloud, Confidence: "high"}}
	s := &snapshotv1alpha1.Snapshot{SchemaVersion: snapshot.SchemaVersion, Producer: &snapshotv1alpha1.Producer{Name: "setdrift-cli", Version: version}, Cluster: cluster}
	var ros []*resource.Object
	for _, o := range objs {
		ros = append(ros, resource.New(&unstructured.Unstructured{Object: o}))
	}
	// invoking profile.Build, profile.AddDNS and profile.AddLoadBalancers for the profile a snapshot of these objects keeps, as the pipeline does, theyre defined in pkg/profile
	p := profile.AddDNS(profile.Build(ros), cluster, profile.CloudDNSConfigMaps(ros))
	s.Inventory = &snapshotv1alpha1.Inventory{Profile: profile.AddLoadBalancers(p, cluster, profile.LoadBalancerServices(ros))}
	b, err := snapshot.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), name+".pb")
	writeFile(t, path, string(b))
	return path
}

// deployment gives back a Deployment of the namespace and name running the image
func deployment(ns, name, image string) map[string]any {
	return map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": name, "namespace": ns},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "main", "image": image}}}}}}
}

// diffComponents takes two snapshot paths, diffs them and gives back the components line, both sides empty when theres none
func diffComponents(t *testing.T, a, b string) diff.NodeChange {
	t.Helper()
	return diffProfileRow(t, a, b, "components")
}

// diffProfileRow takes two snapshot paths and a profile line, like network plugin, diffs them and gives back that line, both sides empty when theres none
func diffProfileRow(t *testing.T, a, b, what string) diff.NodeChange {
	t.Helper()
	out, err := runDiff(t, a, b, "--format", "json")
	if err != nil && !strings.HasPrefix(out, "{") {
		t.Fatalf("%v\n%s", err, out)
	}
	var r diff.Result
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	for _, c := range r.Profile {
		if c.What == what {
			return c
		}
	}
	return diff.NodeChange{}
}

// check that the AWS Load Balancer Controller or Auto Mode added between two snapshots of an EKS cluster leaves an older Service naming no class with the AWS cloud provider's load balancer
// both set a class only when a Service is created, so the diff shows the controller or Auto Mode added and nothing about the Service
func TestDiffEKSNoClassServiceStays(t *testing.T) {
	web := map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": map[string]any{"name": "web", "namespace": "shop"}, "spec": map[string]any{"type": "LoadBalancer"}}
	lbc := deployment("kube-system", "aws-load-balancer-controller", "public.ecr.aws/eks/aws-load-balancer-controller:v2.13.0")
	nodeClass := map[string]any{"apiVersion": "eks.amazonaws.com/v1", "kind": "NodeClass", "metadata": map[string]any{"name": "default"}}
	for _, tc := range []struct {
		name  string
		added map[string]any
		want  string
	}{
		{"the AWS Load Balancer Controller", lbc, "load-balancer: aws-load-balancer-controller"},
		{"Auto Mode", nodeClass, "node-autoscaling: eks-auto-mode"},
	} {
		before := writeSnap(t, "before", "v0.7.0", "eks", web)
		after := writeSnap(t, "after", "v0.7.0", "eks", web, tc.added)
		c := diffComponents(t, before, after)
		a, b := strings.Split(c.A, ", "), strings.Split(c.B, ", ")
		// checking both sides list the cloud provider's load balancer for shop/web and never Auto Mode's
		for _, side := range [][]string{a, b} {
			if !slices.Contains(side, "load-balancer: eks-cloud-provider-load-balancer") || slices.Contains(side, "load-balancer: eks-auto-mode-load-balancing") {
				t.Errorf("%s added: components %+v, want eks-cloud-provider-load-balancer on both sides and no eks-auto-mode-load-balancing", tc.name, c)
			}
		}
		// checking the later side is the earlier one with only the added component
		var added []string
		for _, n := range b {
			if !slices.Contains(a, n) {
				added = append(added, n)
			}
		}
		if len(a) != len(b)-1 || !slices.Equal(added, []string{tc.want}) {
			t.Errorf("%s added: components %+v, want only %s added", tc.name, c, tc.want)
		}
	}
}

// check that a v0.6.1 snapshot against a current one of a cluster on the same cloud shows no components row for what v0.6.1 never listed, AKS's coredns-custom, EKS Auto Mode and identity agents
// and that two current snapshots still show them
func TestDiffOldSnapshotNewComponents(t *testing.T) {
	coredns := deployment("kube-system", "coredns", "mcr.microsoft.com/oss/kubernetes/coredns:v1.11.3")
	custom := map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "coredns-custom", "namespace": "kube-system"},
		"data": map[string]any{"shop.server": "shop.acme.example:53 {\n  forward . 10.0.0.10\n}\n"}}
	webhook := deployment("kube-system", "azure-wi-webhook-controller-manager", "mcr.microsoft.com/oss/azure/workload-identity/webhook:v1.5.0")
	nodeClass := map[string]any{"apiVersion": "eks.amazonaws.com/v1", "kind": "NodeClass", "metadata": map[string]any{"name": "default"}}
	podIdentity := deployment("kube-system", "eks-pod-identity-agent", "602401143452.dkr.ecr.us-west-2.amazonaws.com/eks/eks-pod-identity-agent:v0.1.29")
	for _, tc := range []struct {
		cloud string
		added []map[string]any
		want  string
	}{
		{"aks", []map[string]any{custom, webhook}, "dns: aks-coredns-custom, dns: coredns, identity: azure-workload-identity"},
		{"eks", []map[string]any{nodeClass, podIdentity}, "dns: coredns, identity: eks-pod-identity-agent, node-autoscaling: eks-auto-mode"},
	} {
		current := writeSnap(t, "current", "v0.7.0", tc.cloud, append([]map[string]any{coredns}, tc.added...)...)
		// checking the v0.6.1 snapshot against the current one both ways, neither shows a components row
		old := writeSnap(t, "old", "v0.6.1", tc.cloud, coredns)
		if c := diffComponents(t, old, current); c.What != "" {
			t.Errorf("%s: v0.6.1 then current shows components %+v, want none", tc.cloud, c)
		}
		if c := diffComponents(t, current, old); c.What != "" {
			t.Errorf("%s: current then v0.6.1 shows components %+v, want none", tc.cloud, c)
		}
		// checking two current snapshots, the later one with them shows them
		if c := diffComponents(t, writeSnap(t, "before", "v0.7.0", tc.cloud, coredns), current); c.A != "dns: coredns" || c.B != tc.want {
			t.Errorf("%s: two current snapshots show components %+v, want %s on the later side", tc.cloud, c, tc.want)
		}
	}
}

// check that an EKS Auto Mode cluster whose NodeClass names a Corefile ConfigMap and an AKS cluster with coredns-custom are a DNS pair, no gap either way,
// and that without coredns-custom the Auto Mode Corefile is shown as a gap the snapshots can't confirm, naming AKS's coredns-custom
func TestDiffAutoModeCoreDNS(t *testing.T) {
	nodeClass := map[string]any{"apiVersion": "eks.amazonaws.com/v1", "kind": "NodeClass", "metadata": map[string]any{"name": "shop"},
		"spec": map[string]any{"role": "shop-nodes", "advancedNetworking": map[string]any{"coredns": map[string]any{"configMapRef": map[string]any{"name": "shop-coredns"}}}}}
	corefile := map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "shop-coredns", "namespace": "kube-system"},
		"data": map[string]any{"Corefile": ".:53 {\n    kubernetes cluster.local in-addr.arpa ip6.arpa {\n        kubeconfig /etc/kubernetes/coredns/kubeconfig\n    }\n    forward . /etc/resolv.conf\n}\nshop.acme.example:53 {\n    forward . 10.0.0.2\n}\n"}}
	custom := map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "coredns-custom", "namespace": "kube-system"},
		"data": map[string]any{"shop.server": "shop.acme.example:53 {\n  forward . 10.0.0.2\n}\n"}}
	eks := writeSnap(t, "eks", "v0.7.0", "eks", nodeClass, corefile)
	// result diffs the two snapshots and gives back the result
	result := func(a, b string) diff.Result {
		out, err := runDiff(t, a, b, "--format", "json")
		if err != nil && !strings.HasPrefix(out, "{") {
			t.Fatalf("%v\n%s", err, out)
		}
		var r diff.Result
		if err := json.Unmarshal([]byte(out), &r); err != nil {
			t.Fatalf("not JSON: %v\n%s", err, out)
		}
		return r
	}
	// dnsGaps gives back the DNS customization gaps, counted or not
	dnsGaps := func(r diff.Result) []diff.FeatureGap {
		var out []diff.FeatureGap
		for _, g := range append(r.NoCounterpart, r.CounterpartUnknown...) {
			if strings.Contains(g.Feature, "coredns") {
				out = append(out, g)
			}
		}
		return out
	}
	aks := writeSnap(t, "aks", "v0.7.0", "aks", custom)
	// checking both directions with coredns-custom on AKS, theyre a pair
	if g := dnsGaps(result(eks, aks)); len(g) != 0 {
		t.Errorf("EKS Auto Mode and AKS with coredns-custom: gaps %+v, want none", g)
	}
	if g := dnsGaps(result(aks, eks)); len(g) != 0 {
		t.Errorf("AKS with coredns-custom and EKS Auto Mode: gaps %+v, want none", g)
	}
	// checking AKS without coredns-custom, the Auto Mode Corefile is shown, not counted, and names coredns-custom
	g := dnsGaps(result(eks, writeSnap(t, "aks-bare", "v0.7.0", "aks")))
	if len(g) != 1 || g[0].Feature != "eks-auto-mode-coredns-custom" || g[0].Why == "" || !slices.Equal(g[0].Counterparts, []string{"aks-coredns-custom"}) {
		t.Errorf("EKS Auto Mode and AKS without coredns-custom: gaps %+v, want the Auto Mode Corefile, not counted", g)
	}
}

// check that two v0.6.1 snapshots still show every component v0.6.1 could list, as v0.6.1's own diff does, nothing is left out when neither side is current
func TestDiffOldSnapshotPair(t *testing.T) {
	// snap writes a v0.6.1 snapshot of shop-prod with the components and gives back its path
	snap := func(name string, cs ...string) string {
		p := &snapshotv1alpha1.Profile{}
		for _, c := range cs {
			p.Components = append(p.Components, &snapshotv1alpha1.ProfileComponent{Role: "addon", Name: c})
		}
		s := &snapshotv1alpha1.Snapshot{SchemaVersion: snapshot.SchemaVersion, Producer: &snapshotv1alpha1.Producer{Name: "setdrift-cli", Version: "v0.6.1"},
			Cluster:   &snapshotv1alpha1.Cluster{Name: "shop-prod", Classification: &snapshotv1alpha1.Platform{Distribution: "eks", Confidence: "high"}},
			Inventory: &snapshotv1alpha1.Inventory{Profile: p}}
		b, err := snapshot.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), name+".pb")
		writeFile(t, path, string(b))
		return path
	}
	// v0.6.1's 48 component names, as since_test.go in pkg/profile lists them
	all := []string{"argo-cd", "aws-ebs-csi-driver", "aws-efs-csi-driver", "aws-load-balancer-controller", "aws-vpc-cni", "azure-cni", "azuredisk-csi-driver",
		"calico", "cert-manager", "cilium", "cluster-autoscaler", "contour", "coredns", "datadog", "envoy-gateway", "external-dns", "external-secrets",
		"flannel", "fluent-bit", "flux", "gatekeeper", "gcp-pd-csi-driver", "gke-dataplane-v2", "gke-netd", "grafana-alloy", "haproxy-ingress",
		"ingress-nginx", "istio", "karpenter", "keda", "kindnet", "kong", "kube-dns", "kube-proxy", "kyverno", "linkerd", "local-path-provisioner",
		"longhorn", "metrics-server", "opentelemetry-collector", "prometheus-operator", "rook-ceph", "secrets-store-csi-driver", "traefik", "vault",
		"velero", "vertical-pod-autoscaler", "weave"}
	c := diffComponents(t, snap("before", all...), snap("after"))
	var want []string
	for _, n := range all {
		want = append(want, "addon: "+n)
	}
	if c.A != strings.Join(want, ", ") || c.B != "-" {
		t.Errorf("components %+v, want all 48 on the earlier side", c)
	}
}

// writeOldSnap takes a test, a file name, a cloud and the profile v0.6.1 kept of a cluster on it, and writes a v0.6.1 snapshot holding it, giving back its path
func writeOldSnap(t *testing.T, name, cloud string, p *snapshotv1alpha1.Profile) string {
	t.Helper()
	s := &snapshotv1alpha1.Snapshot{SchemaVersion: snapshot.SchemaVersion, Producer: &snapshotv1alpha1.Producer{Name: "setdrift-cli", Version: "v0.6.1"},
		Cluster:   &snapshotv1alpha1.Cluster{Name: "shop-prod", Classification: &snapshotv1alpha1.Platform{Distribution: cloud, Confidence: "high"}},
		Inventory: &snapshotv1alpha1.Inventory{Profile: p}}
	b, err := snapshot.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), name+".pb")
	writeFile(t, path, string(b))
	return path
}

// oldProfile gives back a profile as v0.6.1 kept it, with its network plugins and each component as role, name and the workload v0.6.1 found it in
func oldProfile(cni string, cs ...[3]string) *snapshotv1alpha1.Profile {
	p := &snapshotv1alpha1.Profile{Network: &snapshotv1alpha1.ProfileNetwork{Cni: cni}}
	for _, c := range cs {
		p.Components = append(p.Components, &snapshotv1alpha1.ProfileComponent{Role: c[0], Name: c[1], Workload: c[2]})
	}
	return p
}

// daemonSet gives back a DaemonSet of the namespace and name running the image
func daemonSet(ns, name, image string) map[string]any {
	o := deployment(ns, name, image)
	o["kind"] = "DaemonSet"
	return o
}

// check that a v0.6.1 snapshot against a current one of the same cluster shows no components or network plugin row for what v0.6.1 named differently or never listed
// GKE's Dataplane V2 and Cloud Logging, which v0.6.1 listed as cilium and fluent-bit, AKS's Istio and application routing add-ons, which it listed as istio, and Azure CNI powered by Cilium, which it didnt know
func TestDiffOldSnapshotRenamed(t *testing.T) {
	coredns := deployment("kube-system", "coredns", "mcr.microsoft.com/oss/kubernetes/coredns:v1.11.3")
	cns := daemonSet("kube-system", "azure-cns", "mcr.microsoft.com/containernetworking/azure-cns:v1.6.13")
	for _, tc := range []struct {
		name, cloud string
		old         *snapshotv1alpha1.Profile
		current     []map[string]any
	}{
		{"GKE Dataplane V2 and Cloud Logging", "gke",
			oldProfile("cilium", [3]string{"cni", "cilium", "apps/DaemonSet kube-system/anetd"}, [3]string{"observability", "fluent-bit", "apps/DaemonSet kube-system/fluentbit-gke"},
				[3]string{"dns", "coredns", "apps/Deployment kube-system/coredns"}),
			[]map[string]any{daemonSet("kube-system", "anetd", "gke.gcr.io/cilium/cilium:v1.14.4-gke.1"), daemonSet("kube-system", "fluentbit-gke", "gke.gcr.io/fluent-bit:v1.8.12-gke.30"), coredns}},
		{"AKS Istio add-on", "aks",
			oldProfile("azure-cni", [3]string{"cni", "azure-cni", "apps/DaemonSet kube-system/azure-cns"}, [3]string{"service-mesh", "istio", "apps/Deployment aks-istio-system/istiod-asm-1-24"},
				[3]string{"dns", "coredns", "apps/Deployment kube-system/coredns"}),
			[]map[string]any{cns, deployment("aks-istio-system", "istiod-asm-1-24", "mcr.microsoft.com/oss/istio/pilot:1.24.3"), coredns}},
		{"AKS application routing", "aks",
			oldProfile("azure-cni", [3]string{"cni", "azure-cni", "apps/DaemonSet kube-system/azure-cns"}, [3]string{"service-mesh", "istio", "apps/Deployment aks-istio-system/istiod"},
				[3]string{"dns", "coredns", "apps/Deployment kube-system/coredns"}),
			[]map[string]any{cns, deployment("aks-istio-system", "istiod", "mcr.microsoft.com/oss/istio/pilot:1.26.2"), coredns}},
		{"AKS Cilium", "aks",
			oldProfile("azure-cni", [3]string{"cni", "azure-cni", "apps/DaemonSet kube-system/azure-cns"}, [3]string{"dns", "coredns", "apps/Deployment kube-system/coredns"}),
			[]map[string]any{cns, daemonSet("kube-system", "cilium", "mcr.microsoft.com/containernetworking/cilium/cilium-distroless:1.16.6"), coredns}},
	} {
		old, current := writeOldSnap(t, "old", tc.cloud, tc.old), writeSnap(t, "current", "v0.7.0", tc.cloud, tc.current...)
		// checking both ways, neither the components nor the network plugin line shows
		for _, what := range []string{"components", "network plugin"} {
			if c := diffProfileRow(t, old, current, what); c.What != "" {
				t.Errorf("%s: v0.6.1 then current shows %s %+v, want none", tc.name, what, c)
			}
			if c := diffProfileRow(t, current, old, what); c.What != "" {
				t.Errorf("%s: current then v0.6.1 shows %s %+v, want none", tc.name, what, c)
			}
		}
	}
	// two current snapshots still show Azure CNI powered by Cilium on the later side
	before := writeSnap(t, "before", "v0.7.0", "aks", cns, coredns)
	after := writeSnap(t, "after", "v0.7.0", "aks", cns, daemonSet("kube-system", "cilium", "mcr.microsoft.com/containernetworking/cilium/cilium-distroless:1.16.6"), coredns)
	if c := diffProfileRow(t, before, after, "network plugin"); c.A != "azure-cni" || c.B != "azure-cni, azure-cni-cilium" {
		t.Errorf("two current snapshots show network plugin %+v, want azure-cni-cilium on the later side", c)
	}
}

// check that Cilium and Istio run yourself still show against a v0.6.1 snapshot, theyre not the cloud's, only where one side runs them
func TestDiffOldSnapshotOwnCiliumIstio(t *testing.T) {
	coredns := deployment("kube-system", "coredns", "mcr.microsoft.com/oss/kubernetes/coredns:v1.11.3")
	for _, tc := range []struct {
		name, cloud, what, want string
		old                     *snapshotv1alpha1.Profile
		current                 []map[string]any
	}{
		// v0.6.1 saw GKE's Dataplane V2 and Cilium run yourself in its own namespace, the current side runs only Dataplane V2
		{"GKE Cilium run yourself", "gke", "components", "cni: cilium, cni: gke-dataplane-v2, dns: coredns",
			oldProfile("cilium", [3]string{"cni", "cilium", "apps/DaemonSet cilium/cilium"}, [3]string{"cni", "gke-dataplane-v2", "apps/DaemonSet kube-system/anetd"},
				[3]string{"dns", "coredns", "apps/Deployment kube-system/coredns"}),
			[]map[string]any{daemonSet("kube-system", "anetd", "gke.gcr.io/anetd:v1.14.4-gke.1"), coredns}},
		// v0.6.1 saw Istio run yourself in istio-system on AKS, the current side runs the Istio add-on instead
		{"AKS Istio run yourself", "aks", "components", "cni: azure-cni, dns: coredns, service-mesh: istio",
			oldProfile("azure-cni", [3]string{"cni", "azure-cni", "apps/DaemonSet kube-system/azure-cns"}, [3]string{"service-mesh", "istio", "apps/Deployment istio-system/istiod"},
				[3]string{"dns", "coredns", "apps/Deployment kube-system/coredns"}),
			[]map[string]any{daemonSet("kube-system", "azure-cns", "mcr.microsoft.com/containernetworking/azure-cns:v1.6.13"),
				deployment("aks-istio-system", "istiod-asm-1-24", "mcr.microsoft.com/oss/istio/pilot:1.24.3"), coredns}},
	} {
		old, current := writeOldSnap(t, "old", tc.cloud, tc.old), writeSnap(t, "current", "v0.7.0", tc.cloud, tc.current...)
		if c := diffProfileRow(t, old, current, tc.what); c.A != tc.want {
			t.Errorf("%s: %s %+v, want %s on the v0.6.1 side", tc.name, tc.what, c, tc.want)
		}
	}
}

// check that the registry a side's image hosts name is worded apart from its metadata, leaving out what the metadata shows
func TestImagesFrom(t *testing.T) {
	for _, tc := range []struct {
		side diff.Side
		want string
	}{
		{diff.Side{ImageAccount: "111111111111", ImageRegion: "us-east-1"}, "images from 111111111111.dkr.ecr.us-east-1"},
		{diff.Side{Region: "us-east-1", ImageAccount: "111111111111", ImageRegion: "us-east-1"}, "images from account 111111111111"},
		{diff.Side{Region: "eu-west-1", ImageAccount: "111111111111", ImageRegion: "us-east-1"}, "images from 111111111111.dkr.ecr.us-east-1"},
		{diff.Side{Account: "222222222222", ImageAccount: "222222222222", ImageRegion: "us-east-1"}, "images from us-east-1"},
		{diff.Side{Region: "us-east-1", Account: "111111111111"}, ""},
	} {
		// checking if the side's registry is worded as expected
		if got := imagesFrom(tc.side); got != tc.want {
			t.Errorf("%+v: got %q, want %q", tc.side, got, tc.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

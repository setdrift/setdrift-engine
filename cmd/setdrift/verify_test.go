// tests the verify command's own checks, messages and report files, the dry-run and the comparison are tested in pkg/verify

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/rest"

	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/verify"
)

// check that a DIR that isnt an export is reported as that even with no usable kubeconfig, since the directory is checked first
func TestVerifyChecksDirFirst(t *testing.T) {
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "missing"))
	root := newRootCmd()
	root.SetArgs([]string{"verify", t.TempDir()})
	root.SetOut(&bytes.Buffer{})
	// checking if the error says the directory isnt an export, not that the kubeconfig is missing
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "not an export") {
		t.Errorf("got error %v, want one saying the directory is not an export", err)
	}
}

// check that the failure message names the part of the acceptance test that was missed
func TestFailReason(t *testing.T) {
	unexplained := verify.Diff{Ref: "a"}
	explained := verify.Diff{Ref: "b", Explanation: "bare Pod"}
	for _, c := range []struct {
		name   string
		report verify.Report
		want   string
	}{
		{"too few clean", verify.Report{Total: 10, Clean: 9, Diffs: []verify.Diff{explained}}, "90.0% would not change, 95% required"},
		{"unexplained", verify.Report{Total: 100, Clean: 99, Diffs: []verify.Diff{unexplained}}, "1 unexplained difference"},
		{"both", verify.Report{Total: 10, Clean: 8, Diffs: []verify.Diff{unexplained, unexplained}}, "80.0% would not change, 95% required; 2 unexplained differences"},
	} {
		// invoking failReason on each case, its defined in verify.go
		if got := failReason(&c.report); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// check that the other cluster note appears only when the export's kube-system uid is known and differs from the cluster's
func TestOtherClusterNote(t *testing.T) {
	ns := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Namespace",
		"metadata": map[string]any{"name": "kube-system", "uid": "uid-target"}}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{namespacesGVR: "NamespaceList"}, ns)
	for _, c := range []struct {
		name, info, want string
	}{
		{"other cluster", "cluster: prod\nproviderId: arn:aws:eks:us-east-2:111122223333:cluster/prod\nkubeSystemUID: uid-source\nexportedAt: \"2026-11-12T00:00:00Z\"\n",
			"this export came from prod (arn:aws:eks:us-east-2:111122223333:cluster/prod), exported 2026-11-12T00:00:00Z, and this is a different cluster"},
		{"same cluster", "cluster: prod\nkubeSystemUID: uid-target\n", ""},
		{"UID unknown (-n)", "cluster: prod\n", ""},
		{"no file (older export)", "", ""},
	} {
		root := t.TempDir()
		// checking if the case has an export info file, if so its written before reading
		if c.info != "" {
			if err := os.WriteFile(filepath.Join(root, kustomize.ExportInfoFile), []byte(c.info), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		info, err := kustomize.ReadExportInfo(root)
		if err != nil {
			t.Fatal(err)
		}
		// invoking sameCluster and otherClusterNote against the fake cluster, theyre defined in verify.go
		got := otherClusterNote(info, sameCluster(context.Background(), dyn, info))
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// check that likelyCause picks the right cause for a clean run, another cluster, changes since the export, one common field and missing resources
func TestLikelyCause(t *testing.T) {
	no, yes := false, true
	changed := func(n int, d verify.Diff) []verify.Diff {
		out := make([]verify.Diff, n)
		for i := range out {
			out[i] = d
		}
		return out
	}
	// a change written by hand after the export, kubectl-edit as the field manager
	byHand := verify.Diff{Kind: verify.KindChanged, ChangedAfterExport: []verify.Write{{Manager: "kubectl-edit"}}}
	for _, c := range []struct {
		name string
		doc  verifyDocument
		want string
	}{
		{"clean", verifyDocument{}, ""},
		{"other cluster", verifyDocument{SameCluster: &no, ExportCluster: "prod", Report: verify.Report{Diffs: changed(2, byHand)}}, "a different cluster than the export came from (prod)"},
		{"changed since", verifyDocument{SameCluster: &yes, ExportedAt: "T", Report: verify.Report{Diffs: changed(3, byHand)}}, "The cluster changed after the export (T): 3 of the 3 resources were written since, by kubectl-edit (3)"},
		{"changed since, time unknown", verifyDocument{SameCluster: &yes, Report: verify.Report{Diffs: changed(3, byHand)}}, "The cluster changed after the export: 3 of the 3 resources were written since"},
		{"one field everywhere", verifyDocument{Report: verify.Report{Diffs: changed(4, verify.Diff{Kind: verify.KindChanged, Fields: []verify.Field{{Path: "metadata.labels.x"}}})}}, "One field differs on 4 of the changed resources: metadata.labels.x"},
		{"not applied yet", verifyDocument{SameCluster: &no, Report: verify.Report{Diffs: changed(2, verify.Diff{Kind: verify.KindNotInCluster})}}, "isn't applied to this cluster yet, or not all of it: 2 resources aren't here. Apply it as RESTORE.md says"},
		{"not applied, collides", verifyDocument{SameCluster: &no, Report: verify.Report{Diffs: append(changed(1, verify.Diff{Kind: verify.KindNotInCluster}), byHand),
			Collisions: []verify.Collision{{Ref: "ConfigMap shop/a", Group: verify.CollisionObject, Changes: true}, {Ref: "Namespace shop", Group: verify.CollisionNamespace}}}}, "Applying it would change 1 object already here"},
		{"refused isn't a change", verifyDocument{SameCluster: &no, Report: verify.Report{Diffs: changed(1, verify.Diff{Kind: verify.KindNotInCluster}),
			Collisions: []verify.Collision{{Ref: "storage.k8s.io/StorageClass fast", Group: verify.CollisionStorageClass, Refused: true}}}}, "1 object is already here, listed under"},
		{"gone", verifyDocument{Report: verify.Report{Diffs: changed(2, verify.Diff{Kind: verify.KindNotInCluster})}}, "2 of the 2 are not in the cluster"},
		// a translation's decided items are no cause, so with only those the cause is empty, and one undecided item is a cause
		{"all decided", verifyDocument{SameCluster: &no, Report: verify.Report{Diffs: changed(2, verify.Diff{Kind: verify.KindWontWork, Explanation: "decided"})}}, ""},
		{"one undecided", verifyDocument{Report: verify.Report{Diffs: append(changed(1, verify.Diff{Kind: verify.KindWontWork, Explanation: "decided"}), verify.Diff{Kind: verify.KindWontWork})}}, "1 resource would apply here but not work"},
	} {
		c.doc.Analysis = c.doc.Report.Analyze()
		// invoking likelyCause on each case, its defined in verifyreport.go
		got := likelyCause(c.doc)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// check that the report files get a file-safe name, private permissions and a .gitignore, the json round-trips and the markdown escapes pipes in table cells
func TestVerifyReportFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "verify")
	at := time.Date(2026, 11, 20, 19, 14, 2, 0, time.UTC)
	doc := verifyDocument{Cluster: "arn:aws:eks:us-east-2:111122223333:cluster/prod", Report: verify.Report{Total: 2, Clean: 1, Diffs: []verify.Diff{
		{Ref: "ConfigMap shop/a", Kind: verify.KindChanged, Fields: []verify.Field{{Path: "data.k", Cluster: "x|y", Export: "z"}}}}}}
	// invoking writeVerifyReport to write both files, its defined in verifyreport.go
	md, err := writeVerifyReport(dir, doc, at, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "2026-11-20T191402Z-arn-aws-eks-us-east-2-111122223333-cluster-prod-report.md"); md != want {
		t.Errorf("report = %s, want %s", md, want)
	}
	raw, err := os.ReadFile(strings.TrimSuffix(md, ".md") + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var back verifyDocument
	// checking if the json reads back with the pipe in the value intact
	if err := json.Unmarshal(raw, &back); err != nil || back.Report.Diffs[0].Fields[0].Cluster != "x|y" {
		t.Errorf("json: %v %+v", err, back)
	}
	text, err := os.ReadFile(md)
	if err != nil {
		t.Fatal(err)
	}
	// checking if its not windows, if so both files must be readable only by their owner
	if goruntime.GOOS != "windows" {
		for _, f := range []string{md, strings.TrimSuffix(md, ".md") + ".json"} {
			fi, err := os.Stat(f)
			// checking if the file is missing, if so theres no mode to compare
			if err != nil {
				t.Errorf("%s: %v", filepath.Base(f), err)
				continue
			}
			if fi.Mode().Perm() != 0o600 {
				t.Errorf("%s: mode %v; want 0600", filepath.Base(f), fi.Mode().Perm())
			}
		}
	}
	// checking if the .gitignore written next to the reports ignores them
	if gi, err := os.ReadFile(filepath.Join(dir, ".gitignore")); err != nil || !strings.Contains(string(gi), "*") {
		t.Errorf("verify/.gitignore = %q, %v; want the reports ignored", gi, err)
	}
	// checking if the markdown table escapes the pipe in the cluster value
	if !strings.Contains(string(text), "| `data.k` | `\"x\\|y\"` | `\"z\"` |") {
		t.Errorf("markdown table:\n%s", text)
	}
}

// check that a resource needing a step outside the cluster is printed with the step, in the terminal and the report, and the run still passes
func TestVerifyPrintsOutsideCluster(t *testing.T) {
	d := verifyDocument{Passed: true, Cluster: "aks-prod", Report: verify.Report{Total: 10, Clean: 10, OutsideCluster: []verify.Diff{
		{Ref: "v1 ServiceAccount shop/reports", Kind: verify.KindOutsideCluster, Explanation: "keeps its cloud identity, RESTORE.md's step"},
	}}}
	var b bytes.Buffer
	// invoking printVerify for the terminal output, its defined in verifyreport.go
	printVerify(&b, d, "shop-export", "aks-prod")
	out := b.String()
	if !strings.Contains(out, "PASSED: 10 of 10") || !strings.Contains(out, "Needs a step outside the cluster (1, counted as would not change)") || !strings.Contains(out, "keeps its cloud identity") {
		t.Errorf("terminal:\n%s", out)
	}
	// invoking verifyMarkdown for the report, its defined in verifyreport.go
	md := string(verifyMarkdown(d))
	if !strings.Contains(md, "| Needs a step outside the cluster | 1") || !strings.Contains(md, "## Needs a step outside the cluster (1)") || !strings.Contains(md, "### v1 ServiceAccount shop/reports") {
		t.Errorf("report:\n%s", md)
	}
}

// check that the result and the report list what a cluster already has of the export by group, and say when it has none of it
func TestVerifyPrintsCollisions(t *testing.T) {
	d := verifyDocument{Cluster: "kind-new", Report: verify.Report{Total: 3, Collisions: []verify.Collision{
		{Ref: "Namespace shop", Group: verify.CollisionNamespace, Name: "shop"},
		{Ref: "admissionregistration.k8s.io/ValidatingWebhookConfiguration shop-guard", Group: verify.CollisionWebhook, Name: "shop-guard", Changes: true},
		{Ref: "ConfigMap shop/settings", Group: verify.CollisionObject, Name: "shop/settings", Changes: true},
	}}}
	var b bytes.Buffer
	// invoking printVerify for the terminal output, its defined in verifyreport.go
	printVerify(&b, d, "shop-export", "kind-new")
	out := b.String()
	for _, want := range []string{"Already in this cluster, before the export is applied (3):", "  Namespaces (1): shop\n", "  Webhooks (1): ValidatingWebhookConfiguration shop-guard\n",
		"  Other objects (1): ConfigMap shop/settings\n", "Decide first to stop, apply alongside, or overwrite on purpose."} {
		if !strings.Contains(out, want) {
			t.Errorf("terminal must say %q:\n%s", want, out)
		}
	}
	// invoking verifyMarkdown for the report, its defined in verifyreport.go
	if md := string(verifyMarkdown(d)); !strings.Contains(md, "| Already in this cluster | 3, before the export is applied |") || !strings.Contains(md, "## Already in this cluster (3)") || !strings.Contains(md, "- Namespaces (1): shop") {
		t.Errorf("report:\n%s", md)
	}
	b.Reset()
	printVerify(&b, verifyDocument{Report: verify.Report{Total: 3, NoneInCluster: true}}, "shop-export", "kind-new")
	if !strings.Contains(b.String(), "None of the export's 3 resources are in this cluster yet, so applying it overwrites nothing.") {
		t.Errorf("an empty target must say so:\n%s", b.String())
	}
	// an object that couldnt be read keeps the target from being called empty, and a refused StorageClass is marked
	b.Reset()
	printVerify(&b, verifyDocument{Report: verify.Report{Total: 3, UnreadOnTarget: 2}}, "shop-export", "kind-new")
	if out := b.String(); strings.Contains(out, "overwrites nothing") || !strings.Contains(out, "2 resources couldn't be read") {
		t.Errorf("an unread target must not be called empty:\n%s", out)
	}
	b.Reset()
	printVerify(&b, verifyDocument{Report: verify.Report{Total: 3, Collisions: []verify.Collision{{Ref: "storage.k8s.io/StorageClass fast", Group: verify.CollisionStorageClass, Name: "fast", Refused: true}}}}, "shop-export", "kind-new")
	if !strings.Contains(b.String(), "StorageClasses (1): fast (dry-run refused)") {
		t.Errorf("a refused class must be marked:\n%s", b.String())
	}
}

// check that a namespace verify couldnt list says why its shown, in the result, the report and the likely cause, and that one read only in part is noted
func TestVerifyPrintsUnlistedNamespaces(t *testing.T) {
	r := verify.Report{Total: 3, Collisions: []verify.Collision{{Ref: "Namespace shop", Group: verify.CollisionNamespace, Name: "shop", Unlisted: true}}}
	var b bytes.Buffer
	// invoking printVerify for the terminal output, its defined in verifyreport.go
	printVerify(&b, verifyDocument{Report: r}, "shop-export", "kind-new")
	out := b.String()
	for _, want := range []string{"  Namespaces (1): shop (couldn't list its contents)\n", "Reading them needs the list permission on configmaps and on the export's types in that namespace."} {
		if !strings.Contains(out, want) {
			t.Errorf("terminal must say %q:\n%s", want, out)
		}
	}
	// invoking verifyMarkdown for the report, its defined in verifyreport.go
	if md := string(verifyMarkdown(verifyDocument{Report: r})); !strings.Contains(md, "- Namespaces (1): shop (couldn't list its contents)") || !strings.Contains(md, "needs the list permission") {
		t.Errorf("report:\n%s", md)
	}
	// invoking notAppliedCause for the likely cause, its defined in verifyreport.go
	if c := notAppliedCause(r, verify.Analysis{ByKind: map[verify.Kind]int{verify.KindNotInCluster: 2}}); !strings.Contains(c, "For 1 namespace, verify couldn't list what it holds, which needs the list permission.") {
		t.Errorf("the likely cause must name the permission: %s", c)
	}
	// a namespace whose list failed for another reason is marked apart, and the note and cause dont blame permissions
	r = verify.Report{Total: 3, Collisions: []verify.Collision{{Ref: "Namespace shop", Group: verify.CollisionNamespace, Name: "shop", ListFailed: true}}}
	b.Reset()
	printVerify(&b, verifyDocument{Report: r}, "shop-export", "kind-new")
	if out := b.String(); !strings.Contains(out, "shop (listing its contents failed)") || !strings.Contains(out, "Listing the contents of 1 namespace failed") || strings.Contains(out, "permission") {
		t.Errorf("a failed list must be marked without blaming permissions:\n%s", out)
	}
	if c := notAppliedCause(r, verify.Analysis{ByKind: map[verify.Kind]int{verify.KindNotInCluster: 2}}); !strings.Contains(c, "Listing what 1 namespace holds failed, so run verify again.") || strings.Contains(c, "permission") {
		t.Errorf("the likely cause must say to run again: %s", c)
	}
	// a namespace read only in part is noted, not listed, and the cause doesnt say to apply
	partly := verify.Report{Total: 3, PartlyListed: []string{"shop"}}
	b.Reset()
	printVerify(&b, verifyDocument{Report: partly}, "shop-export", "kind-new")
	if want := fmt.Sprintf("Only the first %d objects in shop were read, and none of them is someone else's, so it isn't listed.", verify.NamespaceReadCap); !strings.Contains(b.String(), want) || strings.Contains(b.String(), "Already in this cluster") {
		t.Errorf("a partly read namespace must be noted and not listed, want %q:\n%s", want, b.String())
	}
	if c := notAppliedCause(partly, verify.Analysis{ByKind: map[verify.Kind]int{verify.KindNotInCluster: 2}}); strings.Contains(c, "Apply it as RESTORE.md says") || !strings.Contains(c, "1 namespace was only partly read. Check it before applying.") {
		t.Errorf("a partly read namespace must not be called safe to apply: %s", c)
	}
	// with unread objects and nothing listed, the partly read note still shows
	partly.UnreadOnTarget = 1
	b.Reset()
	printVerify(&b, verifyDocument{Report: partly}, "shop-export", "kind-new")
	if out := b.String(); !strings.Contains(out, "1 resource couldn't be read") || !strings.Contains(out, "Only the first") {
		t.Errorf("unread objects must not hide the partly read note:\n%s", out)
	}
}

// stubCluster is a cluster for verify's dry-run, live objects by name, and an apply that gives back the export's object as it is
type stubCluster map[string]*unstructured.Unstructured

// Get takes a name and gives back the live object by that name, or not found
func (c stubCluster) Get(_ context.Context, _ schema.GroupVersionResource, _, name string) (*unstructured.Unstructured, error) {
	// checking if theres a live object by this name
	if o, ok := c[name]; ok {
		return o.DeepCopy(), nil
	}
	return nil, apierrors.NewNotFound(schema.GroupResource{}, name)
}

// DryRunApply takes an object and gives back a copy of it, what applying the export would leave
func (c stubCluster) DryRunApply(_ context.Context, _ schema.GroupVersionResource, obj *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	return obj.DeepCopy(), nil
}

// check that verify, through announce, lists what a different cluster already has of the export, and nothing on the export's own cluster
func TestVerifyListsCollisionsOnOtherCluster(t *testing.T) {
	root := filepath.Join(t.TempDir(), "clusters", "c")
	files := map[string]string{
		"kustomization.yaml":                 "resources: [namespaces/shop]\n",
		"namespaces/shop/kustomization.yaml": "resources: [configmap/a.yaml, configmap/b.yaml]\n",
		"namespaces/shop/configmap/a.yaml":   "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a, namespace: shop}\ndata: {k: export}\n",
		"namespaces/shop/configmap/b.yaml":   "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: b, namespace: shop}\ndata: {k: export}\n",
	}
	for name, content := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	// the cluster has a with other data, and not b
	live := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "a", "namespace": "shop"}, "data": map[string]any{"k": "theirs"}}}
	ns := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Namespace",
		"metadata": map[string]any{"name": "kube-system", "uid": "uid-target"}}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		namespacesGVR: "NamespaceList", csiDriversGVR: "CSIDriverList", ingressClassesGVR: "IngressClassList"}, ns)
	for _, c := range []struct {
		name, uid string
		want      bool
	}{{"other cluster", "uid-source", true}, {"export's own cluster", "uid-target", false}} {
		info := &kustomize.ExportInfo{Cluster: "prod", KubeSystemUID: c.uid}
		kc := &kubeContext{name: "kind-new", config: &rest.Config{Host: "https://kind-new.example.com"}}
		v := &verify.DryRunVerifier{Cluster: stubCluster{"a": live}, Mapper: mapper}
		cmd := newVerifyCmd()
		cmd.SetContext(context.Background())
		var w bytes.Buffer
		// invoking announce, which tells the verifier if this is another cluster, its defined in verify.go
		same := (&verifyOptions{}).announce(cmd, &w, v, kc, dyn, info, root, "", root, "the generic set")
		report, err := v.Verify(context.Background(), root)
		if err != nil {
			t.Fatal(err)
		}
		// invoking newDocument, likelyCause and printVerify as run does, theyre defined in verify.go and verifyreport.go
		doc := newDocument(kc, info, report, time.Now(), root, "the generic set", "", same)
		doc.LikelyCause = likelyCause(doc)
		printVerify(&w, doc, root, kc.name)
		out := w.String()
		got := strings.Contains(out, "Already in this cluster, before the export is applied (1):\n  Other objects (1): ConfigMap shop/a\n")
		if got != c.want || (!c.want && strings.Contains(out, "Already in this cluster")) {
			t.Errorf("%s: collision list shown %v, want %v:\n%s", c.name, got, c.want, out)
		}
	}
}

// check that notAppliedCause says to check a partly read namespace in each branch, would change, already here, unread and nothing in the way, says what couldnt be read alongside what is already here, and says to apply only when nothing is in the way
func TestNotAppliedCause(t *testing.T) {
	missing := verify.Analysis{ByKind: map[verify.Kind]int{verify.KindNotInCluster: 2}}
	changes := []verify.Collision{{Ref: "ConfigMap shop/settings", Group: verify.CollisionObject, Name: "shop/settings", Changes: true}}
	listed := []verify.Collision{{Ref: "Namespace shop", Group: verify.CollisionNamespace, Name: "shop"}}
	const one, two, apply = "1 namespace was only partly read. Check it before applying.", "2 namespaces were only partly read. Check them before applying.", "Apply it as RESTORE.md says"
	for _, c := range []struct {
		name    string
		r       verify.Report
		want    []string
		notWant []string
	}{
		{"would change", verify.Report{Collisions: changes}, []string{"Applying it would change 1 object already here", "Decide on each first."}, []string{"partly read", apply}},
		{"would change, partly read", verify.Report{Collisions: changes, PartlyListed: []string{"shop"}}, []string{"Applying it would change 1 object already here", "Decide on each first. " + one}, []string{apply}},
		{"would change, two partly read", verify.Report{Collisions: changes, PartlyListed: []string{"shop", "billing"}}, []string{"Decide on each first. " + two}, []string{apply}},
		{"would change, unread", verify.Report{Collisions: changes, UnreadOnTarget: 1}, []string{"Decide on each first. 1 resource couldn't be read", "whether applying would overwrite it."}, []string{"partly read", apply}},
		{"would change, unread, partly read", verify.Report{Collisions: changes, UnreadOnTarget: 2, PartlyListed: []string{"shop"}}, []string{"Decide on each first. 2 resources couldn't be read", "overwrite them. " + one}, []string{apply}},
		{"already here", verify.Report{Collisions: listed}, []string{"1 object is already here", "Check it first."}, []string{"Check them first.", "partly read", "couldn't be read", apply}},
		{"two already here", verify.Report{Collisions: append(listed, verify.Collision{Ref: "Namespace billing", Group: verify.CollisionNamespace, Name: "billing"})}, []string{"2 objects are already here", "Check them first."}, []string{"Check it first.", apply}},
		{"already here, partly read", verify.Report{Collisions: listed, PartlyListed: []string{"billing"}}, []string{"Check it first. " + one}, []string{apply}},
		{"already here, unread", verify.Report{Collisions: listed, UnreadOnTarget: 1}, []string{"Check it first. 1 resource couldn't be read", "whether applying would overwrite it."}, []string{"partly read", apply}},
		{"already here, unread, partly read", verify.Report{Collisions: listed, UnreadOnTarget: 3, PartlyListed: []string{"shop", "billing"}}, []string{"Check it first. 3 resources couldn't be read", "overwrite them. " + two}, []string{apply}},
		{"unread", verify.Report{UnreadOnTarget: 1}, []string{"1 resource couldn't be read", "whether applying would overwrite it."}, []string{"partly read", apply}},
		{"unread, partly read", verify.Report{UnreadOnTarget: 2, PartlyListed: []string{"shop"}}, []string{"2 resources couldn't be read", "overwrite them. " + one}, []string{apply}},
		{"unread, two partly read", verify.Report{UnreadOnTarget: 1, PartlyListed: []string{"shop", "billing"}}, []string{"overwrite it. " + two}, []string{apply}},
		{"partly read", verify.Report{PartlyListed: []string{"shop"}}, []string{"2 resources aren't here. " + one}, []string{apply}},
		{"nothing in the way", verify.Report{}, []string{"2 resources aren't here. " + apply}, []string{"partly read", "couldn't be read", "already here"}},
	} {
		// invoking notAppliedCause on each case, its defined in verifyreport.go
		got := notAppliedCause(c.r, missing)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q, want %q", c.name, got, w)
			}
		}
		for _, w := range c.notWant {
			if strings.Contains(got, w) {
				t.Errorf("%s: %q, must not say %q", c.name, got, w)
			}
		}
	}
}

// check that notAppliedCause gives the exact likely cause in its would change and unread branches, with no namespace partly read, with namespaces read up to the cap, and with a namespace whose listing failed on a page
func TestNotAppliedCausePartlyLines(t *testing.T) {
	missing := verify.Analysis{ByKind: map[verify.Kind]int{verify.KindNotInCluster: 2}}
	settings := verify.Collision{Ref: "ConfigMap shop/settings", Group: verify.CollisionObject, Name: "shop/settings", Changes: true}
	failed := verify.Collision{Ref: "Namespace shop", Group: verify.CollisionNamespace, Name: "shop", ListFailed: true}
	const (
		head    = "The export isn't applied to this cluster yet, or not all of it: 2 resources aren't here."
		change  = head + " Applying it would change 1 object already here, listed under \"Already in this cluster\". Decide on each first."
		unread1 = " 1 resource couldn't be read (see \"Would change\"), so verify can't tell whether applying would overwrite it."
		unread2 = " 2 resources couldn't be read (see \"Would change\"), so verify can't tell whether applying would overwrite them."
		one     = " 1 namespace was only partly read. Check it before applying."
		two     = " 2 namespaces were only partly read. Check them before applying."
	)
	for _, c := range []struct {
		name string
		r    verify.Report
		want string
	}{
		{"would change", verify.Report{Collisions: []verify.Collision{settings}}, change},
		{"would change, partly read", verify.Report{Collisions: []verify.Collision{settings}, PartlyListed: []string{"shop"}}, change + one},
		{"would change, two partly read", verify.Report{Collisions: []verify.Collision{settings}, PartlyListed: []string{"billing", "shop"}}, change + two},
		{"would change, unread, partly read", verify.Report{Collisions: []verify.Collision{settings}, UnreadOnTarget: 2, PartlyListed: []string{"shop"}}, change + unread2 + one},
		{"would change, page failed", verify.Report{Collisions: []verify.Collision{settings, failed}}, change},
		{"unread", verify.Report{UnreadOnTarget: 1}, head + unread1},
		{"unread, partly read", verify.Report{UnreadOnTarget: 2, PartlyListed: []string{"shop"}}, head + unread2 + one},
		{"unread, two partly read", verify.Report{UnreadOnTarget: 1, PartlyListed: []string{"billing", "shop"}}, head + unread1 + two},
		{"unread, page failed", verify.Report{UnreadOnTarget: 1, Collisions: []verify.Collision{failed}},
			head + " 1 object is already here, listed under \"Already in this cluster\". Check it first. Listing what 1 namespace holds failed, so run verify again." + unread1},
	} {
		// invoking notAppliedCause on each case, its defined in verifyreport.go
		if got := notAppliedCause(c.r, missing); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

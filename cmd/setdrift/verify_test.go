// tests the verify command's own checks, messages and report files, the dry-run and the comparison are tested in pkg/verify

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/rest"

	"setdrift.io/setdrift-engine/internal/discover"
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

// check that a kustomization building nothing is a terminal error, saying why when the export left out aws-auth and kube-system is checked
func TestCheckTotalAWSAuthLeftOut(t *testing.T) {
	left := &kustomize.ExportInfo{Cluster: "acme-shop", AWSAuthLeftOut: true}
	for _, c := range []struct {
		name       string
		info       *kustomize.ExportInfo
		namespaces []string
		want       string
	}{
		{"left out", left, nil, "no resources to verify: the kustomization builds none. ConfigMap kube-system/aws-auth held only the source cluster's node role mappings, so the export leaves it out"},
		{"kube-system asked for", left, []string{"kube-system"}, "no resources to verify: the export has none in kube-system. ConfigMap kube-system/aws-auth held only"},
		{"other namespace", left, []string{"shop"}, "no resources to verify: the export has none in shop"},
		{"written", &kustomize.ExportInfo{Cluster: "acme-shop"}, nil, "no resources to verify: the kustomization builds none"},
		{"no export info", nil, nil, "no resources to verify: the kustomization builds none"},
	} {
		o := &verifyOptions{namespaces: c.namespaces}
		// invoking checkTotal with a report that checked nothing, its defined in verify.go
		_, err := o.checkTotal(nil, nil, c.info, &verify.Report{})
		if err == nil || !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		}
		// checking if aws-auth is named only when it was left out and kube-system is checked
		if named := err != nil && strings.Contains(err.Error(), "aws-auth"); named != strings.Contains(c.want, "aws-auth") {
			t.Errorf("%s: %v", c.name, err)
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
	md, err := writeVerifyReport(dir, doc, at, true, func(b []byte) []byte { return b })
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

// check that the node role ARNs the export recorded reach the verifier, so it can tell their mappings left out of aws-auth from a real difference
func TestVerifierAWSAuthNodeRoleARNs(t *testing.T) {
	// serving the version and the core group the legacy way, all the verifier needs from discovery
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
	serve("/api/v1", metav1.APIResourceList{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "nodes", Kind: "Node", Verbs: []string{"list"}}}})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	// invoking discover.New for a client to that server, its defined in internal/discover/discover.go
	dc, err := discover.New(&rest.Config{Host: s.URL})
	if err != nil {
		t.Fatal(err)
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{nodesGVR: "NodeList"})
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	arns := []string{"arn:aws:iam::111122223333:role/acme-nodes", "arn:aws:iam::111122223333:role/shop-nodes"}
	// invoking verifier with an export info that recorded the ARNs, its defined in verify.go
	v, _, err := (&verifyOptions{}).verifier(cmd, &kubeContext{name: "prod"}, dc, dyn, &kustomize.ExportInfo{AWSAuthNodeRoleARNs: arns})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(v.AWSAuthNodeRoleARNs, arns) {
		t.Errorf("verifier AWSAuthNodeRoleARNs = %v, want %v", v.AWSAuthNodeRoleARNs, arns)
	}
}

// check that refusals tells a refused patch, RBAC's escalation check and a refused get apart, each with its own fix
func TestRefusals(t *testing.T) {
	got := refusals([]verify.Diff{{Refused: verify.RefusedPatch}, {Refused: verify.RefusedEscalate}, {Refused: verify.RefusedGet}})
	// checking if each part is there with its fix
	for _, want := range []string{"1 resource may be read but not patched", "1 Role or binding would change", "escalate on roles and clusterroles", "may not be read at all"} {
		if !strings.Contains(got, want) {
			t.Errorf("refusals = %q, want %q in it", got, want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

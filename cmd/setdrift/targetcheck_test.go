// tests that setdrift verify runs the target check on a cluster other than the export's, from the export or a translation given directly, and fails on an empty target

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/verify"
)

// fakeAPIServer serves an empty cluster whose kube-system Namespace has the uid given, or that these credentials may not read when its empty, enough for setdrift verify to run against it, and gives back a kubeconfig for it
func fakeAPIServer(t *testing.T, kubeSystemUID string) string {
	t.Helper()
	write := func(w http.ResponseWriter, code int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(body)
	}
	notFound := map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404, "message": "not found"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// answering what verify reads, everything else isnt in the cluster
		switch r.URL.Path {
		case "/version":
			write(w, 200, map[string]any{"major": "1", "minor": "31", "gitVersion": "v1.31.0"})
		case "/api":
			write(w, 200, map[string]any{"kind": "APIVersions", "versions": []string{"v1"},
				"serverAddressByClientCIDRs": []map[string]string{{"clientCIDR": "0.0.0.0/0", "serverAddress": r.Host}}})
		case "/apis":
			write(w, 200, map[string]any{"kind": "APIGroupList", "apiVersion": "v1", "groups": []any{}})
		case "/api/v1":
			write(w, 200, map[string]any{"kind": "APIResourceList", "groupVersion": "v1", "resources": []map[string]any{
				{"name": "namespaces", "singularName": "namespace", "namespaced": false, "kind": "Namespace", "verbs": []string{"get", "list", "patch"}},
				{"name": "configmaps", "singularName": "configmap", "namespaced": true, "kind": "ConfigMap", "verbs": []string{"get", "list", "patch"}},
			}})
		case "/api/v1/namespaces/kube-system":
			// checking if no uid was given, if so these credentials may not read kube-system
			if kubeSystemUID == "" {
				write(w, 403, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": 403, "message": "forbidden"})
				return
			}
			write(w, 200, map[string]any{"kind": "Namespace", "apiVersion": "v1", "metadata": map[string]any{"name": "kube-system", "uid": kubeSystemUID}})
		default:
			write(w, 404, notFound)
		}
	}))
	t.Cleanup(srv.Close)
	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	cfg := fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters:\n- name: kind-new\n  cluster: {server: %q}\ncontexts:\n- name: kind-new\n  context: {cluster: kind-new, user: kind-new}\n"+
		"current-context: kind-new\nusers:\n- name: kind-new\n  user: {token: test}\n", srv.URL)
	if err := os.WriteFile(kubeconfig, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return kubeconfig
}

// shopExport takes what .setdrift-export holds and writes an export of the shop namespace with an AKS translation, and gives back its cluster directory
func shopExport(t *testing.T, exportInfo string) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "clusters", "prod")
	files := map[string]string{
		kustomize.ExportInfoFile:                  exportInfo,
		"kustomization.yaml":                      "resources: [namespaces/shop]\n",
		"namespaces/shop/kustomization.yaml":      "resources: [namespace.yaml, configmap/settings.yaml]\n",
		"namespaces/shop/namespace.yaml":          "apiVersion: v1\nkind: Namespace\nmetadata: {name: shop}\n",
		"namespaces/shop/configmap/settings.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: settings, namespace: shop}\ndata: {mode: export}\n",
		"translations/te2a/kustomization.yaml":    "resources: [../../namespaces/shop]\n",
		"translations/te2a/translation.yaml":      "code: te2a\nfrom: eks\nto: aks\n",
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
	return root
}

// verifyAgainst takes an export's directory and a kubeconfig, runs setdrift verify on them and gives back what it printed and its error
func verifyAgainst(t *testing.T, dir, kubeconfig string) (string, error) {
	t.Helper()
	cmd := newRootCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"verify", dir, "--kubeconfig", kubeconfig, "--no-report"})
	err := cmd.ExecuteContext(context.Background())
	return out.String(), err
}

// emptyTarget is what verify prints when the cluster holds none of shopExport's export
const emptyTarget = "None of the export's 2 resources are in this cluster yet, so applying it overwrites nothing."

// check that verify on another cluster, given the export or its translation directly, says the target holds none of the export, and fails with exit code 1
func TestVerifyTargetCheckRuns(t *testing.T) {
	root := shopExport(t, "cluster: prod\nkubeSystemUID: uid-source\n")
	for _, c := range []struct{ name, dir string }{
		{"export", root},
		{"translation given directly", filepath.Join(root, "translations", "te2a")},
	} {
		out, err := verifyAgainst(t, c.dir, fakeAPIServer(t, "uid-target"))
		if !strings.Contains(out, emptyTarget) {
			t.Errorf("%s: an empty target must be named as one:\n%s", c.name, out)
		}
		// an empty target fails the run, and run in main.go exits with 1 for an error that picks no status of its own
		var ee *exitError
		if err == nil || errors.As(err, &ee) {
			t.Errorf("%s: an empty target must fail with exit code 1, got %v", c.name, err)
		}
	}
}

// check that the target check stays off on the export's own cluster, for an export that didnt read kube-system, like one taken with -n shop, and when kube-system cant be read here
func TestVerifyTargetCheckOff(t *testing.T) {
	withUID, withoutUID := shopExport(t, "cluster: prod\nkubeSystemUID: uid-source\n"), shopExport(t, "cluster: prod\n")
	for _, c := range []struct{ name, dir, uid string }{
		{"export's own cluster", withUID, "uid-source"},
		{"export taken with -n shop", withoutUID, "uid-target"},
		{"kube-system can't be read", withUID, ""},
	} {
		out, _ := verifyAgainst(t, c.dir, fakeAPIServer(t, c.uid))
		if strings.Contains(out, "None of the export's") || strings.Contains(out, "different cluster") {
			t.Errorf("%s: the target check must stay off:\n%s", c.name, out)
		}
		if !strings.Contains(out, "Not in the cluster") {
			t.Errorf("%s: verify must still run:\n%s", c.name, out)
		}
	}
}

// check that a MutatingWebhookConfiguration is listed under Webhooks with its kind, like a validating one
func TestCollisionLinesMutatingWebhook(t *testing.T) {
	lines := collisionLines([]verify.Collision{
		{Ref: "admissionregistration.k8s.io/MutatingWebhookConfiguration shop-inject", Group: verify.CollisionWebhook, Name: "shop-inject", Changes: true},
		{Ref: "admissionregistration.k8s.io/ValidatingWebhookConfiguration shop-guard", Group: verify.CollisionWebhook, Name: "shop-guard", Changes: true},
	})
	if want := "Webhooks (2): MutatingWebhookConfiguration shop-inject, ValidatingWebhookConfiguration shop-guard"; len(lines) != 1 || lines[0] != want {
		t.Errorf("got %q, want [%q]", lines, want)
	}
}

// check that a group's line is cut at 400 characters and the partly read namespaces at 200, and neither is cut at its length
func TestCollisionListsCut(t *testing.T) {
	ref := func(n int) string { return "ConfigMap shop/" + strings.Repeat("a", n-len("ConfigMap shop/")) }
	for _, c := range []struct {
		n    int
		want string
	}{{400, ref(400)}, {401, ref(400)[:399] + "…"}} {
		// invoking collisionLines, its defined in verifyreport.go
		lines := collisionLines([]verify.Collision{{Ref: ref(c.n), Group: verify.CollisionObject, Changes: true}})
		if want := "Other objects (1): " + c.want; len(lines) != 1 || lines[0] != want {
			t.Errorf("%d characters: got %q, want %q", c.n, lines, want)
		}
	}
	ns := func(n int) string { return "shop-" + strings.Repeat("a", n-len("shop-")) }
	for _, c := range []struct {
		n    int
		want string
	}{{200, ns(200)}, {201, ns(200)[:199] + "…"}} {
		// invoking listNote, its defined in verifyreport.go
		note := listNote(verify.Report{PartlyListed: []string{ns(c.n)}})
		if want := fmt.Sprintf("Only the first %d objects in %s were read,", verify.NamespaceReadCap, c.want); !strings.HasPrefix(note, want) {
			t.Errorf("%d characters: got %q, want it to start %q", c.n, note, want)
		}
	}
}

// check that the report's summary table has a row for resources that couldnt be read on the target, and one for a target holding none of the export
func TestVerifyMarkdownTargetRows(t *testing.T) {
	for _, c := range []struct {
		name string
		r    verify.Report
		want string
	}{
		{"unread", verify.Report{Total: 3, UnreadOnTarget: 2}, "| Couldn't be read on this cluster | 2, so whether they collide is unknown |\n"},
		{"none of the export", verify.Report{Total: 3, NoneInCluster: true}, "| Already in this cluster | none of the export, so applying it overwrites nothing |\n"},
	} {
		// invoking verifyMarkdown, its defined in verifyreport.go
		if md := string(verifyMarkdown(verifyDocument{Cluster: "kind-new", Report: c.r})); !strings.Contains(md, c.want) {
			t.Errorf("%s: the report must have %q:\n%s", c.name, c.want, md)
		}
	}
}

// check that on another cluster missing some of the export, a cluster refusing resources or an export naming another platform's features is the likely cause, not that its not applied yet
func TestLikelyCauseBeforeNotApplied(t *testing.T) {
	no := false
	missing := verify.Diff{Ref: "ConfigMap shop/settings", Kind: verify.KindNotInCluster}
	refused := verify.Diff{Ref: "ConfigMap shop/flags", Kind: verify.KindNotChecked, Refused: verify.RefusedGet}
	wont := verify.Diff{Ref: "Service shop/web", Kind: verify.KindWontWork}
	for _, c := range []struct {
		name string
		r    verify.Report
		want string
	}{
		{"refused", verify.Report{Diffs: []verify.Diff{missing}, NotChecked: []verify.Diff{refused, refused}}, "These credentials could not check 2 resources"},
		{"another platform's features", verify.Report{Diffs: []verify.Diff{missing, wont}}, "1 resource would apply here but not work"},
	} {
		d := verifyDocument{SameCluster: &no, Report: c.r, Analysis: c.r.Analyze()}
		// invoking likelyCause, its defined in verifyreport.go
		if got := likelyCause(d); !strings.HasPrefix(got, c.want) || strings.Contains(got, "isn't applied") {
			t.Errorf("%s: %q, want it to start %q", c.name, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

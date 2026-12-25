// tests reading manifests from a directory, what gets skipped, what gets refused and that errors never print secret values

package collect_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/collect"
)

// writeFiles writes files, keyed by relative path, into a new temp directory and gives back the directory
func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	// writing each file, making its directories first
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// configMap is a minimal ConfigMap manifest the tests read back
const configMap = "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: settings, namespace: shop}\n"

// check that a repository checkout can be read directly, skipping dot-directories, Kustomization files, runtime state and non-yaml files
func TestFileSourceSkips(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"apps/settings.yaml":            configMap,
		"apps/kustomization.yaml":       "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources: [settings.yaml]\n",
		".github/workflows/ci.yaml":     "name: ci\non: push\n",
		".git/config.yaml":              "not: kubernetes\n",
		"nodes.yaml":                    "apiVersion: v1\nkind: Node\nmetadata: {name: n1}\n---\napiVersion: v1\nkind: Node\nmetadata: {name: n2}\n",
		"leases.yaml":                   "apiVersion: coordination.k8s.io/v1\nkind: Lease\nmetadata: {name: l, namespace: kube-system}\n",
		"apps/.hidden/ignored.yaml":     "garbage: [",
		"apps/components/comp.yaml":     "apiVersion: kustomize.config.k8s.io/v1alpha1\nkind: Component\n",
		"apps/settings-backup.yaml.bak": "garbage: [",
	})
	res, err := collect.FileSource{Dir: dir}.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// checking if the ConfigMap is the only object read
	if len(res.Objects) != 1 || res.Objects[0].GetName() != "settings" {
		t.Fatalf("got %d objects, want only the ConfigMap", len(res.Objects))
	}
	var msgs []string
	// collecting each finding as code and message
	for _, f := range res.Findings {
		msgs = append(msgs, f.Code+": "+f.Message)
	}
	want := []string{
		"RUNTIME_STATE_SKIPPED: 1 Lease object was not exported: the cluster writes this kind itself",
		"RUNTIME_STATE_SKIPPED: 2 Node objects were not exported: the cluster writes this kind itself",
	}
	// checking if the findings are the two runtime state skips
	if strings.Join(msgs, "\n") != strings.Join(want, "\n") {
		t.Errorf("findings:\n%s\nwant:\n%s", strings.Join(msgs, "\n"), strings.Join(want, "\n"))
	}
}

// check that decode errors name the document and never print its content, which may be a Secret
func TestFileSourceErrors(t *testing.T) {
	// reading each bad file in its own subtest
	for _, tc := range []struct {
		name, content, want string
	}{
		{"bad yaml", configMap + "---\nkind: [\n", "document 2:"},
		{"annotations as a list", "apiVersion: v1\nkind: Secret\nmetadata:\n  name: db\n  annotations: [hunter2]\n", "document 1: metadata.annotations is not a map of strings"},
		{"labels not strings", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: c\n  labels: {tier: {name: hunter2}}\n", "document 1: metadata.labels is not a map of strings"},
		{"name not a string", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: [hunter2]}\n", "document 1: metadata.name is not a string"},
		{"annotation key kustomize reads as a number", "apiVersion: v1\nkind: Secret\nmetadata:\n  name: db\n  annotations: {\"9\": hunter2}\n", "document 1: metadata.annotations has a key kustomize would read as a number"},
		{"label key kustomize reads as true", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: c\n  labels: {\"true\": hunter2}\n", "document 1: metadata.labels has a key kustomize would read as a number"},
		{"list item annotations", "apiVersion: v1\nkind: List\nitems:\n- apiVersion: v1\n  kind: ConfigMap\n  metadata: {name: c, annotations: [hunter2]}\n", "list item: metadata.annotations is not a map of strings"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"in.yaml": tc.content})
			_, err := collect.FileSource{Dir: dir}.Collect(context.Background())
			// checking if the read failed
			if err == nil {
				t.Fatal("no error")
			}
			// checking if the error names the document and what is wrong with it
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q, want it to contain %q", err, tc.want)
			}
			// checking the error for each form of the secret value
			for _, leak := range []string{"hunter2", "aHVudGVyMg=="} {
				// checking if this form shows up in the error
				if strings.Contains(err.Error(), leak) {
					t.Errorf("error prints the secret value: %q", err)
				}
			}
		})
	}
}

// check that documents that arent Kubernetes objects are skipped with one warning per file naming it, never their content, like the corpus' bad-yaml-small set and DeathStarBench's config.json
// objects in the same file are still read, and keys that only look like numbers in data, not in labels or annotations, are kept
func TestFileSourceSkipsNonManifests(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"settings.yaml":        configMap,
		"chart/values.yaml":    "# A Helm values file beside the manifests\nreplicaCount: 2\nimage: {repository: nginx}\n",
		"chart/Chart.yaml":     "apiVersion: v2\nname: shop\nversion: 1.0.0\n",
		"config.json":          `{"consulAddress": "consul:8500", "password": "hunter2"}`,
		"expected.yaml":        "- web\n- api\n",
		"mixed.yaml":           "kind: Secret\nstringData: {password: hunter2}\n---\napiVersion: v1\nmetadata: {name: db}\ndata: {password: aHVudGVyMg==}\n---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: ports, namespace: shop}\ndata: {\"8080\": web}\n",
		"artifacthub-repo.yml": "repositoryID: 1234\n",
	})
	res, err := collect.FileSource{Dir: dir}.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	// collecting the names of the objects read
	for _, o := range res.Objects {
		names = append(names, o.GetName())
	}
	// checking if only the two ConfigMaps were read
	if strings.Join(names, ",") != "ports,settings" {
		t.Errorf("objects %v, want ports and settings", names)
	}
	var got []string
	// collecting the warnings, each must be a NOT_MANIFEST_SKIPPED with no secret in it
	for _, f := range res.Findings {
		// checking if its the code expected
		if f.Code != "NOT_MANIFEST_SKIPPED" {
			t.Errorf("unexpected finding %s: %s", f.Code, f.Message)
		}
		// checking the message for each form of the secret value
		for _, leak := range []string{"hunter2", "aHVudGVyMg=="} {
			if strings.Contains(f.Message, leak) {
				t.Errorf("finding prints the secret value: %q", f.Message)
			}
		}
		got = append(got, f.Message)
	}
	want := []string{
		"1 document skipped in artifacthub-repo.yml, with no apiVersion or kind it's not a Kubernetes object",
		"1 document skipped in chart/Chart.yaml, with no apiVersion or kind it's not a Kubernetes object",
		"1 document skipped in chart/values.yaml, with no apiVersion or kind it's not a Kubernetes object",
		"1 document skipped in config.json, with no apiVersion or kind it's not a Kubernetes object",
		"1 document skipped in expected.yaml, with no apiVersion or kind it's not a Kubernetes object",
		"2 documents skipped in mixed.yaml, with no apiVersion or kind they're not Kubernetes objects",
	}
	// checking one warning per file, in path order
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("findings\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// check that objects with only generateName are left out with one warning, since an export would write them as <kind>/.yaml, which kustomize refuses
func TestFileSourceSkipsUnnamed(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"settings.yaml": configMap,
		"migrate.yaml":  "apiVersion: batch/v1\nkind: Job\nmetadata: {generateName: migrate-, namespace: shop}\nspec: {template: {spec: {restartPolicy: Never, containers: [{name: m, image: acme/shop-migrate:1.4.2}]}}}\n",
		"debug.yaml":    "apiVersion: v1\nkind: Pod\nmetadata: {generateName: debug-}\nspec: {containers: [{name: d, image: busybox}]}\n",
	})
	res, err := collect.FileSource{Dir: dir}.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// checking if the ConfigMap is the only object read
	if len(res.Objects) != 1 || res.Objects[0].GetName() != "settings" {
		t.Fatalf("got %d objects, want only the ConfigMap", len(res.Objects))
	}
	// checking if one warning counts both
	if len(res.Findings) != 1 || res.Findings[0].Code != "UNNAMED_SKIPPED" || !strings.HasPrefix(res.Findings[0].Message, "2 objects have no metadata.name") {
		t.Errorf("findings %v, want one UNNAMED_SKIPPED for 2 objects", res.Findings)
	}
}

// check that namespaced objects with no namespace go to the default namespace like kubectl apply, going by the built-in kinds and the directory's own CustomResourceDefinitions
// cluster-scoped kinds stay without one, and a kind the directory has no CustomResourceDefinition for stays without one with a warning
// shaped like the corpus' online-boutique-release set, plain manifests applied with kubectl apply -n, and fixtures-kube-score, where the same object comes with and without namespace default
func TestFileSourceDefaultsNamespace(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"adservice.yaml": "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: adservice}\n---\n" +
			"apiVersion: v1\nkind: Service\nmetadata: {name: adservice}\n---\n" +
			"apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: adservice}\n",
		"web.yaml":      "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web, namespace: default}\n",
		"web-bare.yaml": "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web}\n",
		"settings.yaml": configMap,
		"rbac.yaml":     "apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata: {name: shop-read}\n---\napiVersion: v1\nkind: Namespace\nmetadata: {name: shop}\n",
		"crds.yaml": "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata: {name: carts.acme.example}\n" +
			"spec: {group: acme.example, scope: Namespaced, names: {kind: Cart, plural: carts}}\n---\n" +
			"apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata: {name: regions.acme.example}\n" +
			"spec: {group: acme.example, scope: Cluster, names: {kind: Region, plural: regions}}\n",
		"custom.yaml": "apiVersion: acme.example/v1\nkind: Cart\nmetadata: {name: checkout}\n---\n" +
			"apiVersion: acme.example/v1\nkind: Region\nmetadata: {name: east}\n---\n" +
			"apiVersion: other.example/v1\nkind: Widget\nmetadata: {name: w}\n",
	})
	res, err := collect.FileSource{Dir: dir}.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	// collecting each object's namespace by kind and name, the web Deployment twice under one key
	for _, o := range res.Objects {
		key := o.GetKind() + "/" + o.GetName()
		// checking if its already there with another namespace, if so both copies didnt end up as one id
		if ns, ok := got[key]; ok && ns != o.GetNamespace() {
			t.Errorf("%s in %q and %q, want one namespace", key, ns, o.GetNamespace())
		}
		got[key] = o.GetNamespace()
	}
	want := map[string]string{
		"Deployment/adservice": "default", "Service/adservice": "default", "ServiceAccount/adservice": "default",
		"Deployment/web": "default", "ConfigMap/settings": "shop", "Cart/checkout": "default",
		"ClusterRole/shop-read": "", "Namespace/shop": "", "Region/east": "", "Widget/w": "",
		"CustomResourceDefinition/carts.acme.example": "", "CustomResourceDefinition/regions.acme.example": "",
	}
	// checking each object got the namespace it should
	for key, ns := range want {
		if g, ok := got[key]; !ok || g != ns {
			t.Errorf("%s namespace %q (read %v), want %q", key, g, ok, ns)
		}
	}
	msgs := map[string]string{}
	// collecting the findings by code
	for _, f := range res.Findings {
		msgs[f.Code] = f.Message
	}
	// checking one info finding counts the five defaulted, the web copy without a namespace among them
	if m := msgs["NAMESPACE_DEFAULTED"]; m != `5 namespaced objects have no metadata.namespace and are exported to namespace "default", where kubectl apply puts them without -n` {
		t.Errorf("NAMESPACE_DEFAULTED = %q", m)
	}
	// checking one warning names the kind it couldnt place
	if m := msgs["SCOPE_UNKNOWN"]; m != "1 object has no metadata.namespace and is of a kind with no CustomResourceDefinition in the directory (Widget), so it's exported as cluster-scoped" {
		t.Errorf("SCOPE_UNKNOWN = %q", m)
	}
}

// check that a Kustomization only listing files in the tree is skipped, with or without kind, and one whose output differs is refused naming why and the command that renders it
func TestFileSourceKustomize(t *testing.T) {
	// reading each Kustomization in its own subtest
	for _, tc := range []struct{ name, file, kustomization, want string }{
		{"resources only, no kind", "kustomization.yaml", "resources: [settings.yaml]\n", ""},
		{"resources written with ./", "kustomization.yml", "resources: [./settings.yaml]\n", ""},
		{"a file left out", "kustomization.yaml", "resources: []\n", "it leaves out settings.yaml"},
		{"a listed path that isnt the file", "kustomization.yaml", "resources: [prod/settings.yaml]\n", "it leaves out settings.yaml"},
		{"remote base over ssh", "kustomization.yaml", "resources:\n- git@gitlab.com:example/app.git\n", "it pulls in git@"},
		{"remote base with git::", "kustomization.yaml", "resources:\n- git::https://gitlab.com/example/app.git\n", "it pulls in git::"},
		{"patches", "Kustomization", "resources: [settings.yaml]\npatches: [{path: p.yaml}]\n", "it sets patches"},
		{"transformers", "kustomization.yaml", "namespace: prod\nimages: [{name: web, newTag: v2}]\n", "it sets images, namespace"},
		{"remote base", "kustomization.yaml", "resources:\n- https://github.com/example/app//base?ref=v1\n", "it pulls in https://"},
		{"outside the tree", "kustomization.yaml", "resources: [../../base]\n", "outside the directory read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"settings.yaml": configMap, tc.file: tc.kustomization})
			res, err := collect.FileSource{Dir: dir}.Collect(context.Background())
			// checking if this Kustomization should be skipped, if so the ConfigMap must be the only object read
			if tc.want == "" {
				// checking if the read failed or read more than the ConfigMap
				if err != nil || len(res.Objects) != 1 {
					t.Fatalf("got %v, want only the ConfigMap", err)
				}
				return
			}
			var kerr *collect.KustomizeError
			// checking if the error is a KustomizeError naming the directory, why and the command that renders it
			if !errors.As(err, &kerr) || kerr.Dir != dir || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "kubectl kustomize") {
				t.Errorf("got %v, want a KustomizeError with %q", err, tc.want)
			}
		})
	}
}

// check that an export read as manifests leaves out its own snapshots and verify reports, while a snapshots/ directory elsewhere is read
func TestFileSourceSkipsExportRecords(t *testing.T) {
	dir := t.TempDir()
	// cm gives back the yaml of a ConfigMap in shop with the given name
	cm := func(name string) string {
		return "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: " + name + ", namespace: shop}\n"
	}
	// writing each file, making its directories first
	for path, content := range map[string]string{
		"clusters/prod/cm.yaml":              cm("in-export"),
		"snapshots/2026-11-20-prod.json":     `{"schemaVersion": "setdrift.snapshot.v1alpha1"}`,
		"verify/2026-11-20-prod-report.json": `{"passed": true}`,
		"apps/snapshots/cm.yaml":             cm("app-snapshots"),
	} {
		p := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res, err := collect.FileSource{Dir: dir}.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	// collecting the names of the objects read
	for _, o := range res.Objects {
		names = append(names, o.GetName())
	}
	sort.Strings(names)
	// checking if both ConfigMaps outside the export's records were read
	if strings.Join(names, ",") != "app-snapshots,in-export" {
		t.Errorf("read %v, want app-snapshots and in-export", names)
	}
}

// check that an export's cluster_profile/ and translations/ are left out, with its own kustomization too, while a cluster_profile/ outside an export is read
func TestFileSourceSkipsClusterProfile(t *testing.T) {
	dir := t.TempDir()
	// cm gives back the yaml of a ConfigMap in shop with the given name
	cm := func(name string) string {
		return "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: " + name + ", namespace: shop}\n"
	}
	// writing each file, making its directories first
	for path, content := range map[string]string{
		"clusters/prod/.setdrift-export":             "{}",
		"clusters/prod/kustomization.yaml":           "resources: [cm.yaml]\n",
		"clusters/prod/cm.yaml":                      cm("in-export"),
		"clusters/prod/cluster_profile/profile.json": `{"network": {"pod_cidrs": ["10.244.0.0/16"]}}`,
		"clusters/prod/cluster_profile/vpc.yaml":     "AWSTemplateFormatVersion: '2010-09-09'\n",
		// a translation is patches of the export's manifests, with a kustomization that would be refused, and is left out the same way
		"clusters/prod/translations/te2g/kustomization.yaml": "resources: [../../cm.yaml]\npatches: [{patch: '[]', target: {kind: ConfigMap}}]\n",
		"clusters/prod/translations/te2g/equivalents/x.yaml": cm("translated"),
		"apps/cluster_profile/cm.yaml":                       cm("not-an-export"),
	} {
		p := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res, err := collect.FileSource{Dir: dir}.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	// collecting the names of the objects read
	for _, o := range res.Objects {
		names = append(names, o.GetName())
	}
	sort.Strings(names)
	// checking if only the export's own ConfigMap and the one outside an export were read
	if strings.Join(names, ",") != "in-export,not-an-export" {
		t.Errorf("read %v, want in-export and not-an-export", names)
	}
}

// check that a symlink in the directory isnt followed, since it could lead to a file outside it
func TestFileSourceSkipsSymlinks(t *testing.T) {
	// checking if its Windows, if so the test is skipped
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	outside := filepath.Join(t.TempDir(), "outside.yaml")
	if err := os.WriteFile(outside, []byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: outside, namespace: shop}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := writeFiles(t, map[string]string{"in.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: in, namespace: shop}\n"})
	if err := os.Symlink(outside, filepath.Join(dir, "link.yaml")); err != nil {
		t.Fatal(err)
	}
	res, err := collect.FileSource{Dir: dir}.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// checking if only the ConfigMap in the directory was read
	if len(res.Objects) != 1 || res.Objects[0].GetName() != "in" {
		t.Errorf("read %d objects, want only the ConfigMap in the directory", len(res.Objects))
	}
}

// check that a manifest in a subfolder the Kustomization doesnt list is caught, while a subfolder with its own Kustomization is its own unit
func TestFileSourceKustomizeNested(t *testing.T) {
	k := "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources: [settings.yaml]\n"
	dir := writeFiles(t, map[string]string{"settings.yaml": configMap, "kustomization.yaml": k, "extra/more.yaml": strings.Replace(configMap, "settings", "more", 1)})
	// checking if the unlisted manifest in a subfolder is named in the error
	if _, err := (collect.FileSource{Dir: dir}).Collect(context.Background()); err == nil || !strings.Contains(err.Error(), "it leaves out extra/more.yaml") {
		t.Errorf("unlisted nested manifest: %v", err)
	}
	dir = writeFiles(t, map[string]string{"settings.yaml": configMap, "kustomization.yaml": k,
		"app/more.yaml": strings.Replace(configMap, "settings", "more", 1), "app/kustomization.yaml": strings.Replace(k, "settings.yaml", "more.yaml", 1)})
	// checking if a subfolder with its own Kustomization is read as its own unit, both ConfigMaps read
	if res, err := (collect.FileSource{Dir: dir}).Collect(context.Background()); err != nil || len(res.Objects) != 2 {
		t.Errorf("a subfolder with its own Kustomization: %v", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests reading manifests from a directory, what gets skipped, what gets refused and that errors never print secret values

package collect_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/collect/kbuild"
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
		{"bad yaml", configMap + "---\nkind: [\n", "document 2: yaml doesn't parse at line 1 (content left out"},
		{"a mapping as a key", "apiVersion: v1\nkind: Secret\nmetadata: {name: db, namespace: shop}\nstringData:\n  ? {pw: hunter2}\n  : x\n", "document 1: yaml doesn't parse (content left out"},
		{"a list as a key", "apiVersion: v1\nkind: Secret\nmetadata: {name: db, namespace: shop}\nstringData:\n  ? [hunter2]\n  : x\n", "document 1: yaml doesn't parse (content left out"},
		{"a value the parser quotes", "apiVersion: v1\nkind: Secret\nmetadata: {name: db}\nstringData: {pw: \"hunter2\n", "document 1: yaml doesn't parse at line"},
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

// check that a Kustomization only listing files in the tree is skipped, with or without kind, and one that changes them is built with kustomize
func TestFileSourceKustomize(t *testing.T) {
	// reading each Kustomization in its own subtest, want is the namespace of the ConfigMap read, empty for none
	for _, tc := range []struct{ name, file, kustomization, want string }{
		{"resources only, no kind", "kustomization.yaml", "resources: [settings.yaml]\n", "shop"},
		{"resources written with ./", "kustomization.yml", "resources: [./settings.yaml]\n", "shop"},
		{"transformers", "kustomization.yaml", "resources: [settings.yaml]\nnamespace: prod\nimages: [{name: web, newTag: v2}]\n", "prod"},
		{"a patch", "Kustomization", "resources: [settings.yaml]\npatches: [{path: patch.yaml}]\n", "shop"},
		{"a file left out", "kustomization.yaml", "resources: []\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			patch := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: settings, namespace: shop}\ndata: {tier: gold}\n"
			dir := writeFiles(t, map[string]string{"settings.yaml": configMap, "patch.yaml": patch, tc.file: tc.kustomization})
			res, err := collect.FileSource{Dir: dir, Build: kbuild.Build}.Collect(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			// checking if nothing should be read, if so the warning must say the Kustomization leaves the files out
			if tc.want == "" {
				if len(res.Objects) != 0 || len(res.Findings) != 1 || res.Findings[0].Code != "KUSTOMIZE_LEFT_OUT" ||
					res.Findings[0].Message != "2 files in . not exported, the Kustomization there doesn't build them" {
					t.Errorf("got %d objects and %v, want none and a KUSTOMIZE_LEFT_OUT warning", len(res.Objects), res.Findings)
				}
				return
			}
			// checking if the ConfigMap is the only object read, in the namespace the build gives it, the patch file never read as an object
			if len(res.Objects) != 1 || res.Objects[0].GetNamespace() != tc.want {
				t.Fatalf("got %d objects, want only the ConfigMap in %s", len(res.Objects), tc.want)
			}
			// checking if a patched build carries the patch's data
			if tc.name == "a patch" {
				if tier, _, _ := unstructured.NestedString(res.Objects[0].Object, "data", "tier"); tier != "gold" {
					t.Errorf("data.tier = %q, want the patch's gold", tier)
				}
			}
		})
	}
}

// check that a Kustomization that would fetch anything, run helm or read outside the directory is refused with a KustomizeError naming why and the kubectl kustomize command that renders it
func TestFileSourceKustomizeRefused(t *testing.T) {
	// reading each Kustomization in its own subtest
	for _, tc := range []struct{ name, kustomization, want string }{
		{"remote base over ssh", "resources:\n- git@gitlab.com:acme/shop.git\n", "it pulls in gitlab.com:acme/shop.git"},
		{"remote base with a token", "resources:\n- https://deploy:tok3n-value@github.com/acme/shop//base?sig=q-tok3n-value\n", "it pulls in https://github.com/acme/shop//base,"},
		{"remote base with git::", "resources:\n- git::https://gitlab.com/acme/shop.git\n", "it pulls in git::"},
		{"remote base", "resources:\n- https://github.com/acme/shop//base?ref=v1\n", "it pulls in https://"},
		{"remote base with other fields", "namePrefix: prod-\nresources:\n- github.com/acme/shop/base\n", "it pulls in github.com"},
		{"remote component", "resources: [settings.yaml]\ncomponents:\n- https://github.com/acme/shop//components/tls\n", "it pulls in https://"},
		{"remote base with a dotted I", "resources: [settings.yaml, g\u0130thub.com/acme/shop]\n", "it pulls in g\u0130thub.com/acme/shop,"},
		{"remote base with a dotted I, scp form", "resources: [settings.yaml, \"G\u0130THUB.COM:acme/shop\"]\n", "it pulls in G\u0130THUB.COM:acme/shop,"},
		{"remote component with a dotted I", "resources: [settings.yaml]\ncomponents: [g\u0130thub.com/acme/shop//c]\n", "it pulls in g\u0130thub.com/acme/shop//c,"},
		{"remote patch", "resources: [settings.yaml]\npatches:\n- path: https://example.com/acme/patch.yaml\n", "it pulls in https://"},
		{"helm chart", "helmCharts:\n- name: shop\n  repo: https://charts.example.com/acme\n  version: 1.0.0\n", "it sets helmCharts, which renders a Helm chart"},
		{"helm globals", "resources: [settings.yaml]\nhelmGlobals: {chartHome: charts}\n", "it sets helmGlobals, which renders a Helm chart"},
		{"outside the tree", "resources: [../../base]\n", "outside the directory read"},
		{"outside the tree with a token", "resources:\n- ../https:/oauth2:tok3n-value@github.com/acme/shop\n", "it pulls in a URL that isn't shown since it may hold a credential, outside the directory read"},
		{"does not parse", "resources: [settings.yaml\n", "it does not parse"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"settings.yaml": configMap, "kustomization.yaml": tc.kustomization})
			_, err := collect.FileSource{Dir: dir, Build: kbuild.Build}.Collect(context.Background())
			var kerr *collect.KustomizeError
			// checking if the error is a KustomizeError naming the directory, why and the command that renders it
			// a Helm chart needs --enable-helm in the command
			cmd := "kubectl kustomize " + dir
			if strings.Contains(tc.want, "Helm") {
				cmd = "kubectl kustomize --enable-helm " + dir
			}
			// a credential in the ref never shows in the message, CleanURL takes it out
			if !errors.As(err, &kerr) || kerr.Dir != dir || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), cmd) ||
				strings.Contains(err.Error(), "tok3n-value") {
				t.Errorf("got %v, want a KustomizeError with %q", err, tc.want)
			}
		})
	}
}

// check that a Kustomization over the manifest file cap is refused with a KustomizeError naming its directory, before its read into memory
func TestFileSourceKustomizeTooLarge(t *testing.T) {
	dir := writeFiles(t, map[string]string{"settings.yaml": configMap, "kustomization.yaml": "namePrefix: shop-\n"})
	// truncating it past the cap, sparse so it takes no space
	if err := os.Truncate(filepath.Join(dir, "kustomization.yaml"), 65<<20); err != nil {
		t.Fatal(err)
	}
	_, err := collect.FileSource{Dir: dir, Build: kbuild.Build}.Collect(context.Background())
	var kerr *collect.KustomizeError
	if !errors.As(err, &kerr) || kerr.Dir != dir || !strings.Contains(err.Error(), "more than a manifest file can be") {
		t.Errorf("got %v, want a KustomizeError for its size", err)
	}
}

// check that a build kustomize refuses, a missing file or a plugin, stops the read with the kind of failure and the real directory
func TestFileSourceKustomizeBuildFails(t *testing.T) {
	// building each Kustomization in its own subtest
	for _, tc := range []struct{ name, kustomization, want string }{
		{"a listed path that isnt there", "resources: [prod/settings.yaml]\n", "a file or directory it names isn't there"},
		{"an exec plugin", "resources: [settings.yaml]\ngenerators: [plugin.yaml]\n", "it runs a plugin"},
		{"a patch outside its root", "resources: [settings.yaml]\npatches: [{path: ../patch.yaml}]\n", "it reads a file outside its own directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plugin := "apiVersion: acme.example.com/v1\nkind: ShopGenerator\nmetadata: {name: shop}\n"
			dir := writeFiles(t, map[string]string{"app/settings.yaml": configMap, "app/plugin.yaml": plugin, "patch.yaml": configMap, "app/kustomization.yaml": tc.kustomization})
			_, err := collect.FileSource{Dir: dir, Build: kbuild.Build}.Collect(context.Background())
			// checking if it failed naming the directory, kustomize's reason, and never the copy's path
			if err == nil || !strings.Contains(err.Error(), filepath.Join(dir, "app")+": kustomize can't build it") || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "/from-dir") {
				t.Errorf("got %v, want a build error with %q", err, tc.want)
			}
		})
	}
}

// check that a failed build never shows a value kustomize's message echoes, a generator literal or the scalar a replacement path runs into
func TestFileSourceKustomizeBuildFailsHidesValues(t *testing.T) {
	const value = "Hunter2SuperSecret"
	secret := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: shop, namespace: shop}\ndata:\n  DB_PASSWORD: " + value + "\n"
	// building each Kustomization in its own subtest
	for _, tc := range []struct{ name, kustomization, want string }{
		{"a literal with no equals sign", "secretGenerator:\n- name: db\n  literals:\n  - 'DB_PASSWORD: " + value + "'\n", "a generator's literals, files or envs don't load"},
		{"a literal with a space", "resources: [settings.yaml]\nconfigMapGenerator:\n- name: db\n  literals:\n  - DB_PASSWORD " + value + "\n", "a generator's literals, files or envs don't load"},
		{"a replacement into a scalar", "resources: [settings.yaml]\nreplacements:\n- source: {kind: ConfigMap, name: shop, fieldPath: metadata.name}\n" +
			"  targets:\n  - select: {kind: ConfigMap}\n    fieldPaths: [data.DB_PASSWORD.x]\n", "a replacement doesn't apply"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"app/settings.yaml": secret, "app/kustomization.yaml": tc.kustomization})
			_, err := collect.FileSource{Dir: dir, Build: kbuild.Build}.Collect(context.Background())
			// checking if it failed naming the directory and the kind of failure, and never the value
			if err == nil || !strings.Contains(err.Error(), filepath.Join(dir, "app")+": kustomize can't build it ("+tc.want+")") || strings.Contains(err.Error(), value) {
				t.Errorf("got %v, want a build error with %q and no value", err, tc.want)
			}
		})
	}
}

// check that a Kustomization the read skips, under an export's snapshots, verify, cluster_profile or translations, is still refused when a built one loads it and it names a URL, and nothing is fetched
func TestFileSourceKustomizeSkippedRemote(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: fetched, namespace: shop}\n"))
	}))
	defer srv.Close()
	// reading each skipped directory in its own subtest
	for _, tc := range []struct{ name, from, skipped string }{
		{"snapshots", ".", "snapshots/shop"},
		{"verify", ".", "verify/shop"},
		{"cluster_profile", "clusters/prod", "clusters/prod/cluster_profile"},
		{"translations", "clusters/prod", "clusters/prod/translations/gke"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rel, err := filepath.Rel(tc.from, tc.skipped)
			if err != nil {
				t.Fatal(err)
			}
			dir := writeFiles(t, map[string]string{
				"clusters/prod/.setdrift-export":                "{}",
				"clusters/prod/settings.yaml":                   configMap,
				filepath.Join(tc.from, "kustomization.yaml"):    "resources: [" + filepath.ToSlash(rel) + "]\nnamespace: shop\n",
				filepath.Join(tc.skipped, "kustomization.yaml"): "resources:\n- " + srv.URL + "/shop.yaml?sig=tok3n-value\n",
			})
			_, err = collect.FileSource{Dir: dir, Build: kbuild.Build}.Collect(context.Background())
			var kerr *collect.KustomizeError
			// checking if nothing was fetched and the error is a KustomizeError naming the skipped Kustomization and the URL without its query
			if hits.Load() != 0 {
				t.Fatalf("%d requests reached the server", hits.Load())
			}
			if !errors.As(err, &kerr) || kerr.Dir != filepath.Join(dir, tc.skipped) || !strings.Contains(err.Error(), "it pulls in "+srv.URL+"/shop.yaml, and the read never fetches anything") ||
				strings.Contains(err.Error(), "tok3n-value") {
				t.Errorf("got %v, want a KustomizeError for %s", err, tc.skipped)
			}
		})
	}
}

// check that an acme/shop overlay is built over its base, with its namePrefix, commonLabels and patch, each file read once, the base not exported on its own, and other files still read
func TestFileSourceKustomizeOverlay(t *testing.T) {
	deployment := "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web, namespace: shop}\n" +
		"spec:\n  replicas: 1\n  selector: {matchLabels: {app: web}}\n  template:\n    metadata: {labels: {app: web}}\n" +
		"    spec: {containers: [{name: web, image: ghcr.io/acme/shop-web:1.0}]}\n"
	dir := writeFiles(t, map[string]string{
		"base/deployment.yaml":                deployment,
		"base/kustomization.yaml":             "resources: [deployment.yaml]\ncommonLabels: {team: shop}\n",
		"overlays/prod/kustomization.yaml":    "resources: [../../base]\nnamePrefix: prod-\ncommonLabels: {env: prod}\npatches: [{path: replicas.yaml}]\n",
		"overlays/prod/replicas.yaml":         "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web, namespace: shop}\nspec: {replicas: 3}\n",
		"overlays/staging/kustomization.yaml": "resources: [../../base]\nnameSuffix: -staging\n",
		"namespace.yaml":                      "apiVersion: v1\nkind: Namespace\nmetadata: {name: shop}\n",
	})
	res, err := collect.FileSource{Dir: dir, Build: kbuild.Build}.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	// naming each object read, kind, name and its labels and replicas where it has them
	for _, o := range res.Objects {
		replicas, _, _ := unstructured.NestedInt64(o.Object, "spec", "replicas")
		got = append(got, fmt.Sprintf("%s %s %v %d", o.GetKind(), o.GetName(), o.GetLabels(), replicas))
	}
	want := []string{
		"Namespace shop map[] 0",
		"Deployment prod-web map[env:prod team:shop] 3",
		"Deployment web-staging map[team:shop] 1",
	}
	// checking if the read gave the namespace, then each overlay's build in path order, and nothing from the base or the patch on its own
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// checking if nothing was reported left out, the patch and the base are read by the builds
	for _, f := range res.Findings {
		if f.Code == "KUSTOMIZE_LEFT_OUT" {
			t.Errorf("unexpected %s", f.Message)
		}
	}
}

// check that without a builder a Kustomization that changes its files is refused naming why, as a read that cant build it must be
func TestFileSourceKustomizeNoBuilder(t *testing.T) {
	dir := writeFiles(t, map[string]string{"settings.yaml": configMap, "kustomization.yaml": "resources: [settings.yaml]\nnamespace: prod\nnamePrefix: prod-\n"})
	_, err := collect.FileSource{Dir: dir}.Collect(context.Background())
	var kerr *collect.KustomizeError
	// checking if the error is a KustomizeError naming the fields and the command that renders it
	if !errors.As(err, &kerr) || !strings.Contains(err.Error(), "it sets namePrefix, namespace") || !strings.Contains(err.Error(), "kubectl kustomize "+dir) {
		t.Errorf("got %v, want a KustomizeError naming namePrefix and namespace", err)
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

// check that a file a Kustomization deep in an export leaves out is still read when the directory is named relative to where setdrift runs, like --from-dir exports/acme
func TestFileSourceRelativeExport(t *testing.T) {
	cm := func(name string) string {
		return "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: " + name + ", namespace: shop}\n"
	}
	dir := writeFiles(t, map[string]string{
		"exports/acme/clusters/prod/.setdrift-export":           "{}",
		"exports/acme/clusters/prod/shop/kustomization.yaml":    "resources: [cm.yaml]\n",
		"exports/acme/clusters/prod/shop/cm.yaml":               cm("listed"),
		"exports/acme/clusters/prod/shop/external-secrets.yaml": cm("left-out"),
	})
	t.Chdir(dir)
	res, err := collect.FileSource{Dir: filepath.Join("exports", "acme"), Build: kbuild.Build}.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	// collecting the names of the objects read
	for _, o := range res.Objects {
		names = append(names, o.GetName())
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "left-out,listed" {
		t.Errorf("read %v, want left-out and listed", names)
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

// check that a manifest in a subfolder the Kustomization doesnt list is left out, while a subfolder with its own Kustomization is its own unit
func TestFileSourceKustomizeNested(t *testing.T) {
	k := "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources: [settings.yaml]\n"
	dir := writeFiles(t, map[string]string{"settings.yaml": configMap, "kustomization.yaml": k, "extra/more.yaml": strings.Replace(configMap, "settings", "more", 1)})
	// checking if the unlisted manifest in a subfolder is left out of the build with a warning, as kubectl kustomize leaves it out
	res, err := (collect.FileSource{Dir: dir, Build: kbuild.Build}).Collect(context.Background())
	if err != nil || len(res.Objects) != 1 || len(res.Findings) != 1 || res.Findings[0].Message != "1 file in . not exported, the Kustomization there doesn't build it" {
		t.Errorf("unlisted nested manifest: %v %v", err, res)
	}
	dir = writeFiles(t, map[string]string{"settings.yaml": configMap, "kustomization.yaml": k,
		"app/more.yaml": strings.Replace(configMap, "settings", "more", 1), "app/kustomization.yaml": strings.Replace(k, "settings.yaml", "more.yaml", 1)})
	// checking if a subfolder with its own Kustomization is read as its own unit, both ConfigMaps read
	if res, err := (collect.FileSource{Dir: dir, Build: kbuild.Build}).Collect(context.Background()); err != nil || len(res.Objects) != 2 {
		t.Errorf("a subfolder with its own Kustomization: %v", err)
	}
}

// fetchServer starts a server that counts the requests it gets and answers each with a ConfigMap, so a test sees whether a build reached the network
func fetchServer(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	hits := &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: fetched, namespace: shop}\n"))
	}))
	t.Cleanup(srv.Close)
	return srv.URL, hits
}

// check that no route kustomize has to the network is taken: a generator's key=url files, builtin plugin configs named by generators, transformers or validators, as files, inline, in a List, in a skipped folder or built from a directory, and every path field
// each is refused naming why, before kustomize runs, and nothing reaches the server
func TestFileSourceKustomizeNeverFetches(t *testing.T) {
	u, hits := fetchServer(t)
	// gen is a builtin ConfigMapGenerator config reading the url given
	gen := func(url string) string {
		return "apiVersion: builtin\nkind: ConfigMapGenerator\nmetadata: {name: db}\nfiles:\n- " + url + "\n"
	}
	// patch is a builtin PatchTransformer config reading the url given
	patch := func(url string) string {
		return "apiVersion: builtin\nkind: PatchTransformer\nmetadata: {name: p}\npath: " + url + "\ntarget: {kind: ConfigMap}\n"
	}
	const fetches = ", and the read never fetches anything"
	// reading each directory in its own subtest
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"configMapGenerator files key=url", map[string]string{"app/kustomization.yaml": "resources: [settings.yaml]\nconfigMapGenerator:\n- name: db\n  files:\n  - k=" + u + "/a?sig=tok3n-value\n"}, "it pulls in " + u + "/a" + fetches},
		{"secretGenerator files key=url", map[string]string{"app/kustomization.yaml": "resources: [settings.yaml]\nsecretGenerator:\n- name: db\n  files:\n  - k=" + u + "/b?sig=tok3n-value\n"}, "it pulls in " + u + "/b" + fetches},
		{"generator file", map[string]string{"app/gen.yaml": gen(u + "/c?sig=tok3n-value"), "app/kustomization.yaml": "resources: [settings.yaml]\ngenerators: [gen.yaml]\n"}, "gen.yaml, a plugin config that pulls in " + u + "/c" + fetches},
		{"generator file with no yaml extension", map[string]string{"app/gen.txt": gen(u + "/c"), "app/kustomization.yaml": "resources: [settings.yaml]\ngenerators: [gen.txt]\n"}, "gen.txt, a plugin config that pulls in " + u + "/c" + fetches},
		{"transformer file", map[string]string{"app/t.yaml": patch(u + "/d"), "app/kustomization.yaml": "resources: [settings.yaml]\ntransformers: [t.yaml]\n"}, "t.yaml, a plugin config that pulls in " + u + "/d" + fetches},
		{"validator file", map[string]string{"app/t.yaml": patch(u + "/q"), "app/kustomization.yaml": "resources: [settings.yaml]\nvalidators: [t.yaml]\n"}, "t.yaml, a plugin config that pulls in " + u + "/q" + fetches},
		{"transformer in a List", map[string]string{"app/t.yaml": "apiVersion: v1\nkind: List\nitems:\n- apiVersion: builtin\n  kind: PatchTransformer\n  metadata: {name: p}\n  path: " + u + "/d\n  target: {kind: ConfigMap}\n",
			"app/kustomization.yaml": "resources: [settings.yaml]\ntransformers: [t.yaml]\n"}, "t.yaml, a plugin config that pulls in " + u + "/d" + fetches},
		{"transformer as json with an escape", map[string]string{"app/t.json": `{"apiVersion":"built\u0069n","kind":"PatchTransformer","metadata":{"name":"p"},"path":"` + u + `/d","target":{"kind":"ConfigMap"}}`,
			"app/kustomization.yaml": "resources: [settings.yaml]\ntransformers: [t.json]\n"}, "t.json, a plugin config that pulls in " + u + "/d" + fetches},
		{"transformer with a slash before builtin", map[string]string{"app/t.yaml": strings.Replace(patch(u+"/d"), "apiVersion: builtin", "apiVersion: /builtin", 1),
			"app/kustomization.yaml": "resources: [settings.yaml]\ntransformers: [t.yaml]\n"}, "t.yaml, a plugin config that pulls in " + u + "/d" + fetches},
		{"inline generator", map[string]string{"app/kustomization.yaml": "resources: [settings.yaml]\ngenerators:\n- |\n  apiVersion: builtin\n  kind: ConfigMapGenerator\n  metadata: {name: db}\n  files:\n  - " + u + "/e\n"},
			"its generators hold a plugin config that pulls in " + u + "/e" + fetches},
		{"inline transformer", map[string]string{"app/kustomization.yaml": "resources: [settings.yaml]\ntransformers:\n- |\n  apiVersion: builtin\n  kind: PatchTransformer\n  metadata: {name: p}\n  path: " + u + "/e\n  target: {kind: ConfigMap}\n"},
			"its transformers hold a plugin config that pulls in " + u + "/e" + fetches},
		{"generator file in an export's snapshots", map[string]string{"clusters/prod/.setdrift-export": "{}", "clusters/prod/settings.yaml": configMap, "snapshots/g/gen.yaml": gen(u + "/f"),
			"snapshots/g/kustomization.yaml": "generators: [gen.yaml]\n", "kustomization.yaml": "resources: [snapshots/g]\nnamespace: shop\n"}, "gen.yaml, a plugin config that pulls in " + u + "/f" + fetches},
		{"transformers built from a directory", map[string]string{"app/kustomization.yaml": "resources: [settings.yaml]\ntransformers: [../tx]\n",
			"tx/t.yaml":             "apiVersion: v1\nkind: PatchTransformer\nmetadata: {name: p}\ntarget: {kind: ConfigMap}\n",
			"tx/kustomization.yaml": "resources: [t.yaml]\npatches:\n- target: {name: p}\n  patch: |\n    - op: replace\n      path: /apiVersion\n      value: builtin\n    - op: add\n      path: /path\n      value: " + u + "/x\n"},
			"its transformers name the directory ../tx, which kustomize builds into plugin configs the read can't check before they run"},
		{"openapi path", map[string]string{"app/kustomization.yaml": "resources: [settings.yaml]\nnamespace: shop\nopenapi:\n  path: " + u + "/g\n"}, "it pulls in " + u + "/g" + fetches},
		{"patch path", map[string]string{"app/kustomization.yaml": "resources: [settings.yaml]\npatches:\n- path: " + u + "/h\n"}, "it pulls in " + u + "/h" + fetches},
		{"patch path with no slashes", map[string]string{"app/kustomization.yaml": "resources: [settings.yaml]\npatches:\n- path: http:" + strings.TrimPrefix(u, "http://") + "/s\n"}, "it pulls in http:" + strings.TrimPrefix(u, "http://") + "/s" + fetches},
		{"crds", map[string]string{"app/kustomization.yaml": "resources: [settings.yaml]\nnamespace: shop\ncrds: [" + u + "/i]\n"}, "it pulls in " + u + "/i" + fetches},
		{"configurations", map[string]string{"app/kustomization.yaml": "resources: [settings.yaml]\nnamespace: shop\nconfigurations: [" + u + "/j]\n"}, "it pulls in " + u + "/j" + fetches},
		{"envs", map[string]string{"app/kustomization.yaml": "resources: [settings.yaml]\nconfigMapGenerator:\n- name: db\n  envs: [" + u + "/k]\n"}, "it pulls in " + u + "/k" + fetches},
		{"components", map[string]string{"app/kustomization.yaml": "resources: [settings.yaml]\ncomponents: [" + u + "/l]\n"}, "it pulls in " + u + "/l" + fetches},
		{"bases", map[string]string{"app/kustomization.yaml": "bases: [" + u + "/m]\nnamespace: shop\n"}, "it pulls in " + u + "/m" + fetches},
		{"an upper case scheme", map[string]string{"app/kustomization.yaml": "resources: [HTTP" + strings.TrimPrefix(u, "http") + "/n]\nnamespace: shop\n"}, "it pulls in HTTP" + strings.TrimPrefix(u, "http") + "/n" + fetches},
		{"patchesStrategicMerge", map[string]string{"app/kustomization.yaml": "resources: [settings.yaml]\npatchesStrategicMerge: [" + u + "/o]\n"}, "it pulls in " + u + "/o" + fetches},
		{"replacements path", map[string]string{"app/kustomization.yaml": "resources: [settings.yaml]\nreplacements:\n- path: " + u + "/p\n"}, "it pulls in " + u + "/p" + fetches},
		{"a component in another folder", map[string]string{"comp/kustomization.yaml": "apiVersion: kustomize.config.k8s.io/v1alpha1\nkind: Component\nresources: [" + u + "/r]\n",
			"app/kustomization.yaml": "resources: [settings.yaml]\ncomponents: [../comp]\n"}, "it pulls in " + u + "/r" + fetches},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"app/settings.yaml": configMap}
			for k, v := range tc.files {
				files[k] = v
			}
			before := hits.Load()
			_, err := collect.FileSource{Dir: writeFiles(t, files), Build: kbuild.Build}.Collect(context.Background())
			// checking if nothing reached the server, and the read was refused naming why and never the credential
			if n := hits.Load() - before; n != 0 {
				t.Fatalf("%d requests reached the server", n)
			}
			var kerr *collect.KustomizeError
			if !errors.As(err, &kerr) || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "tok3n-value") {
				t.Errorf("got %v, want a KustomizeError with %q", err, tc.want)
			}
		})
	}
}

// check that a url that is content, not a path, still builds: a generator literal, an inline patch's value, a generator's annotation, data in a resource and a literal in an inline builtin generator
func TestFileSourceKustomizeURLsInContentBuild(t *testing.T) {
	u, hits := fetchServer(t)
	// building each Kustomization in its own subtest
	for _, tc := range []struct{ name, kustomization string }{
		{"a generator literal", "resources: [settings.yaml]\nconfigMapGenerator:\n- name: db\n  literals: [url=" + u + "/a]\n"},
		{"an inline patch's value", "resources: [settings.yaml]\npatches:\n- target: {kind: ConfigMap}\n  patch: |\n    - op: add\n      path: /data\n      value: {url: " + u + "/b}\n"},
		{"a generator's annotation", "resources: [settings.yaml]\ngeneratorOptions:\n  annotations: {link: " + u + "/c}\nconfigMapGenerator:\n- name: db\n  literals: [a=b]\n"},
		{"a literal in an inline builtin generator", "resources: [settings.yaml]\ngenerators:\n- |\n  apiVersion: builtin\n  kind: ConfigMapGenerator\n  metadata: {name: db}\n  literals:\n  - url=" + u + "/d\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{
				"app/settings.yaml":      "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: settings, namespace: shop}\ndata: {docs: " + u + "/docs}\n",
				"app/kustomization.yaml": tc.kustomization,
			})
			_, err := collect.FileSource{Dir: dir, Build: kbuild.Build}.Collect(context.Background())
			// checking if it built and nothing reached the server
			if err != nil || hits.Load() != 0 {
				t.Errorf("got %v with %d requests, want a build and none", err, hits.Load())
			}
		})
	}
}

// check that a failed build names its kind from kustomize's own words, not from the paths it names, so a missing file in a folder called helm-values or patches isnt reported as Helm or a patch
func TestFileSourceKustomizeFailureIgnoresPaths(t *testing.T) {
	// building in each folder in its own subtest
	for _, folder := range []string{"helm-values", "patches", "external-plugin", "replacement"} {
		t.Run(folder, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{folder + "/settings.yaml": configMap, folder + "/kustomization.yaml": "resources: [settings.yaml, helm-missing.yaml]\nnamespace: shop\n"})
			_, err := collect.FileSource{Dir: dir, Build: kbuild.Build}.Collect(context.Background())
			// checking if it names the missing file as the kind of failure
			if err == nil || !strings.Contains(err.Error(), "kustomize can't build it (a file or directory it names isn't there)") {
				t.Errorf("got %v, want a missing file", err)
			}
		})
	}
}

// check that a document kustomize builds that doesnt parse back, a mapping as a key, never shows its value
func TestFileSourceKustomizeYAMLErrorHidesValues(t *testing.T) {
	const value = "Hunter2SuperSecret"
	// building each document in its own subtest
	for name, doc := range map[string]string{
		"a mapping as a key": "apiVersion: v1\nkind: Secret\nmetadata: {name: db, namespace: shop}\nstringData:\n  ? {pw: " + value + "}\n  : x\n",
		"a list as a key":    "apiVersion: v1\nkind: Secret\nmetadata: {name: db, namespace: shop}\nstringData:\n  ? [" + value + "]\n  : x\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"app/s.yaml": doc, "app/kustomization.yaml": "resources: [s.yaml]\nnamespace: shop\n"})
			_, err := collect.FileSource{Dir: dir, Build: kbuild.Build}.Collect(context.Background())
			// checking if it failed and never showed the value
			if err == nil || strings.Contains(err.Error(), value) {
				t.Errorf("got %v, want an error without the value", err)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

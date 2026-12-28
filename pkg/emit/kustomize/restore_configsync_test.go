// tests RESTORE.md's Config Sync note

package kustomize

import (
	"cmp"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/redact"
	pkgresource "setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that RESTORE.md names the repository of the fleet's RootSync, which is left out of the export, says Config Sync syncs the rest again, and counts what names a sync thats gone
func TestConfigSyncRestore(t *testing.T) {
	// res builds a resource with a manifest and a provenance
	res := func(apiVersion, kind, ns, name, manifest string, src snapshotv1alpha1.Source, manager string) *snapshotv1alpha1.Resource {
		return &snapshotv1alpha1.Resource{ApiVersion: apiVersion, Kind: kind, Namespace: ns, Name: name, ManifestJson: manifest,
			Provenance: &snapshotv1alpha1.Provenance{Source: src, Manager: manager}}
	}
	cm := func(name, manager string) *snapshotv1alpha1.Resource {
		return res("v1", "ConfigMap", "shop", name,
			`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"`+name+`","namespace":"shop","annotations":{"configsync.gke.io/git-context":"{\"repo\":\"https://github.com/acme/shop-apps\",\"branch\":\"dev\",\"rev\":\"HEAD\"}"}}}`,
			snapshotv1alpha1.Source_SOURCE_CONFIG_SYNC, manager)
	}
	s := &snapshotv1alpha1.Snapshot{
		Cluster:  &snapshotv1alpha1.Cluster{Name: "prod"},
		Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Resources: []*snapshotv1alpha1.Resource{
			res("configsync.gke.io/v1beta1", "RootSync", "config-management-system", "root-sync",
				`{"apiVersion":"configsync.gke.io/v1beta1","kind":"RootSync","metadata":{"name":"root-sync","namespace":"config-management-system"},"spec":{"sourceType":"git","git":{"repo":"https://github.com/acme/shop","branch":"main","dir":"clusters/prod"}}}`,
				snapshotv1alpha1.Source_SOURCE_PLATFORM, "gke"),
			res("configsync.gke.io/v1beta1", "RepoSync", "shop", "repo-sync",
				`{"apiVersion":"configsync.gke.io/v1beta1","kind":"RepoSync","metadata":{"name":"repo-sync","namespace":"shop"},"spec":{"git":{"repo":"https://github.com/acme/shop-apps","revision":"v1.2.0","dir":"apps"}}}`,
				snapshotv1alpha1.Source_SOURCE_CONFIG_SYNC, "config-management-system/root-sync"),
			cm("web", "config-management-system/root-sync"),
			cm("cart", "shop/repo-sync"),
			cm("stock", "shop/gone-sync"),
			cm("orders", ""),
		},
	}
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	md := string(mustRead(t, filepath.Join(ClusterDir(dir, "prod"), "RESTORE.md")))
	for _, want := range []string{
		"**Config Sync.** 4 objects are synced from Git by Config Sync.",
		"| RootSync `config-management-system/root-sync` | `https://github.com/acme/shop` | `main` | `clusters/prod` | 2 | no, the platform's |",
		"| RepoSync `shop/repo-sync` | `https://github.com/acme/shop-apps` | `v1.2.0` | `apps` | 1 | yes |",
		"| RepoSync `shop/gone-sync` | `https://github.com/acme/shop-apps` | `dev` | unknown | 1 | no, not in the snapshot |",
		"The platform created RootSync `config-management-system/root-sync`, so it's not in this export.",
		"1 object carries Config Sync's markers",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("RESTORE.md lacks %q:\n%s", want, md)
		}
	}
}

// check that a credential in a sync's source never reaches RESTORE.md, from a git repo, an OCI image, a Helm repo or the git-context annotation
func TestConfigSyncRestoreCredentials(t *testing.T) {
	sync := func(kind, ns, name, spec string) *snapshotv1alpha1.Resource {
		return &snapshotv1alpha1.Resource{ApiVersion: "configsync.gke.io/v1beta1", Kind: kind, Namespace: ns, Name: name,
			ManifestJson: `{"apiVersion":"configsync.gke.io/v1beta1","kind":"` + kind + `","metadata":{"name":"` + name + `","namespace":"` + ns + `"},"spec":` + spec + `}`,
			Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "gke"}}
	}
	s := &snapshotv1alpha1.Snapshot{
		Cluster:  &snapshotv1alpha1.Cluster{Name: "prod"},
		Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Resources: []*snapshotv1alpha1.Resource{
			sync("RootSync", "config-management-system", "root-sync", `{"git":{"repo":"https://ci:tok3n-value@github.com/acme/shop.git?private_token=tok3n-value","branch":"main"}}`),
			sync("RepoSync", "shop", "oci", `{"sourceType":"oci","oci":{"image":"https://ci:tok3n-value@registry.example.com/acme/shop/config"}}`),
			sync("RepoSync", "cart", "helm", `{"sourceType":"helm","helm":{"repo":"https://ci:tok3n-value@charts.example.com","chart":"cart"}}`),
			{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "stock", Name: "web",
				ManifestJson: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"web","namespace":"stock","annotations":{"configsync.gke.io/git-context":"{\"repo\":\"https://ci:tok3n-value@github.com/acme/stock\",\"branch\":\"main\"}"}}}`,
				Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_CONFIG_SYNC, Manager: "stock/repo-sync"}},
			sync("RepoSync", "orders", "scp", `{"git":{"repo":"deploy@github.com:acme/orders.git"}}`),
		},
	}
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	md := string(mustRead(t, filepath.Join(ClusterDir(dir, "prod"), "RESTORE.md")))
	if strings.Contains(md, "tok3n") || strings.Contains(md, "ci:") || strings.Contains(md, "deploy@") {
		t.Errorf("RESTORE.md shows a credential:\n%s", md)
	}
	for _, want := range []string{"| `https://github.com/acme/shop.git` |", "| `https://registry.example.com/acme/shop/config` |", "| `https://charts.example.com` chart `cart` |", "| `https://github.com/acme/stock` |", "| `github.com:acme/orders.git` |"} {
		if !strings.Contains(md, want) {
			t.Errorf("RESTORE.md lacks %q:\n%s", want, md)
		}
	}
}

// check that RESTORE.md shows a digest-pinned OCI image and an SSH git repo as written, with the git user the clone needs
func TestConfigSyncRestoreSources(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	sync := func(ns, name, spec string) *snapshotv1alpha1.Resource {
		return &snapshotv1alpha1.Resource{ApiVersion: "configsync.gke.io/v1beta1", Kind: "RepoSync", Namespace: ns, Name: name,
			ManifestJson: `{"apiVersion":"configsync.gke.io/v1beta1","kind":"RepoSync","metadata":{"name":"` + name + `","namespace":"` + ns + `"},"spec":` + spec + `}`,
			Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "gke"}}
	}
	s := &snapshotv1alpha1.Snapshot{
		Cluster:  &snapshotv1alpha1.Cluster{Name: "prod"},
		Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Resources: []*snapshotv1alpha1.Resource{
			sync("shop", "oci", `{"sourceType":"oci","oci":{"image":"us-docker.pkg.dev/acme/shop/config@`+digest+`"}}`),
			sync("cart", "scp", `{"git":{"repo":"git@github.com:acme/cart.git"}}`),
			sync("stock", "ssh", `{"git":{"repo":"ssh://git@github.com/acme/stock.git"}}`),
		},
	}
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	md := string(mustRead(t, filepath.Join(ClusterDir(dir, "prod"), "RESTORE.md")))
	for _, want := range []string{"| `us-docker.pkg.dev/acme/shop/config@" + digest + "` |", "| `git@github.com:acme/cart.git` |", "| `ssh://git@github.com/acme/stock.git` |"} {
		if !strings.Contains(md, want) {
			t.Errorf("RESTORE.md lacks %q:\n%s", want, md)
		}
	}
}

// check that a digest-pinned OCI image and an SSH git repo still show as written once the redactor has run on each object, as the collector does, in a sync and in the git-context annotation
func TestConfigSyncRestoreCollectedSources(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	collected := func(m string) string {
		u := &unstructured.Unstructured{}
		if err := json.Unmarshal([]byte(m), &u.Object); err != nil {
			t.Fatal(err)
		}
		o := pkgresource.New(u)
		// invoking redact.Object as the collector does on each object, its defined in pkg/redact/redact.go
		redact.Object(o)
		b, err := json.Marshal(o.Object)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	sync := func(ns, name, spec string) *snapshotv1alpha1.Resource {
		return &snapshotv1alpha1.Resource{ApiVersion: "configsync.gke.io/v1beta1", Kind: "RepoSync", Namespace: ns, Name: name,
			ManifestJson: collected(`{"apiVersion":"configsync.gke.io/v1beta1","kind":"RepoSync","metadata":{"name":"` + name + `","namespace":"` + ns + `"},"spec":` + spec + `}`),
			Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "gke"}}
	}
	annotated := func(ns, repo string) *snapshotv1alpha1.Resource {
		ctx, _ := json.Marshal(map[string]string{"repo": repo, "branch": "main"})
		cm, _ := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
			"metadata": map[string]any{"name": "web", "namespace": ns, "annotations": map[string]any{"configsync.gke.io/git-context": string(ctx)}}})
		return &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: ns, Name: "web", ManifestJson: collected(string(cm)),
			Provenance: &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_CONFIG_SYNC, Manager: ns + "/repo-sync"}}
	}
	md := syncRestore(t, []*snapshotv1alpha1.Resource{
		sync("shop", "oci", `{"sourceType":"oci","oci":{"image":"us-docker.pkg.dev/acme/shop/config@`+digest+`"}}`),
		sync("cart", "scp", `{"git":{"repo":"git@github.com:acme/cart.git"}}`),
		sync("stock", "ssh", `{"git":{"repo":"ssh://git@github.com/acme/stock.git"}}`),
		annotated("orders", "git@github.com:acme/orders.git"),
		annotated("billing", "ssh://git@github.com/acme/billing.git"),
		annotated("config", "us-docker.pkg.dev/acme/config@"+digest),
	})
	for _, want := range []string{
		"| `us-docker.pkg.dev/acme/shop/config@" + digest + "` |", "| `git@github.com:acme/cart.git` |", "| `ssh://git@github.com/acme/stock.git` |",
		"| `git@github.com:acme/orders.git` |", "| `ssh://git@github.com/acme/billing.git` |", "| `us-docker.pkg.dev/acme/config@" + digest + "` |",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("RESTORE.md lacks %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, hiddenSource) {
		t.Errorf("RESTORE.md hides a source it should show:\n%s", md)
	}
}

// fake tokens for the tests below, split so no scanner takes them for real ones
var (
	fakeGitHubToken = "ghp_" + "Ab3dEf5hIj7lMn9pQr1tUv3xYz5bCd7fGh9j"
	fakeGitLabToken = "glpat-" + "Xy7Kq2Lm9Pn4Rs6Tv8Wz"
)

// fieldSyncs gives back a RepoSync per field a credential can hide in, each manifest as given, and the ConfigMap whose git-context annotation names a branch
func fieldSyncs(manifest func(string) string) []*snapshotv1alpha1.Resource {
	specs := map[string]string{
		"git-revision": `{"git":{"repo":"https://github.com/acme/shop","revision":"` + fakeGitHubToken + `"}}`,
		"git-branch":   `{"git":{"repo":"https://github.com/acme/shop","branch":"` + fakeGitHubToken + `"}}`,
		"git-dir":      `{"git":{"repo":"https://github.com/acme/shop","dir":"x?token=` + fakeGitLabToken + `"}}`,
		"git-dir-url":  `{"git":{"repo":"https://github.com/acme/shop","dir":"https://u:pw@` + `x/y"}}`,
		"oci-dir":      `{"sourceType":"oci","oci":{"image":"us-docker.pkg.dev/acme/shop/config","dir":"x?token=` + fakeGitLabToken + `"}}`,
		"helm-chart":   `{"sourceType":"helm","helm":{"repo":"https://charts.acme.io","chart":"https://u:pw@` + `c.acme.io/cart"}}`,
		"helm-version": `{"sourceType":"helm","helm":{"repo":"https://charts.acme.io","chart":"cart","version":"` + fakeGitHubToken + `"}}`,
	}
	var rs []*snapshotv1alpha1.Resource
	for _, name := range sortedMapKeys(specs) {
		rs = append(rs, &snapshotv1alpha1.Resource{ApiVersion: "configsync.gke.io/v1beta1", Kind: "RepoSync", Namespace: "shop", Name: name,
			ManifestJson: manifest(`{"apiVersion":"configsync.gke.io/v1beta1","kind":"RepoSync","metadata":{"name":"` + name + `","namespace":"shop"},"spec":` + specs[name] + `}`),
			Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "gke"}})
	}
	ctx, _ := json.Marshal(map[string]string{"repo": "https://github.com/acme/stock", "branch": fakeGitHubToken})
	cm, _ := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "web", "namespace": "stock", "annotations": map[string]any{"configsync.gke.io/git-context": string(ctx)}}})
	return append(rs, &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "stock", Name: "web", ManifestJson: manifest(string(cm)),
		Provenance: &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_CONFIG_SYNC, Manager: "stock/repo-sync"}})
}

// syncRestore emits the resources and gives back RESTORE.md
func syncRestore(t *testing.T, rs []*snapshotv1alpha1.Resource) string {
	t.Helper()
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}, Producer: &snapshotv1alpha1.Producer{Version: "test"}, Resources: rs}
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	return string(mustRead(t, filepath.Join(ClusterDir(dir, "prod"), "RESTORE.md")))
}

// leaked tells which part of a credential the fields above hold shows in RESTORE.md
func leaked(md string) []string {
	var out []string
	for _, s := range []string{fakeGitHubToken, fakeGitLabToken, "u:pw", "token="} {
		if strings.Contains(md, s) {
			out = append(out, s)
		}
	}
	return out
}

// check that a credential in a sync's revision, branch, directory, chart or version, or the annotation's branch, never reaches RESTORE.md once collected, as the redactor runs on each object first
func TestConfigSyncRestoreCollectedFields(t *testing.T) {
	collected := func(m string) string {
		u := &unstructured.Unstructured{}
		if err := json.Unmarshal([]byte(m), &u.Object); err != nil {
			t.Fatal(err)
		}
		o := pkgresource.New(u)
		// invoking redact.Object as the collector does on each object, its defined in pkg/redact/redact.go
		redact.Object(o)
		b, err := json.Marshal(o.Object)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	md := syncRestore(t, fieldSyncs(collected))
	if l := leaked(md); l != nil {
		t.Errorf("RESTORE.md shows %q:\n%s", l, md)
	}
	// the redactor replaces a chart URL with a password whole, so the placeholder shows where it was
	if !strings.Contains(md, "| `https://charts.acme.io` chart `SETDRIFT_REDACTED` |") {
		t.Errorf("RESTORE.md lacks the chart without its credential:\n%s", md)
	}
}

// check that RESTORE.md hides a credential in those fields even in a snapshot the redactor didnt see, and shows a usual revision, branch, directory and version as written
func TestConfigSyncRestoreFields(t *testing.T) {
	md := syncRestore(t, fieldSyncs(func(m string) string { return m }))
	if l := leaked(md); l != nil {
		t.Errorf("RESTORE.md shows %q:\n%s", l, md)
	}
	sha := strings.Repeat("0123456789", 4)
	sync := func(name, spec string) *snapshotv1alpha1.Resource {
		return &snapshotv1alpha1.Resource{ApiVersion: "configsync.gke.io/v1beta1", Kind: "RepoSync", Namespace: "shop", Name: name,
			ManifestJson: `{"apiVersion":"configsync.gke.io/v1beta1","kind":"RepoSync","metadata":{"name":"` + name + `","namespace":"shop"},"spec":` + spec + `}`,
			Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "gke"}}
	}
	md = syncRestore(t, []*snapshotv1alpha1.Resource{
		sync("branch", `{"git":{"repo":"https://github.com/acme/shop","branch":"main","dir":"clusters/prod"}}`),
		sync("tag", `{"git":{"repo":"https://github.com/acme/shop","revision":"v1.2.3"}}`),
		sync("sha", `{"git":{"repo":"https://github.com/acme/shop","revision":"`+sha+`"}}`),
		sync("oci", `{"sourceType":"oci","oci":{"image":"us-docker.pkg.dev/acme/shop/config","dir":"clusters/prod"}}`),
		sync("helm", `{"sourceType":"helm","helm":{"repo":"https://charts.acme.io","chart":"cart","version":"1.4.0"}}`),
		sync("ref", `{"git":{"repo":"https://github.com/acme/shop","revision":"refs/heads/release-1.2"}}`),
	})
	for _, want := range []string{
		"| `https://github.com/acme/shop` | `main` | `clusters/prod` |",
		"| `https://github.com/acme/shop` | `v1.2.3` | unknown |",
		"| `https://github.com/acme/shop` | `" + sha + "` | unknown |",
		"| `us-docker.pkg.dev/acme/shop/config` | unknown | `clusters/prod` |",
		"| `https://charts.acme.io` chart `cart` | `1.4.0` | unknown |",
		"| `https://github.com/acme/shop` | `refs/heads/release-1.2` | unknown |",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("RESTORE.md lacks %q:\n%s", want, md)
		}
	}
}

// check each field RESTORE.md's Config Sync table prints, both ways, a credential in any form never shows, and a usual value, a digest-pinned image or an SSH repo's git user shows as written
func TestConfigSyncRestoreFieldForms(t *testing.T) {
	const pw = "tok3n-value"
	digest := "sha256:" + strings.Repeat("a", 64)
	image := "us-docker.pkg.dev/acme/shop/config"
	sha := strings.Repeat("0123456789", 4)
	// each case puts value in field, then wants the column shown, the value itself when want is empty
	cases := []struct{ field, value, want string }{
		{"git.repo", "https://github.com/acme/shop", ""},
		{"git.repo", "git@github.com:acme/shop.git", ""},
		{"git.repo", "ssh://git@github.com/acme/shop.git", ""},
		{"git.repo", "https://ci:" + pw + "@github.com/acme/shop.git", "https://github.com/acme/shop.git"},
		{"git.repo", "https://" + fakeGitHubToken + "@github.com/acme/shop.git", "https://github.com/acme/shop.git"},
		{"git.repo", fakeGitHubToken + "@github.com:acme/shop.git", "github.com:acme/shop.git"},
		{"git.repo", "deploy:" + pw + "@github.com:acme/shop.git", "github.com:acme/shop.git"},
		{"git.repo", "git:" + pw + "@github.com:acme/shop.git", "github.com:acme/shop.git"},
		{"git.repo", "git@" + fakeGitHubToken + "@github.com:acme/shop.git", "github.com:acme/shop.git"},
		{"git.repo", "ssh://git:" + pw + "@github.com/acme/shop.git", "ssh://github.com/acme/shop.git"},
		{"git.repo", "https://github.com/acme/shop.git?private_token=" + pw, "https://github.com/acme/shop.git"},
		{"git.repo", "u%3A" + pw + "%40github.com/acme/shop", hiddenSource},
		{"git.repo", "u%253A" + pw + "%2540github.com/acme/shop", hiddenSource},
		{"git.repo", "u:" + pw + "\uFF20github.com/acme/shop", hiddenSource},
		{"git.revision", "v1.2.3", ""},
		{"git.revision", sha, ""},
		{"git.revision", "refs/heads/release-1.2", ""},
		{"git.revision", fakeGitHubToken, hiddenValue},
		{"git.revision", "u%3A" + pw + "%40x", hiddenValue},
		{"git.revision", "x?token=" + pw, hiddenValue},
		{"git.branch", "main", ""},
		{"git.branch", fakeGitHubToken, hiddenValue},
		{"git.branch", "deploy:" + pw + "@x", hiddenValue},
		{"git.branch", "u%253A" + pw + "%2540x", hiddenValue},
		{"git.dir", "clusters/prod", ""},
		{"git.dir", "https://u:" + pw + "@x/y", hiddenValue},
		{"git.dir", "x?token=" + pw, hiddenValue},
		{"git.dir", "x?token=" + fakeGitLabToken, hiddenValue},
		{"git.dir", "u%3A" + pw + "%40x/y", hiddenValue},
		{"git.dir", "u%253a" + pw + "%2540x/y", hiddenValue},
		{"git.dir", "u:" + pw + "\uFF20x/y", hiddenValue},
		{"git.dir", "u:" + pw + "\uFE6Bx/y", hiddenValue},
		{"git.dir", "u%3A" + pw + "%40x%zz", hiddenValue},
		{"git.dir", "u%3A" + pw + "%40x/100%", hiddenValue},
		{"git.dir", "u%2525252525253A" + pw + "%252525252540x", hiddenValue},
		{"git.dir", "u%252525253A" + pw + "%2525252540x", hiddenValue},
		{"git.dir", "u:" + pw + "&#64;x", hiddenValue},
		{"git.dir", "u:" + pw + "&#x40;x", hiddenValue},
		{"git.dir", "u:" + pw + "&commat;x", hiddenValue},
		{"git.dir", "u%3A" + pw + "%EF%BC%A0x", hiddenValue},
		{"git.dir", "clusters/100%", ""},
		{"git.branch", "feature/100%", ""},
		{"git.branch", "feature/50%25off", ""},
		{"git.branch", "u:" + pw + "&#64;x", hiddenValue},
		{"helm.version", "u%3A" + pw + "%40x%zz", hiddenValue},
		{"git.repo", "u:" + pw + "&#64;github.com/acme/shop", hiddenSource},
		{"oci.image", image, ""},
		{"oci.image", image + ":v1.2.0", ""},
		{"oci.image", image + "@" + digest, ""},
		{"oci.image", image + ":v1.2.0@" + digest, ""},
		{"oci.image", image + ":" + fakeGitHubToken, hiddenSource},
		{"oci.image", "u:" + pw + "@" + image + "@" + digest, hiddenSource},
		{"oci.image", "u%3A" + pw + "%40" + image, hiddenSource},
		{"oci.image", "https://ci:" + pw + "@registry.acme.io/acme/shop", "https://registry.acme.io/acme/shop"},
		{"oci.dir", "clusters/prod", ""},
		{"oci.dir", "x?token=" + pw, hiddenValue},
		{"oci.dir", "u%3A" + pw + "%40x", hiddenValue},
		{"helm.repo", "https://charts.acme.io", ""},
		{"helm.repo", "oci://us-docker.pkg.dev/acme/charts", ""},
		{"helm.repo", "https://ci:" + pw + "@charts.acme.io", "https://charts.acme.io"},
		{"helm.repo", "u%3A" + pw + "%40charts.acme.io", hiddenSource},
		{"helm.chart", "cart", ""},
		{"helm.chart", "https://u:" + pw + "@charts.acme.io/cart", "https://charts.acme.io/cart"},
		{"helm.chart", "u%3A" + pw + "%40charts.acme.io/cart", hiddenSource},
		{"helm.chart", fakeGitHubToken, hiddenSource},
		{"helm.version", "1.4.0", ""},
		{"helm.version", fakeGitHubToken, hiddenValue},
		{"helm.version", "u%3A" + pw + "%40x", hiddenValue},
		{"git-context.repo", "https://github.com/acme/shop", ""},
		{"git-context.repo", "git@github.com:acme/shop.git", ""},
		{"git-context.repo", "https://ci:" + pw + "@github.com/acme/shop", "https://github.com/acme/shop"},
		{"git-context.repo", fakeGitHubToken + "@github.com:acme/shop.git", "github.com:acme/shop.git"},
		{"git-context.repo", "u%3A" + pw + "%40github.com/acme/shop", hiddenSource},
		{"git-context.repo", "ssh://git@github.com/acme/shop.git", ""},
		{"git-context.repo", image + "@" + digest, ""},
		{"git-context.repo", image + ":v1.2.0@" + digest, ""},
		{"git-context.branch", "main", ""},
		{"git-context.branch", fakeGitHubToken, hiddenValue},
		{"git-context.branch", "u%3A" + pw + "%40x", hiddenValue},
		{"git-context.branch", "u:" + pw + "\uFF20x", hiddenValue},
		// a token alone before a fullwidth, small or escaped @, with no scheme, in every field
		{"git.repo", pw + "\uFF20github.com/acme/shop", hiddenSource},
		{"git.repo", pw + "\uFE6Bgithub.com/acme/shop", hiddenSource},
		{"git.repo", pw + "%40github.com/acme/shop", hiddenSource},
		{"git.repo", pw + "%2540github.com/acme/shop", hiddenSource},
		{"git.revision", pw + "\uFF20x", hiddenValue},
		{"git.revision", pw + "%40x", hiddenValue},
		{"git.branch", pw + "\uFF20x", hiddenValue},
		{"git.branch", pw + "%40x", hiddenValue},
		{"git.dir", pw + "\uFF20x/y", hiddenValue},
		{"git.dir", pw + "%40x/y", hiddenValue},
		{"oci.image", pw + "\uFF20" + image, hiddenSource},
		{"oci.image", pw + "%40" + image, hiddenSource},
		{"oci.dir", pw + "\uFF20x", hiddenValue},
		{"oci.dir", pw + "%40x", hiddenValue},
		{"helm.repo", pw + "\uFF20charts.acme.io", hiddenSource},
		{"helm.repo", pw + "%40charts.acme.io", hiddenSource},
		{"helm.chart", pw + "\uFF20charts.acme.io/cart", hiddenSource},
		{"helm.chart", pw + "%40charts.acme.io/cart", hiddenSource},
		{"helm.version", pw + "\uFF20x", hiddenValue},
		{"helm.version", pw + "%40x", hiddenValue},
		{"git-context.repo", pw + "\uFF20github.com/acme/shop", hiddenSource},
		{"git-context.repo", pw + "%40github.com/acme/shop", hiddenSource},
		{"git-context.branch", pw + "\uFF20x", hiddenValue},
		{"git-context.branch", pw + "%40x", hiddenValue},
	}
	for _, c := range cases {
		t.Run(c.field+"="+c.value, func(t *testing.T) {
			want := cmp.Or(c.want, c.value)
			kind, key, _ := strings.Cut(c.field, ".")
			var r *snapshotv1alpha1.Resource
			// checking if its the git-context annotation, if so a ConfigMap names it, with no sync in the snapshot so the table takes the annotation's
			if kind == "git-context" {
				g := map[string]string{"repo": "https://github.com/acme/shop", "branch": "main"}
				g[key] = c.value
				ctx, _ := json.Marshal(g)
				m, _ := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
					"metadata": map[string]any{"name": "web", "namespace": "shop", "annotations": map[string]any{"configsync.gke.io/git-context": string(ctx)}}})
				r = &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "web", ManifestJson: string(m),
					Provenance: &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_CONFIG_SYNC, Manager: "shop/repo-sync"}}
			} else {
				src := map[string]map[string]string{"git": {"repo": "https://github.com/acme/shop"}, "oci": {"image": image}, "helm": {"repo": "https://charts.acme.io", "chart": "cart"}}[kind]
				src[key] = c.value
				m, _ := json.Marshal(map[string]any{"apiVersion": "configsync.gke.io/v1beta1", "kind": "RepoSync",
					"metadata": map[string]any{"name": "repo-sync", "namespace": "shop"}, "spec": map[string]any{"sourceType": kind, kind: src}})
				r = &snapshotv1alpha1.Resource{ApiVersion: "configsync.gke.io/v1beta1", Kind: "RepoSync", Namespace: "shop", Name: "repo-sync", ManifestJson: string(m),
					Provenance: &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "gke"}}
			}
			md := syncRestore(t, []*snapshotv1alpha1.Resource{r})
			for _, s := range []string{pw, fakeGitHubToken, fakeGitLabToken} {
				if strings.Contains(md, s) && !strings.Contains(want, s) {
					t.Fatalf("RESTORE.md shows %q:\n%s", s, md)
				}
			}
			// finding the sync's row, its columns are the sync, where it syncs from, the revision and the directory
			var cols []string
			for _, l := range strings.Split(md, "\n") {
				if strings.HasPrefix(l, "| RepoSync `shop/repo-sync` |") {
					cols = strings.Split(strings.Trim(l, "| "), " | ")
				}
			}
			if len(cols) < 4 {
				t.Fatalf("RESTORE.md lacks the sync's row:\n%s", md)
			}
			col := map[string]int{"repo": 1, "image": 1, "chart": 1, "revision": 2, "branch": 2, "version": 2, "dir": 3}[key]
			got := cols[col]
			// checking if its a Helm source, if so the chart follows the repository in the same column
			if kind == "helm" && key == "chart" {
				got = strings.TrimPrefix(got, "`https://charts.acme.io` chart ")
			} else if kind == "helm" && key == "repo" {
				got = strings.TrimSuffix(got, " chart `cart`")
			}
			// a known value is a code span, unknown isnt
			got = strings.Trim(got, "`")
			if got != want {
				t.Errorf("%s %q shows as %q, want %q", c.field, c.value, got, want)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

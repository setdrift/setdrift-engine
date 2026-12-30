// tests the kustomize emitter, what goes where in an export, what gets applied and what never does

package kustomize

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sigs.k8s.io/kustomize/api/krusty"
	"sigs.k8s.io/kustomize/kyaml/filesys"
	"sigs.k8s.io/yaml"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// resource takes a kind, namespace and name, and builds a core test resource with a minimal manifest, with a redacted secret value when redacted is set
func resource(kind, ns, name string, redacted bool) *snapshotv1alpha1.Resource {
	r := &snapshotv1alpha1.Resource{
		ApiVersion:   "v1",
		Kind:         kind,
		Namespace:    ns,
		Name:         name,
		ManifestJson: `{"apiVersion":"v1","kind":"` + kind + `","metadata":{"name":"` + name + `","namespace":"` + ns + `"}}`,
	}
	// checking if redacted is set, if so the resource gets a secret value redaction
	if redacted {
		r.Redactions = []*snapshotv1alpha1.Redaction{{
			Path:   "data.password",
			Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE,
		}}
	}
	return r
}

// check that a resource with redacted values is written for reference, but no kustomization.yaml can reach it
func TestRedactedResourcesNotApplied(t *testing.T) {
	dir := t.TempDir()
	s := &snapshotv1alpha1.Snapshot{
		Cluster: &snapshotv1alpha1.Cluster{Name: "c"},
		Resources: []*snapshotv1alpha1.Resource{
			resource("ConfigMap", "shop", "settings", false),
			resource("Secret", "shop", "db-creds", true),
			// a Secret with no redactions (no data) stays in the applied set
			resource("Secret", "shop", "plain", false),
			// a namespace holding only redacted resources gets no kustomization
			resource("Secret", "vault", "token", true),
		},
	}
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "clusters", "c")

	// checking the redacted files and the applied Secret are written
	for _, f := range []string{
		"redacted/README.md",
		"redacted/namespaces/shop/secret/db-creds.yaml.redacted",
		"redacted/namespaces/vault/secret/token.yaml.redacted",
		"namespaces/shop/secret/plain.yaml",
	} {
		// checking if the file is missing
		if _, err := os.Stat(filepath.Join(root, f)); err != nil {
			t.Errorf("expected %s: %v", f, err)
		}
	}
	// checking no kustomization reaches redacted/ or the namespace of only redacted resources
	for _, f := range []string{"redacted/kustomization.yaml", "namespaces/vault/kustomization.yaml"} {
		// checking if the kustomization exists
		if _, err := os.Stat(filepath.Join(root, f)); err == nil {
			t.Errorf("%s should not exist", f)
		}
	}

	// no kustomization anywhere mentions a redacted resource or directory
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		// checking if the walk failed or its not a kustomization, if so its error goes back or the file is skipped
		if err != nil || d.Name() != "kustomization.yaml" {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		// checking the kustomization names none of the redacted ones
		for _, bad := range []string{"redacted", "db-creds", "vault"} {
			// checking if it names this one
			if strings.Contains(string(b), bad) {
				t.Errorf("%s references %q:\n%s", path, bad, b)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// check that redacted/ and its README are only written when something was redacted
func TestReadmeOnlyWhenNeeded(t *testing.T) {
	dir := t.TempDir()
	s := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{resource("ConfigMap", "shop", "settings", false)}}
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	// checking if redacted/ was written though no resource was redacted
	if _, err := os.Stat(filepath.Join(dir, "clusters", "cluster", redactedDir)); err == nil {
		t.Error("redacted/ written with no redacted resources")
	}
}

// check that UnmanagedOnly writes the unmanaged resources, the ones whose manager wasnt found or was only guessed, and leaves out the managed ones
func TestUnmanagedOnly(t *testing.T) {
	// src sets a resource's source, evidence and finding codes
	src := func(r *snapshotv1alpha1.Resource, s snapshotv1alpha1.Source, ev map[string]string, codes ...string) *snapshotv1alpha1.Resource {
		r.Provenance = &snapshotv1alpha1.Provenance{Source: s, Evidence: ev}
		// adding a finding per code
		for _, c := range codes {
			r.Findings = append(r.Findings, &snapshotv1alpha1.Finding{Code: c})
		}
		return r
	}
	s := &snapshotv1alpha1.Snapshot{
		Cluster: &snapshotv1alpha1.Cluster{Name: "c"},
		Resources: []*snapshotv1alpha1.Resource{
			src(resource("ConfigMap", "shop", "manual", false), snapshotv1alpha1.Source_SOURCE_UNMANAGED, nil),
			src(resource("ConfigMap", "shop", "argo", false), snapshotv1alpha1.Source_SOURCE_ARGO_CD, nil),
			src(resource("ConfigMap", "shop", "orphan", false), snapshotv1alpha1.Source_SOURCE_ARGO_CD, nil, "MANAGER_NOT_FOUND"),
			src(resource("ConfigMap", "shop", "templated", false), snapshotv1alpha1.Source_SOURCE_HELM, map[string]string{"confidence": "low"}),
			src(resource("ConfigMap", "shop", "operator", false), snapshotv1alpha1.Source_SOURCE_OPERATOR, nil),
		},
	}
	dir := t.TempDir()
	if err := (Emitter{UnmanagedOnly: true}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "clusters", "c", "namespaces", "shop", "kustomization.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	// checking the unmanaged and unsure ones are listed
	for _, want := range []string{"manual", "orphan", "templated"} {
		// checking if this one is missing
		if !strings.Contains(string(b), "configmap/"+want+".yaml") {
			t.Errorf("%s missing from:\n%s", want, b)
		}
	}
	// checking the managed ones are left out
	for _, unwanted := range []string{"argo", "operator"} {
		// checking if this one is listed
		if strings.Contains(string(b), "configmap/"+unwanted+".yaml") {
			t.Errorf("%s should be left out:\n%s", unwanted, b)
		}
	}
}

// check that a custom key template shapes the ExternalSecret's remote key, the README store example gets the region from the arn, external-secrets/ isnt applied and an unknown provider is refused
func TestExternalSecretKeyTemplate(t *testing.T) {
	es, err := DefaultExternalSecrets("aws-parameter-store")
	if err != nil {
		t.Fatal(err)
	}
	es.KeyTemplate = "/{{.Cluster}}/apps/{{.Name}}"
	s := &snapshotv1alpha1.Snapshot{
		Cluster:   &snapshotv1alpha1.Cluster{Name: "prod", ProviderId: "arn:aws:eks:eu-west-1:111122223333:cluster/prod"},
		Resources: []*snapshotv1alpha1.Resource{resource("Secret", "shop", "db", true)},
	}
	s.Resources[0].ManifestJson = `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db","namespace":"shop"},"data":{"password":"x"}}`
	dir := t.TempDir()
	if err := (Emitter{ExternalSecrets: es}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "clusters", "prod")
	b := mustRead(t, filepath.Join(root, "external-secrets", "namespaces", "shop", "externalsecret.external-secrets.io", "db.yaml"))
	// checking the ExternalSecret has the templated key, the store and the property
	for _, want := range []string{"key: /prod/apps/db", "name: secret-store", "property: password"} {
		// checking if the line is missing
		if !strings.Contains(string(b), want) {
			t.Errorf("ExternalSecret lacks %q:\n%s", want, b)
		}
	}
	readme := mustRead(t, filepath.Join(root, "external-secrets", "README.md"))
	// checking if the README store example lacks the region from the arn or the service
	if !strings.Contains(string(readme), "region: eu-west-1") || !strings.Contains(string(readme), "service: ParameterStore") {
		t.Errorf("README store example:\n%s", readme)
	}
	rootKustomization := mustRead(t, filepath.Join(root, "kustomization.yaml"))
	// checking if the root kustomization applies external-secrets/
	if strings.Contains(string(rootKustomization), "external-secrets") {
		t.Error("external-secrets/ must not be applied by default")
	}
	// checking if an unknown provider is accepted
	if _, err := DefaultExternalSecrets("vault"); err == nil {
		t.Error("unknown provider accepted")
	}
}

// check that a key template that gives two Secrets one remote secret fails the export
func TestExternalSecretKeysUnique(t *testing.T) {
	es := mustExternalSecrets(t, "aws-secrets-manager")
	es.KeyTemplate = "{{.Name}}"
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}}
	// adding a Secret named db in two namespaces, the template gives both one key
	for _, ns := range []string{"shop", "billing"} {
		r := resource("Secret", ns, "db", true)
		r.ManifestJson = `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db","namespace":"` + ns + `"},"data":{"password":"x"}}`
		s.Resources = append(s.Resources, r)
	}
	err := (Emitter{ExternalSecrets: es}).Emit(s, t.TempDir())
	// checking if the export didnt fail naming both Secrets
	if err == nil || !strings.Contains(err.Error(), `remote secret "db" to both Secret shop/db and Secret billing/db`) {
		t.Errorf("got %v", err)
	}
}

// check that a SecretStore is created in each namespace, and parameter store gets ssm commands in RESTORE.md
func TestExternalSecretStores(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod", Platform: "eks"}}
	// adding three Secrets in two namespaces
	for _, ns := range []string{"shop", "billing", "shop"} {
		name := "db-" + fmt.Sprint(len(s.Resources))
		r := resource("Secret", ns, name, true)
		r.ManifestJson = `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"` + name + `","namespace":"` + ns + `"},"data":{"password":"x"}}`
		s.Resources = append(s.Resources, r)
	}
	es := mustExternalSecrets(t, "aws-parameter-store")
	es.StoreKind = "SecretStore"
	dir := t.TempDir()
	if err := (Emitter{ExternalSecrets: es}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "clusters", "prod")
	readme := mustRead(t, filepath.Join(root, "external-secrets", "README.md"))
	// checking if the README doesnt list each namespace once, or lacks the namespace placeholder
	if !strings.Contains(string(readme), "in each of these namespaces\n   (a SecretStore only serves its own): billing, shop.") ||
		!strings.Contains(string(readme), "namespace: <namespace>") {
		t.Errorf("README:\n%s", readme)
	}
	restore := mustRead(t, filepath.Join(root, "platform", "aws", "RESTORE.md"))
	// checking if the aws playbook lacks the ssm command or has a Secrets Manager one
	if !strings.Contains(string(restore), "aws ssm put-parameter --region \"$REGION\" --type SecureString --name=/prod/billing/db-1") ||
		strings.Contains(string(restore), "aws secretsmanager create-secret") {
		t.Errorf("RESTORE.md remote secret commands:\n%s", restore)
	}
}

// check that Force replaces the cluster's directory, so files of resources no longer in the cluster go, and keeps everything else in the output directory
func TestForceReplacesClusterDir(t *testing.T) {
	dir := t.TempDir()
	// snap builds a snapshot of cluster c with a ConfigMap per name
	snap := func(names ...string) *snapshotv1alpha1.Snapshot {
		s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "c"}}
		// adding a ConfigMap per name
		for _, n := range names {
			s.Resources = append(s.Resources, resource("ConfigMap", "shop", n, false))
		}
		return s
	}
	if err := (Emitter{}).Emit(snap("a"), dir); err != nil {
		t.Fatal(err)
	}
	mine := filepath.Join(dir, "README.md")
	other := filepath.Join(dir, "clusters", "other", "kustomization.yaml")
	// writing a file of the user's and another cluster's directory beside the export
	for _, f := range []string{mine, other} {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// checking if exporting again without Force succeeds
	if err := (Emitter{}).Emit(snap("b"), dir); err == nil {
		t.Fatal("wrote into a non-empty directory without Force")
	}
	if err := (Emitter{Force: true}).Emit(snap("b"), dir); err != nil {
		t.Fatal(err)
	}
	// checking if the first export's file is still there
	if _, err := os.Stat(filepath.Join(dir, "clusters", "c", "namespaces", "shop", "configmap", "a.yaml")); !os.IsNotExist(err) {
		t.Error("stale a.yaml kept")
	}
	// checking the user's file, the other cluster and the new export are all there
	for _, f := range []string{mine, other, filepath.Join(dir, "clusters", "c", "namespaces", "shop", "configmap", "b.yaml")} {
		// checking if the file is missing
		if _, err := os.Stat(f); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
}

// check that an export failing partway leaves the previous export as it was and no temporary directory behind, and that one killed earlier has its temporary directory removed
func TestFailedExportKeepsPrevious(t *testing.T) {
	dir := t.TempDir()
	good := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "c"},
		Resources: []*snapshotv1alpha1.Resource{resource("ConfigMap", "shop", "a", false)}}
	if err := (Emitter{}).Emit(good, dir); err != nil {
		t.Fatal(err)
	}
	// leaving a temporary directory like a killed export would
	stale := filepath.Join(dir, "clusters", ".c-"+shortHash("c")+".tmp-123")
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "x.yaml"), []byte("left by a killed export"), 0o644); err != nil {
		t.Fatal(err)
	}
	// exporting again with a manifest that doesnt parse, so the export fails partway
	bad := resource("ConfigMap", "shop", "b", false)
	bad.ManifestJson = "{not json"
	broken := &snapshotv1alpha1.Snapshot{Cluster: good.Cluster,
		Resources: []*snapshotv1alpha1.Resource{resource("ConfigMap", "shop", "a2", false), bad}}
	// checking if the broken export succeeds
	if err := (Emitter{Force: true}).Emit(broken, dir); err == nil {
		t.Fatal("no error for an unwritable manifest")
	}
	// checking if the previous export lost its file
	if _, err := os.Stat(filepath.Join(dir, "clusters", "c", "namespaces", "shop", "configmap", "a.yaml")); err != nil {
		t.Errorf("previous export lost: %v", err)
	}
	entries := mustReadDir(t, filepath.Join(dir, "clusters"))
	// checking if clusters/ holds more than c, if so a temporary directory was left behind
	if len(entries) != 1 || entries[0].Name() != "c" {
		var names []string
		// collecting the names for the failure message
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("clusters/ holds %v, want only c", names)
	}
	// checking if the cluster directory is missing or lost its mode
	if fi, err := os.Stat(filepath.Join(dir, "clusters", "c")); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("cluster directory: %v %v", fi.Mode(), err)
	}
}

// check that ClusterDir always gives one directory right under clusters/, whatever the cluster is named
func TestClusterDirStaysInside(t *testing.T) {
	for _, name := range []string{"..", ".", "", "../x", "a/b"} {
		got := ClusterDir("/out", name)
		// checking if the result isnt exactly one directory under /out/clusters
		if rel, err := filepath.Rel("/out/clusters", got); err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || strings.Contains(rel, "/") {
			t.Errorf("%q: %s is not one directory under /out/clusters", name, got)
		}
	}
}

// check that an export with every resource redacted still gives a root kustomization.yaml kustomize accepts, and the README doesnt point at external-secrets/ without ExternalSecrets
func TestEmptyRootKustomization(t *testing.T) {
	dir := t.TempDir()
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "c"},
		Resources: []*snapshotv1alpha1.Resource{resource("Secret", "shop", "db", true)}}
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "clusters", "c", "kustomization.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	// checking if the root kustomization doesnt list an empty resources
	if !strings.Contains(string(b), "resources: []") {
		t.Errorf("root kustomization:\n%s", b)
	}
	readme := mustRead(t, filepath.Join(dir, "clusters", "c", "redacted", "README.md"))
	// checking if the redacted README points at external-secrets/, which wasnt written
	if strings.Contains(string(readme), "../external-secrets/") {
		t.Error("README points at external-secrets/ without ExternalSecrets")
	}
}

// check that the export records its source cluster, with the kube-system uid, in a file no manifest tool reads, and a missing file reads as nil without an error
func TestExportInfo(t *testing.T) {
	ks := resource("Namespace", "", "kube-system", false)
	ks.SourceUid = "uid-1"
	s := &snapshotv1alpha1.Snapshot{
		Cluster:   &snapshotv1alpha1.Cluster{Name: "prod", ProviderId: "arn:aws:eks:us-east-2:111122223333:cluster/prod"},
		Producer:  &snapshotv1alpha1.Producer{Version: "v0.1.0"},
		Resources: []*snapshotv1alpha1.Resource{ks},
	}
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	info, err := ReadExportInfo(ClusterDir(dir, "prod"))
	// checking if the info is missing or names a different cluster, uid, version or provider id
	if err != nil || info == nil || info.Cluster != "prod" || info.KubeSystemUID != "uid-1" || info.SetDriftVersion != "v0.1.0" ||
		info.ProviderID != s.Cluster.ProviderId {
		t.Errorf("%+v %v", info, err)
	}
	// checking if a directory without the file gives an info or an error
	if info, err := ReadExportInfo(t.TempDir()); info != nil || err != nil {
		t.Errorf("no file: %v %v", info, err)
	}
}

// check that a custom resource of an api the platform provides goes to the platform set, which builds with kustomize, and the generic set leaves it out
func TestPlatformSet(t *testing.T) {
	crd := &snapshotv1alpha1.Resource{ApiVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "nodeclasses.eks.amazonaws.com",
		ManifestJson: `{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"nodeclasses.eks.amazonaws.com"},` +
			`"spec":{"group":"eks.amazonaws.com","names":{"kind":"NodeClass","plural":"nodeclasses"},"scope":"Cluster"}}`,
		Provenance: &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "eks"}}
	nodeClass := &snapshotv1alpha1.Resource{ApiVersion: "eks.amazonaws.com/v1", Kind: "NodeClass", Name: "custom",
		ManifestJson: `{"apiVersion":"eks.amazonaws.com/v1","kind":"NodeClass","metadata":{"name":"custom"},"spec":{"role":"r"}}`}
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod", Platform: "eks"},
		Resources: []*snapshotv1alpha1.Resource{crd, nodeClass, resource("ConfigMap", "shop", "settings", false)}}
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	root := ClusterDir(dir, "prod")
	// checking if the NodeClass isnt in the platform set
	if _, err := os.Stat(filepath.Join(root, "platform", "aws", "eks", "cluster-scoped", "nodeclass.eks.amazonaws.com", "custom.yaml")); err != nil {
		t.Errorf("NodeClass not in the platform set: %v", err)
	}
	// build runs kustomize on path and gives back the yaml it builds
	build := func(path string) string {
		t.Helper()
		k := krusty.MakeKustomizer(krusty.MakeDefaultOptions())
		m, err := k.Run(filesys.MakeFsOnDisk(), path)
		// checking if the build failed, if so the set doesnt build with kustomize
		if err != nil {
			t.Fatalf("kustomize build %s: %v", path, err)
		}
		y, _ := m.AsYaml()
		return string(y)
	}
	generic, plat := build(root), build(filepath.Join(root, "platform", "aws", "eks"))
	// checking if the generic set has the NodeClass or lacks the ConfigMap
	if strings.Contains(generic, "kind: NodeClass") || !strings.Contains(generic, "name: settings") {
		t.Errorf("generic set:\n%s", generic)
	}
	// checking if the platform set lacks the NodeClass or the ConfigMap
	if !strings.Contains(plat, "kind: NodeClass") || !strings.Contains(plat, "name: settings") {
		t.Errorf("platform set:\n%s", plat)
	}
	md := mustRead(t, filepath.Join(root, "RESTORE.md"))
	// checking if RESTORE.md doesnt say to apply the platform set
	if !strings.Contains(string(md), "kubectl --context \"$DST\" apply --server-side -k platform/aws/eks") {
		t.Errorf("RESTORE.md does not say to apply the platform set:\n%s", md)
	}
}

// check that a network policy stays in the generic set even when the platform serves its kind, like a CiliumNetworkPolicy on AKS, so translate and verify see it
// found on AKS with Cilium 2026-12-03, where it went to the platform set and a translation away from AKS dropped it without a word
func TestPolicyOfPlatformKindStaysGeneric(t *testing.T) {
	crd := &snapshotv1alpha1.Resource{ApiVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "ciliumnetworkpolicies.cilium.io",
		ManifestJson: `{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"ciliumnetworkpolicies.cilium.io"},` +
			`"spec":{"group":"cilium.io","names":{"kind":"CiliumNetworkPolicy","plural":"ciliumnetworkpolicies"},"scope":"Namespaced"}}`,
		Provenance: &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "aks"}}
	cnp := &snapshotv1alpha1.Resource{ApiVersion: "cilium.io/v2", Kind: "CiliumNetworkPolicy", Namespace: "shop", Name: "allow-dns",
		ManifestJson: `{"apiVersion":"cilium.io/v2","kind":"CiliumNetworkPolicy","metadata":{"name":"allow-dns","namespace":"shop"},"spec":{"endpointSelector":{}}}`}
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod", Platform: "aks"}, Resources: []*snapshotv1alpha1.Resource{crd, cnp}}
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	root := ClusterDir(dir, "prod")
	// checking if the policy isnt in the generic set
	if _, err := os.Stat(filepath.Join(root, "namespaces", "shop", "ciliumnetworkpolicy.cilium.io", "allow-dns.yaml")); err != nil {
		t.Errorf("CiliumNetworkPolicy not in the generic set: %v", err)
	}
}

// check that on aws the store is written next to the platform's files, as yaml that applies
func TestAWSSecretStoreFile(t *testing.T) {
	es := mustExternalSecrets(t, "auto")
	r := resource("Secret", "shop", "db", true)
	r.ManifestJson = `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db","namespace":"shop"},"data":{"password":"x"}}`
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod", Platform: "eks", ProviderId: "arn:aws:eks:us-east-2:1:cluster/prod"},
		Resources: []*snapshotv1alpha1.Resource{r}}
	dir := t.TempDir()
	if err := (Emitter{ExternalSecrets: es}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(ClusterDir(dir, "prod"), "platform", "aws", "secret-store.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var store map[string]any
	// checking if the file doesnt parse or isnt a ClusterSecretStore
	if err := yaml.Unmarshal(b, &store); err != nil || store["kind"] != "ClusterSecretStore" {
		t.Errorf("not a store manifest: %v\n%s", err, b)
	}
	// checking if the store lacks the service or the region
	if !strings.Contains(string(b), "service: SecretsManager") || !strings.Contains(string(b), "region: us-east-2") {
		t.Errorf("store:\n%s", b)
	}
}

// check that a kind or group from the cluster or a manifest file cant make a path that leaves the export, KindDir keeps it one directory name and every write goes through an os.Root on the export's directory
func TestPathsStayInsideExport(t *testing.T) {
	for _, kind := range []string{"../../../../../../ESCAPED", "..", "a/b", `..\..\x`} {
		// checking if the directory has a separator or is only dots
		if d := KindDir("v1", kind); strings.ContainsAny(d, `/\`) || strings.Trim(d, ".") == "" {
			t.Errorf("KindDir(v1, %q) = %q, not one plain directory name", kind, d)
		}
	}
	// checking if a group of dots gives a directory with a separator
	if d := KindDir("../../x/v1", "ConfigMap"); strings.ContainsAny(d, `/\`) {
		t.Errorf("KindDir with a group of dots = %q", d)
	}

	// exporting a resource whose kind tries to leave the export
	parent := t.TempDir()
	dir := filepath.Join(parent, "out")
	r := resource("ConfigMap", "shop", "x", false)
	r.Kind = "../../../../../../ESCAPED"
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "c"}, Resources: []*snapshotv1alpha1.Resource{r}}
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	err := filepath.WalkDir(parent, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// checking if the path is outside the export, other than parent itself
		if rel, _ := filepath.Rel(dir, p); p != parent && strings.HasPrefix(rel, "..") {
			t.Errorf("written outside the export: %s", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	out, err := openOutDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer out.close()
	// checking if outDir writes a path above its directory
	if err := out.write(filepath.Join("..", "escaped.yaml"), []byte("x")); err == nil {
		t.Error("outDir wrote a path above its directory")
	}
}

// check that names as long as Kubernetes allows still fit in a file name, .yaml.redacted included, and two that share a long start get different files
func TestLongNamesFit(t *testing.T) {
	start := strings.Repeat("a", 230)
	one, two := start+strings.Repeat("b", 23), start+strings.Repeat("c", 23)
	dir := t.TempDir()
	s := &snapshotv1alpha1.Snapshot{
		Cluster: &snapshotv1alpha1.Cluster{Name: "c"},
		Resources: []*snapshotv1alpha1.Resource{
			resource("ConfigMap", "shop", one, false),
			resource("ConfigMap", "shop", two, false),
			resource("Secret", "shop", one, true),
		},
	}
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "clusters", "c")
	// checking every file name fits in 255 bytes
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && len(d.Name()) > 255 {
			t.Errorf("file name of %d bytes: %s", len(d.Name()), d.Name())
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	// checking the export builds with both ConfigMaps under their own names
	m, err := krusty.MakeKustomizer(krusty.MakeDefaultOptions()).Run(filesys.MakeFsOnDisk(), root)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(m.Resources()); got != 2 {
		t.Fatalf("built %d resources, want the 2 ConfigMaps", got)
	}
	// checking the name in each file is the full name, only the file name is cut
	for _, r := range m.Resources() {
		if r.GetName() != one && r.GetName() != two {
			t.Errorf("built %q, want one of the long names", r.GetName())
		}
	}
}

// check that an export where nothing moved writes an empty list of moved Secrets, read back as empty, and a file from an earlier version without the field reads as nil
func TestExportInfoMovedSecrets(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}}
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	root := ClusterDir(dir, "prod")
	// checking if the file says no Secrets moved
	if b := mustRead(t, filepath.Join(root, ExportInfoFile)); !strings.Contains(string(b), "movedSecrets: []") {
		t.Errorf("export info:\n%s", b)
	}
	// invoking ReadExportInfo, its defined in exportinfo.go, checking if the list reads as empty, not missing
	info, err := ReadExportInfo(root)
	if err != nil || info == nil || info.MovedSecrets == nil || len(info.MovedSecrets) != 0 {
		t.Fatalf("%+v %v", info, err)
	}
	// checking if a file from an earlier version, without the field, reads as no list
	old := t.TempDir()
	if err := os.WriteFile(filepath.Join(old, ExportInfoFile), []byte("cluster: prod\nsetdriftVersion: v0.6.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if info, err := ReadExportInfo(old); err != nil || info == nil || info.MovedSecrets != nil {
		t.Errorf("earlier version: %+v %v", info, err)
	}
}

// check that an export info file that doesnt parse is refused without its content, since yaml's message can quote a value
func TestReadExportInfoParseErrorHidesValues(t *testing.T) {
	// split so the scanners dont read it as a real token
	v := "ghp_" + "Zx9Qk2Lm" + "Wv7Rt4Np" + "Ys3Hd8Fb" + "Jc6Ue1Ga"
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ExportInfoFile), []byte("? {"+v+": x}\n: y\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// invoking ReadExportInfo, its defined in exportinfo.go
	_, err := ReadExportInfo(root)
	if err == nil || strings.Contains(err.Error(), v[4:12]) || !strings.Contains(err.Error(), "yaml doesn't parse") {
		t.Errorf("got %v, want the file named without its content", err)
	}
}

// check that a cluster whose name is as long as its directory's can be is exported, and exported again, the temporary directory's name isnt longer for it
func TestEmitLongClusterName(t *testing.T) {
	for _, length := range []int{1, 63, 100, 199, 200, 201, 239, 240, 250, 255} {
		dir := t.TempDir()
		s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: strings.Repeat("a", length)}}
		// writing it, then over it
		for _, e := range []Emitter{{}, {Force: true}} {
			if err := e.Emit(s, dir); err != nil {
				t.Fatalf("%d bytes: %v", length, err)
			}
		}
	}
}

// check that an export removes only its own cluster's stale temporary directories, not those of a cluster whose name shares its start, which could be another export's in progress
func TestEmitKeepsOtherTemps(t *testing.T) {
	long := strings.Repeat("a", maxFileName)
	for _, c := range []struct{ name, other string }{
		{"c", "c.tmp-1"},
		{"shop", "shop-1"},
		{long + "x", long + "y"},
	} {
		dir := t.TempDir()
		parent := filepath.Join(dir, "clusters")
		// leaving the other cluster's temporary directory, named as its export names it
		other := filepath.Join(parent, "."+c.other[:min(len(c.other), maxFileName)]+"-"+shortHash(c.other)+".tmp-123")
		if err := os.MkdirAll(other, 0o755); err != nil {
			t.Fatal(err)
		}
		s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: c.name}}
		if err := (Emitter{Force: true}).Emit(s, dir); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		// checking if the other cluster's directory is still there
		if _, err := os.Stat(other); err != nil {
			t.Errorf("exporting %.12s removed %.12s's temporary directory: %v", c.name, c.other, err)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests that each Argo CD and Flux object gets its app's source coordinates, and that no credentials reach them

package provenance

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// objectsFromYAML takes YAML documents separated by --- and gives back an object per document
func objectsFromYAML(t *testing.T, docs string) []*resource.Object {
	t.Helper()
	var out []*resource.Object
	// parsing each document
	for _, doc := range strings.Split(docs, "\n---\n") {
		m := map[string]any{}
		// invoking yaml.Unmarshal to read the document, a test fixture that doesnt parse fails the test
		if err := yaml.Unmarshal([]byte(doc), &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, resource.New(&unstructured.Unstructured{Object: m}))
	}
	return out
}

// sourcesOf runs the classifier over objs and gives back the provenance of the object named namespace/name
func sourcesOf(t *testing.T, objs []*resource.Object, ns, name string) *snapshotv1alpha1.Provenance {
	t.Helper()
	// invoking Process to classify every object, its defined in provenance.go
	out, _, err := LabelClassifier{}.Process(context.Background(), objs)
	if err != nil {
		t.Fatal(err)
	}
	// looking for the named object
	for _, o := range out {
		if o.GetNamespace() == ns && o.GetName() == name {
			return o.Provenance
		}
	}
	t.Fatalf("no object %s/%s", ns, name)
	return nil
}

// checkSources fails the test when got isnt want, comparing the messages
func checkSources(t *testing.T, got []*snapshotv1alpha1.SourceCoordinates, want ...*snapshotv1alpha1.SourceCoordinates) {
	t.Helper()
	// checking if the counts differ, if so the rest cant be compared
	if len(got) != len(want) {
		t.Fatalf("got %d sources %v, want %d", len(got), got, len(want))
	}
	// comparing each source in order
	for i := range want {
		if !proto.Equal(got[i], want[i]) {
			t.Errorf("source %d\n got %v\nwant %v", i, got[i], want[i])
		}
	}
}

// check that a multi-source Argo CD Application gives one source per entry, each with its own revision and renderer, the Git URL canonical and without credentials, and no Helm values
func TestArgoMultiSource(t *testing.T) {
	objs := objectsFromYAML(t, `apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: shop, namespace: argocd}
spec:
  sources:
  - repoURL: https://charts.example.com/stable?token=abc
    chart: shop
    targetRevision: 2.x
    helm:
      releaseName: shop
      valueFiles: [$values/deploy/prod/values.yaml]
      values: "password: hunter2"
      parameters: [{name: db.password, value: hunter2}]
  - repoURL: git@github.com:acme/shop.git
    targetRevision: main
    ref: values
  - repoURL: https://deploy:abc123@github.com/acme/shop.git
    path: deploy/prod
    targetRevision: main
    kustomize: {namePrefix: prod-, components: [../components/tls]}
status:
  sourceTypes: [Helm, "", Kustomize]
  sync: {revisions: [2.4.1, 4f2a9c1, 4f2a9c1]}
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: shop
  annotations: {argocd.argoproj.io/tracking-id: "shop:apps/Deployment:shop/web"}`)
	p := sourcesOf(t, objs, "shop", "web")
	checkSources(t, p.GetSources(),
		&snapshotv1alpha1.SourceCoordinates{Tool: "argocd", RepoUrl: "https://charts.example.com/stable", Chart: "shop",
			TargetRevision: "2.x", Revision: "2.4.1", Renderer: "helm",
			Options: map[string]string{"releaseName": "shop", "valueFiles": "$values/deploy/prod/values.yaml"}},
		&snapshotv1alpha1.SourceCoordinates{Tool: "argocd", RepoUrl: "https://github.com/acme/shop", TargetRevision: "main",
			Revision: "4f2a9c1", Ref: "values"},
		&snapshotv1alpha1.SourceCoordinates{Tool: "argocd", RepoUrl: "https://github.com/acme/shop", Path: "deploy/prod",
			TargetRevision: "main", Revision: "4f2a9c1", Renderer: "kustomize",
			Options: map[string]string{"namePrefix": "prod-", "components": "../components/tls"}})
	// invoking protojson.Marshal to check no credential or value reached the provenance anywhere
	b, err := protojson.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"hunter2", "abc123", "token", "deploy:"} {
		if strings.Contains(string(b), leak) {
			t.Errorf("provenance holds %q: %s", leak, b)
		}
	}
}

// check that an Application with no status yet gets its renderer from the spec when the spec says, and none otherwise, and that an app-of-apps' child Application gets its parent's coordinates
func TestArgoNoStatusAndAppOfApps(t *testing.T) {
	objs := objectsFromYAML(t, `apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: root, namespace: argocd}
spec:
  source: {repoURL: https://github.com/acme/platform, path: apps, targetRevision: HEAD, directory: {recurse: true}}
---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: web
  namespace: argocd
  annotations: {argocd.argoproj.io/tracking-id: "root:argoproj.io/Application:argocd/web"}
spec:
  source: {repoURL: https://github.com/acme/web, path: deploy, targetRevision: main}
---
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: shop
  annotations: {argocd.argoproj.io/tracking-id: "web:/Service:shop/web"}`)
	checkSources(t, sourcesOf(t, objs, "argocd", "web").GetSources(),
		&snapshotv1alpha1.SourceCoordinates{Tool: "argocd", RepoUrl: "https://github.com/acme/platform", Path: "apps",
			TargetRevision: "HEAD", Renderer: "directory", Options: map[string]string{"recurse": "true"}})
	checkSources(t, sourcesOf(t, objs, "shop", "web").GetSources(),
		&snapshotv1alpha1.SourceCoordinates{Tool: "argocd", RepoUrl: "https://github.com/acme/web", Path: "deploy", TargetRevision: "main"})
}

// check Flux's HelmRelease sources, a chart from an OCIRepository through chartRef, a chart path in a GitRepository, and a HelmChart, and that a missing source leaves only what the HelmRelease says
func TestFluxHelmReleaseSources(t *testing.T) {
	objs := objectsFromYAML(t, `apiVersion: source.toolkit.fluxcd.io/v1beta2
kind: OCIRepository
metadata: {name: podinfo, namespace: flux-system}
spec: {url: "oci://robot:abc123@registry.example.com/acme/charts/podinfo", ref: {semver: ">=6.0.0"}}
---
apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata: {name: shop, namespace: flux-system}
spec: {url: "https://github.com/acme/shop", ref: {tag: v1.2.0}}
---
apiVersion: source.toolkit.fluxcd.io/v1
kind: HelmRepository
metadata: {name: acme, namespace: flux-system}
spec: {url: "https://charts.acme.example"}
---
apiVersion: source.toolkit.fluxcd.io/v1
kind: HelmChart
metadata: {name: flux-system-cache, namespace: flux-system}
spec: {chart: cache, version: 1.x, sourceRef: {kind: HelmRepository, name: acme}}
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: podinfo, namespace: flux-system}
spec:
  releaseName: podinfo
  chartRef: {kind: OCIRepository, name: podinfo}
status:
  history: [{chartVersion: 6.7.1}]
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: shop, namespace: flux-system}
spec:
  chart:
    spec: {chart: ./charts/shop, sourceRef: {kind: GitRepository, name: shop}, valuesFiles: [values.yaml, values-prod.yaml]}
  values: {password: hunter2}
status:
  lastAppliedRevision: 0.3.0
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: cache, namespace: flux-system}
spec:
  chartRef: {kind: HelmChart, name: flux-system-cache}
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: lost, namespace: flux-system}
spec:
  chart:
    spec: {chart: lost, version: 1.0.0, sourceRef: {kind: HelmRepository, name: gone, namespace: other}}
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: podinfo
  namespace: apps
  labels: {helm.toolkit.fluxcd.io/name: podinfo, helm.toolkit.fluxcd.io/namespace: flux-system}
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: shop
  namespace: apps
  labels: {helm.toolkit.fluxcd.io/name: shop, helm.toolkit.fluxcd.io/namespace: flux-system}
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: cache
  namespace: apps
  labels: {helm.toolkit.fluxcd.io/name: cache, helm.toolkit.fluxcd.io/namespace: flux-system}
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: lost
  namespace: apps
  labels: {helm.toolkit.fluxcd.io/name: lost, helm.toolkit.fluxcd.io/namespace: flux-system}`)
	checkSources(t, sourcesOf(t, objs, "apps", "podinfo").GetSources(),
		&snapshotv1alpha1.SourceCoordinates{Tool: "flux", RepoUrl: "oci://registry.example.com/acme/charts/podinfo", TargetRevision: ">=6.0.0",
			Revision: "6.7.1", Renderer: "helm", Options: map[string]string{"sourceRef": "OCIRepository/flux-system/podinfo", "releaseName": "podinfo"}})
	checkSources(t, sourcesOf(t, objs, "apps", "shop").GetSources(),
		&snapshotv1alpha1.SourceCoordinates{Tool: "flux", RepoUrl: "https://github.com/acme/shop", Path: "./charts/shop", TargetRevision: "v1.2.0",
			Revision: "0.3.0", Renderer: "helm", Options: map[string]string{"sourceRef": "GitRepository/flux-system/shop", "valuesFiles": "values.yaml,values-prod.yaml"}})
	checkSources(t, sourcesOf(t, objs, "apps", "cache").GetSources(),
		&snapshotv1alpha1.SourceCoordinates{Tool: "flux", RepoUrl: "https://charts.acme.example", Chart: "cache", TargetRevision: "1.x",
			Renderer: "helm", Options: map[string]string{"sourceRef": "HelmChart/flux-system/flux-system-cache"}})
	checkSources(t, sourcesOf(t, objs, "apps", "lost").GetSources(),
		&snapshotv1alpha1.SourceCoordinates{Tool: "flux", Chart: "lost", TargetRevision: "1.0.0",
			Renderer: "helm", Options: map[string]string{"sourceRef": "HelmRepository/other/gone"}})
}

// check a Flux Kustomization from a Bucket, a revision from the source when the Kustomization hasnt applied one, and its options
func TestFluxKustomizationSource(t *testing.T) {
	objs := objectsFromYAML(t, `apiVersion: source.toolkit.fluxcd.io/v1
kind: Bucket
metadata: {name: manifests, namespace: infra}
spec: {endpoint: "minio.example.com", bucketName: shop}
status: {artifact: {revision: "sha256:2f1e"}}
---
apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata: {name: shop, namespace: flux-system}
spec: {path: ./prod, targetNamespace: shop, sourceRef: {kind: Bucket, name: manifests, namespace: infra}}
---
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: shop
  labels: {kustomize.toolkit.fluxcd.io/name: shop, kustomize.toolkit.fluxcd.io/namespace: flux-system}`)
	checkSources(t, sourcesOf(t, objs, "shop", "web").GetSources(),
		&snapshotv1alpha1.SourceCoordinates{Tool: "flux", RepoUrl: "minio.example.com/shop", Path: "./prod", Revision: "sha256:2f1e",
			Renderer: "kustomize", Options: map[string]string{"sourceRef": "Bucket/infra/manifests", "targetNamespace": "shop"}})
}

// check that an object whose app wasnt collected, or that no GitOps tool manages, gets no sources, and that the origin annotation is read on any object
func TestNoSourcesAndOrigin(t *testing.T) {
	objs := objectsFromYAML(t, `apiVersion: v1
kind: ConfigMap
metadata:
  name: orphan
  namespace: apps
  annotations: {argocd.argoproj.io/tracking-id: "gone:/ConfigMap:apps/orphan"}
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: manual
  namespace: apps
  annotations:
    config.kubernetes.io/origin: |
      path: base/manual.yaml
      repo: https://ci:abc123@github.com/acme/shop?ref=v1
      ref: v1
      configuredIn: kustomization.yaml
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: garbled
  namespace: apps
  annotations: {config.kubernetes.io/origin: "[not, a, map"}`)
	// checking an Argo CD object whose Application isnt in the cluster has no sources
	if s := sourcesOf(t, objs, "apps", "orphan").GetSources(); len(s) != 0 {
		t.Errorf("orphan has sources %v", s)
	}
	p := sourcesOf(t, objs, "apps", "manual")
	want := &snapshotv1alpha1.KustomizeOrigin{Path: "base/manual.yaml", Repo: "https://github.com/acme/shop", Ref: "v1"}
	// checking the origin is read, its repository without credentials or query
	if len(p.GetSources()) != 0 || !proto.Equal(p.GetOrigin(), want) {
		t.Errorf("got sources %v origin %v, want origin %v", p.GetSources(), p.GetOrigin(), want)
	}
	// checking an annotation that doesnt parse is left out
	if o := sourcesOf(t, objs, "apps", "garbled").GetOrigin(); o != nil {
		t.Errorf("garbled origin read as %v", o)
	}
	// invoking Classify to check it reads the origin too, its defined in provenance.go
	if o := (LabelClassifier{}).Classify(objs[1]).GetOrigin(); !proto.Equal(o, want) {
		t.Errorf("Classify origin %v, want %v", o, want)
	}
}

// check that the URL cleaners drop userinfo, query and fragment, a password holding a ? or # included
func TestCleanURLs(t *testing.T) {
	// going over each URL and what each cleaner gives back
	for _, tc := range []struct{ in, git, chart string }{
		{in: "https://u:p@github.com/acme/shop.git", git: "https://github.com/acme/shop", chart: "https://github.com/acme/shop.git"},
		{in: "https://u:p?x@github.com/acme/shop", git: "https://github.com/acme/shop", chart: "https://github.com/acme/shop"},
		{in: "https://u:1#2@charts.example.com/x?y=1#z", git: "https://charts.example.com/x", chart: "https://charts.example.com/x"},
		{in: "oci://robot:t@registry.example.com/acme/charts", git: "oci://registry.example.com/acme/charts", chart: "oci://registry.example.com/acme/charts"},
		{in: "registry.example.com/acme/charts", git: "https://registry.example.com/acme/charts", chart: "registry.example.com/acme/charts"},
		{in: "git@github.com:acme/shop.git", git: "https://github.com/acme/shop", chart: "github.com:acme/shop.git"},
		{in: "", git: "", chart: ""},
	} {
		// invoking gitURL and cleanURL, theyre defined in source.go
		if got := gitURL(tc.in); got != tc.git {
			t.Errorf("gitURL(%q) = %q, want %q", tc.in, got, tc.git)
		}
		if got := cleanURL(tc.in); got != tc.chart {
			t.Errorf("cleanURL(%q) = %q, want %q", tc.in, got, tc.chart)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

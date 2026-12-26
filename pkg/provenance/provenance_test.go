// tests how the classifier picks a manager from the markers, checks the managers exist, and reads a CI/CD pipeline's evidence

package provenance

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// object builds a resource object with the given kind, namespace, name, labels and annotations
func object(apiVersion, kind, ns, name string, labels, ann map[string]string) *resource.Object {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion(apiVersion)
	u.SetKind(kind)
	u.SetNamespace(ns)
	u.SetName(name)
	u.SetLabels(labels)
	u.SetAnnotations(ann)
	return resource.New(u)
}

// check that the strongest marker wins when an object carries several, Flux and Argo CD over Helm, and the labels every chart sets dont count
func TestClassifyPrecedence(t *testing.T) {
	const (
		argo  = snapshotv1alpha1.Source_SOURCE_ARGO_CD
		flux  = snapshotv1alpha1.Source_SOURCE_FLUX
		helm  = snapshotv1alpha1.Source_SOURCE_HELM
		unman = snapshotv1alpha1.Source_SOURCE_UNMANAGED
	)
	helmAnn := map[string]string{helmReleaseName: "web", helmReleaseNS: "shop"}
	// going over each mix of markers and the manager it should give
	for _, tc := range []struct {
		name        string
		classifier  LabelClassifier
		labels, ann map[string]string
		source      snapshotv1alpha1.Source
		manager     string
	}{
		{name: "no markers", source: unman},
		{name: "flux kustomization over helm",
			labels: map[string]string{fluxKustomizeName: "apps", fluxKustomizeNS: "flux-system", managedByLabel: "Helm"}, ann: helmAnn,
			source: flux, manager: "flux-system/apps"},
		{name: "flux helmrelease over helm annotations",
			labels: map[string]string{fluxHelmName: "redis", fluxHelmNS: "flux-system"}, ann: helmAnn,
			source: flux, manager: "flux-system/redis"},
		{name: "argo tracking id over helm annotations",
			ann:    map[string]string{argoTrackingID: "payments:apps/Deployment:shop/web", helmReleaseName: "web"},
			source: argo, manager: "payments"},
		{name: "argo apps in any namespace",
			ann:    map[string]string{argoTrackingID: "team-a_web:apps/Deployment:shop/web"},
			source: argo, manager: "team-a/web"},
		{name: "copied tracking id falls through",
			ann:    map[string]string{argoTrackingID: "payments:apps/Deployment:shop/other"},
			source: unman},
		{name: "helm annotations", ann: helmAnn, source: helm, manager: "shop/web"},
		{name: "helm annotation without namespace uses the object's",
			ann: map[string]string{helmReleaseName: "web"}, source: helm, manager: "shop/web"},
		{name: "a chart's labels alone are unmanaged, helm template | kubectl apply",
			labels: map[string]string{DefaultArgoInstanceLabel: "billing", managedByLabel: "Helm"}, source: unman},
		{name: "the default instance label is never read, even when named",
			classifier: LabelClassifier{ArgoInstanceLabel: DefaultArgoInstanceLabel},
			labels:     map[string]string{DefaultArgoInstanceLabel: "billing"}, source: unman},
		{name: "custom argo instance label",
			classifier: LabelClassifier{ArgoInstanceLabel: "argocd.argoproj.io/instance"},
			labels:     map[string]string{"argocd.argoproj.io/instance": "billing", DefaultArgoInstanceLabel: "chart-default"},
			source:     argo, manager: "billing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// building a Deployment with the case's markers and invoking Classify, its defined in provenance.go
			o := object("apps/v1", "Deployment", "shop", "web", tc.labels, tc.ann)
			p := tc.classifier.Classify(o)
			// checking if the source and manager are as expected
			if p.Source != tc.source || p.Manager != tc.manager {
				t.Errorf("got %s %q, want %s %q", p.Source, p.Manager, tc.source, tc.manager)
			}
			// checking if no confidence is attached to the evidence
			if p.Evidence["confidence"] != "" {
				t.Errorf("confidence %q, want none", p.Evidence["confidence"])
			}
		})
	}
}

// check that a tracking id matches only the object it names, and malformed ids match no object
func TestTrackingIDMatches(t *testing.T) {
	// going over tracking ids and the object each is compared with
	for _, tc := range []struct {
		id            string
		kind, ns, api string
		want          bool
	}{
		{"app:/ConfigMap:shop/web", "ConfigMap", "shop", "v1", true},
		{"app:/ConfigMap:other/web", "ConfigMap", "shop", "v1", false},
		{"app:apps/ConfigMap:shop/web", "ConfigMap", "shop", "v1", false},
		{"app:/Secret:shop/web", "ConfigMap", "shop", "v1", false},
		{"app:rbac.authorization.k8s.io/ClusterRole:/web", "ClusterRole", "", "rbac.authorization.k8s.io/v1", true},
		{"garbage", "ConfigMap", "shop", "v1", false},
		{"app:/ConfigMap", "ConfigMap", "shop", "v1", false},
	} {
		// invoking parseTrackingID and matches, theyre defined in provenance.go
		tid, ok := parseTrackingID(tc.id)
		got := ok && tid.matches(object(tc.api, tc.kind, tc.ns, "web", nil, nil))
		// checking if the id matches as expected
		if got != tc.want {
			t.Errorf("%q: got %v, want %v", tc.id, got, tc.want)
		}
	}
}

// check that a missing manager is reported only when its kind of manager could be seen at all
func TestManagerChecks(t *testing.T) {
	// tracked builds a ConfigMap whose tracking id names the given Argo CD app
	tracked := func(app string) *resource.Object {
		return object("v1", "ConfigMap", "shop", "web", nil, map[string]string{argoTrackingID: app + ":/ConfigMap:shop/web"})
	}
	// codes runs the objects through Process and gives back the finding codes on the first
	codes := func(objs ...*resource.Object) []string {
		out, _, err := LabelClassifier{}.Process(context.Background(), objs)
		if err != nil {
			t.Fatal(err)
		}
		var c []string
		// collecting the first object's finding codes
		for _, f := range out[0].Findings {
			c = append(c, f.Code)
		}
		return c
	}
	// checking if no Applications at all gives no finding, Argo CD may run in another cluster
	if c := codes(tracked("gone")); len(c) != 0 {
		t.Errorf("Argo CD not in this cluster: got %v, want no findings", c)
	}
	app := object("argoproj.io/v1alpha1", "Application", "argocd", "other", nil, nil)
	// checking if an Application present but not the tracked one gives MANAGER_NOT_FOUND
	if c := codes(tracked("gone"), app); len(c) != 1 || c[0] != "MANAGER_NOT_FOUND" {
		t.Errorf("Argo CD here, app missing: got %v, want MANAGER_NOT_FOUND", c)
	}
	// checking if a Helm release with no readable Secrets in its namespace gives no finding, its unknown
	helmObj := object("v1", "ConfigMap", "shop", "web", nil, map[string]string{helmReleaseName: "web"})
	if c := codes(helmObj); len(c) != 0 {
		t.Errorf("no Secrets visible: got %v, want no findings", c)
	}
}

// check that an owner in a custom resource group makes an object an operator's, and Kubernetes' own groups dont
func TestOperatorOwner(t *testing.T) {
	yes := true
	// going over owner groups and the source each should give
	for _, tc := range []struct {
		apiVersion string
		want       snapshotv1alpha1.Source
	}{
		{"cert-manager.io/v1", snapshotv1alpha1.Source_SOURCE_OPERATOR},
		{"batch/v1", snapshotv1alpha1.Source_SOURCE_UNMANAGED},
		{"v1", snapshotv1alpha1.Source_SOURCE_UNMANAGED},
		{"apiextensions.k8s.io/v1", snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	} {
		o := object("v1", "Secret", "shop", "tls", nil, nil)
		o.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: tc.apiVersion, Kind: "Owner", Name: "x", Controller: &yes}})
		// checking if the owner's group gives the expected source
		if got := (LabelClassifier{}).Classify(o); got.Source != tc.want {
			t.Errorf("owner %s: got %s, want %s", tc.apiVersion, got.Source, tc.want)
		}
	}
}

// check that a CI/CD pipeline's annotations make an object CI/CD's, its field manager alone doesnt, and GitOps markers stay stronger with the annotations kept as evidence
func TestCIPipeline(t *testing.T) {
	// the source annotations a pipeline stamps
	src := map[string]string{
		SourceRepoAnnotation:     "https://github.com/acme/shop",
		SourcePathAnnotation:     "/deploy/prod",
		SourceBranchAnnotation:   "feature/login",
		SourceTagAnnotation:      "v1.4.2",
		SourceRevisionAnnotation: "3f2c1a9",
	}
	c := LabelClassifier{}

	p := c.Classify(object("v1", "ConfigMap", "shop", "a", nil, src))
	// checking if the annotations alone make it CI/CD's, managed from the repository and path, with the rest as evidence
	if p.Source != snapshotv1alpha1.Source_SOURCE_CI_CD || p.Manager != "https://github.com/acme/shop//deploy/prod" ||
		p.Evidence[SourceRevisionAnnotation] != "3f2c1a9" || p.Evidence[SourceBranchAnnotation] != "feature/login" ||
		p.Evidence[SourceTagAnnotation] != "v1.4.2" {
		t.Errorf("annotated: %+v", p)
	}

	// checking if helm template | kubectl apply, which leaves only the chart's labels, lets the pipeline's annotations decide
	p = c.Classify(object("v1", "ConfigMap", "shop", "b", map[string]string{"app.kubernetes.io/managed-by": "Helm"}, src))
	if p.Source != snapshotv1alpha1.Source_SOURCE_CI_CD {
		t.Errorf("Helm label and annotations: %+v", p)
	}

	// checking if Argo CD's tracking id is stronger, with the annotations kept as evidence
	argo := map[string]string{"argocd.argoproj.io/tracking-id": "shop:/ConfigMap:shop/c"}
	// adding the source annotations beside the tracking id
	for k, v := range src {
		argo[k] = v
	}
	p = c.Classify(object("v1", "ConfigMap", "shop", "c", nil, argo))
	if p.Source != snapshotv1alpha1.Source_SOURCE_ARGO_CD || p.Evidence[SourceRepoAnnotation] != "https://github.com/acme/shop" {
		t.Errorf("Argo CD and annotations: %+v", p)
	}

	// checking if a pipeline's field manager alone leaves the object unmanaged, it doesnt name the repository
	o := object("v1", "ConfigMap", "shop", "d", map[string]string{"app.kubernetes.io/managed-by": "Helm"}, nil)
	o.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "github-actions", Operation: metav1.ManagedFieldsOperationApply}})
	if p = c.Classify(o); p.Source != snapshotv1alpha1.Source_SOURCE_UNMANAGED {
		t.Errorf("field manager only: %+v", p)
	}
}

// check that each way of naming a repository becomes one url without credentials, and a value naming no host is kept
func TestCanonicalRepo(t *testing.T) {
	// going over the ways of naming a repository and the url each becomes
	for in, want := range map[string]string{
		"https://github.com/foo/bar":                        "https://github.com/foo/bar",
		"http://github.com/foo/bar/":                        "https://github.com/foo/bar",
		"github.com/foo/bar":                                "https://github.com/foo/bar",
		"github/foo/bar":                                    "https://github.com/foo/bar",
		"GitHub.com/foo/bar":                                "https://github.com/foo/bar",
		"https://github.com/foo/bar.git":                    "https://github.com/foo/bar",
		"git@github.com:foo/bar.git":                        "https://github.com/foo/bar",
		"ssh://git@github.com/foo/bar":                      "https://github.com/foo/bar",
		"https://x-access-token:ghs_abc@github.com/foo/bar": "https://github.com/foo/bar",
		"https://u:ghs_abc@github.com/foo/@scope":           "https://github.com/foo/@scope",
		"https://u:ghs_abc@localhost/foo":                   "https://localhost/foo",
		"https://u:ghs_abc@github.com":                      "https://github.com",
		"gitlab/group/sub/project":                          "https://gitlab.com/group/sub/project",
		"https://git.example.com:8443/team/app":             "https://git.example.com:8443/team/app",
		"foo/bar":                                           "foo/bar",
		"internal-repo":                                     "internal-repo",
	} {
		// checking if CanonicalRepo gives the expected url
		if got := CanonicalRepo(in); got != want {
			t.Errorf("CanonicalRepo(%q) = %q, want %q", in, got, want)
		}
	}
	// checking if the manager and the evidence carry the canonical form, without the token
	p := (LabelClassifier{}).Classify(object("v1", "ConfigMap", "shop", "a", nil,
		map[string]string{SourceRepoAnnotation: "https://ci:secret@github.com/foo/bar.git"}))
	if p.Manager != "https://github.com/foo/bar" || p.Evidence[SourceRepoAnnotation] != "https://github.com/foo/bar" {
		t.Errorf("classified: %+v", p)
	}
}

// check that an object a Flux HelmRelease installed keeps the Helm release annotations as evidence, so the export can write them back, and one without them gets none
func TestFluxHelmReleaseEvidence(t *testing.T) {
	labels := map[string]string{fluxHelmName: "redis", fluxHelmNS: "flux-system"}
	o := object("v1", "ConfigMap", "apps", "redis", labels, map[string]string{helmReleaseName: "apps-redis", helmReleaseNS: "apps"})
	p := LabelClassifier{}.Classify(o)
	want := map[string]string{fluxHelmName: "redis", fluxHelmNS: "flux-system", helmReleaseName: "apps-redis", helmReleaseNS: "apps"}
	// checking if its Flux's with the HelmRelease labels and both annotations as evidence
	if p.GetSource() != snapshotv1alpha1.Source_SOURCE_FLUX || len(p.GetEvidence()) != len(want) {
		t.Fatalf("provenance = %v", p)
	}
	for k, v := range want {
		if p.GetEvidence()[k] != v {
			t.Errorf("evidence %s = %q, want %q", k, p.GetEvidence()[k], v)
		}
	}
	// checking if without the annotations only the labels are evidence
	p = LabelClassifier{}.Classify(object("v1", "ConfigMap", "apps", "plain", labels, nil))
	if len(p.GetEvidence()) != 2 || p.GetEvidence()[fluxHelmName] != "redis" || p.GetEvidence()[fluxHelmNS] != "flux-system" {
		t.Errorf("evidence = %v", p.GetEvidence())
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

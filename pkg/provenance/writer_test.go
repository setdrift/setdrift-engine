// tests that an object no marker names is told from who wrote it, SetDrift's agent from its labels and Argo CD from its field managers

package provenance

import (
	"cmp"
	"encoding/json"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// write is one managedFields entry, a manager and the subresource it wrote
type write struct{ manager, subresource string }

// byWriterCase is one case of TestByWriter, an object, who wrote it and the source and manager it should get
type byWriterCase struct {
	name string
	kind string
	// apiVersion, ns and object are the object's, v1, no namespace and acme when empty
	apiVersion, ns, object string
	labels, ann            map[string]string
	// spec is the object's spec, none when nil
	spec    map[string]any
	writes  []write
	want    snapshotv1alpha1.Source
	manager string
	// inferred is a manager told from the writer that the check below doesnt already expect
	inferred bool
}

// byWriterAgent are the labels of SetDrift's agent's own objects
var byWriterAgent = map[string]string{managedByLabel: SetDriftAgent, agentNameLabel: SetDriftAgent}

// byWriterCases are TestByWriter's cases
var byWriterCases = []byWriterCase{
	{name: "argo cd's createnamespace", kind: "Namespace", writes: []write{{"argocd-controller", ""}},
		want: snapshotv1alpha1.Source_SOURCE_ARGO_CD},
	{name: "a crd argo cd and the api server wrote", kind: "CustomResourceDefinition",
		writes: []write{{"argocd-controller", ""}, {"kube-apiserver", "status"}, {"kube-apiserver", ""}},
		want:   snapshotv1alpha1.Source_SOURCE_ARGO_CD},
	{name: "argo cd's client-side apply", kind: "Namespace",
		writes: []write{{"argocd-application-controller", ""}, {"argocd-controller", ""}}, want: snapshotv1alpha1.Source_SOURCE_ARGO_CD},
	{name: "a cluster controller doesnt count", kind: "Namespace",
		writes: []write{{"argocd-controller", ""}, {"kube-controller-manager", ""}}, want: snapshotv1alpha1.Source_SOURCE_ARGO_CD},
	{name: "a kubectl edit leaves it unmanaged", kind: "Namespace",
		writes: []write{{"argocd-controller", ""}, {"kubectl-edit", ""}}, want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "a status write by someone else still counts as argo cd's", kind: "Namespace",
		writes: []write{{"argocd-controller", ""}, {"some-controller", "status"}}, want: snapshotv1alpha1.Source_SOURCE_ARGO_CD},
	{name: "no writer at all", kind: "Namespace", want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "only the cluster wrote it", kind: "Namespace", writes: []write{{"kube-apiserver", ""}},
		want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "flux isnt inferred", kind: "Namespace", writes: []write{{"kustomize-controller", ""}},
		want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "a marker wins over the writer", kind: "Namespace", ann: map[string]string{helmReleaseName: "web", helmReleaseNS: "shop"},
		writes: []write{{"argocd-controller", ""}}, want: snapshotv1alpha1.Source_SOURCE_HELM, manager: "shop/web"},
	{name: "a pipeline's annotations win over the writer", kind: "Namespace",
		ann:    map[string]string{SourceRepoAnnotation: "https://github.com/acme/shop"},
		writes: []write{{"argocd-controller", ""}}, want: snapshotv1alpha1.Source_SOURCE_CI_CD, manager: "https://github.com/acme/shop"},
	{name: "setdrift's agent key", kind: "Secret", labels: byWriterAgent, writes: []write{{SetDriftAgent, ""}},
		want: snapshotv1alpha1.Source_SOURCE_OPERATOR, manager: SetDriftAgent},
	{name: "setdrift's agent key after a kubectl edit", kind: "Secret", labels: byWriterAgent,
		writes: []write{{SetDriftAgent, ""}, {"kubectl-edit", ""}}, want: snapshotv1alpha1.Source_SOURCE_OPERATOR, manager: SetDriftAgent},
	{name: "only the chart's name label isnt the agent's", kind: "Secret",
		labels: map[string]string{agentNameLabel: SetDriftAgent, managedByLabel: "Helm"}, writes: []write{{"kubectl-create", ""}},
		want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "a helm hook", kind: "Role", ns: "argocd",
		labels: map[string]string{helmChartLabel: "argo-cd-10.20.12", DefaultArgoInstanceLabel: "argocd"},
		ann:    map[string]string{helmHookAnnotation: "pre-install,pre-upgrade"},
		writes: []write{{"terraform-provider-helm", ""}}, want: snapshotv1alpha1.Source_SOURCE_HELM, manager: "argocd/argocd"},
	{name: "a hook annotation without a chart label isnt helm's", kind: "Role", ns: "shop",
		labels: map[string]string{DefaultArgoInstanceLabel: "web"}, ann: map[string]string{helmHookAnnotation: "pre-install"},
		writes: []write{{"kubectl-create", ""}}, want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "argo cd's default project stays unmanaged, people change it in the ui", apiVersion: "argoproj.io/v1alpha1", kind: "AppProject",
		ns: "argocd", object: "default", writes: []write{{"argocd-server", ""}}, want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "a helm hook someone changed in a ui", kind: "Role", ns: "argocd",
		labels: map[string]string{helmChartLabel: "argo-cd-10.20.12", DefaultArgoInstanceLabel: "argocd"},
		ann:    map[string]string{helmHookAnnotation: "pre-install"},
		writes: []write{{"helm", ""}, {"headlamp", ""}}, want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "argo cd's redis password", kind: "Secret", ns: "argocd", object: "argocd-redis",
		writes: []write{{"argocd", ""}}, want: snapshotv1alpha1.Source_SOURCE_ARGO_CD},
	{name: "argo cd's server on anything else stays unmanaged", kind: "ConfigMap", ns: "shop", object: "web",
		writes: []write{{"argocd-server", ""}}, want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "argo cd's first admin password after a kubectl edit", kind: "Secret", ns: "argocd", object: "argocd-initial-admin-secret",
		writes: []write{{"argocd-server", ""}, {"kubectl-edit", ""}}, want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "a runner scale set's listener", apiVersion: "actions.github.com/v1alpha1", kind: "AutoscalingListener", ns: "arc-systems",
		labels: map[string]string{arcScaleSetLabel: "acme-runners", arcScaleSetNSLabel: "arc-runners"},
		writes: []write{{"manager", ""}}, want: snapshotv1alpha1.Source_SOURCE_OPERATOR, manager: "AutoscalingRunnerSet/arc-runners/acme-runners"},
	{name: "a controller named manager without the scale set label", kind: "Role", ns: "shop",
		writes: []write{{"manager", ""}}, want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "a namespace opentofu made", kind: "Namespace", labels: map[string]string{"managed-by": "opentofu"},
		writes: []write{{"HashiCorp", ""}}, want: snapshotv1alpha1.Source_SOURCE_CI_CD, manager: "OpenTofu/Terraform"},
	{name: "terraform and kubectl leave it unmanaged", kind: "Namespace",
		writes: []write{{"HashiCorp", ""}, {"kubectl-label", ""}}, want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "terraform and argo cd leave it unmanaged", kind: "Namespace",
		writes: []write{{"HashiCorp", ""}, {"argocd-controller", ""}}, want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "a nodepool terraform applied and karpenter hashed", kind: "NodePool", apiVersion: "karpenter.sh/v1", object: "shop",
		writes: []write{{"HashiCorp", ""}, {"karpenter", ""}, {"karpenter", "status"}}, want: snapshotv1alpha1.Source_SOURCE_CI_CD, manager: "OpenTofu/Terraform"},
	{name: "an ec2nodeclass argo cd applied and karpenter finalized", kind: "EC2NodeClass", apiVersion: "karpenter.k8s.aws/v1", object: "shop",
		writes: []write{{"argocd-controller", ""}, {"karpenter", ""}}, want: snapshotv1alpha1.Source_SOURCE_ARGO_CD},
	{name: "an aksnodeclass applied by hand and hashed by aks's karpenter", kind: "AKSNodeClass", apiVersion: "karpenter.azure.com/v1beta1", object: "shop",
		writes: []write{{"kubectl-client-side-apply", ""}, {"karpenter-aks", ""}}, want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "pulumi's create", kind: "ConfigMap", ns: "shop", writes: []write{{"pulumi-kubernetes", ""}},
		want: snapshotv1alpha1.Source_SOURCE_CI_CD, manager: PulumiManager, inferred: true},
	{name: "pulumi's server-side apply after its create", kind: "ConfigMap", ns: "shop",
		writes: []write{{"pulumi-kubernetes", ""}, {"pulumi-kubernetes-28c12724", ""}}, want: snapshotv1alpha1.Source_SOURCE_CI_CD,
		manager: PulumiManager, inferred: true},
	{name: "kapp", kind: "ConfigMap", ns: "shop", writes: []write{{"kapp", ""}},
		want: snapshotv1alpha1.Source_SOURCE_CI_CD, manager: KappManager, inferred: true},
	{name: "kapp's app record", kind: "ConfigMap", ns: "shop", object: "web", labels: map[string]string{kappIsAppLabel: ""},
		writes: []write{{"kapp", ""}}, want: snapshotv1alpha1.Source_SOURCE_CI_CD, manager: "kapp/shop/web", inferred: true},
	{name: "kapp's change record", kind: "ConfigMap", ns: "shop", object: "web-change-ksmzq",
		labels: map[string]string{kappIsChangeLabel: "", kappChangeAppLabel: "web"},
		writes: []write{{"kapp", ""}}, want: snapshotv1alpha1.Source_SOURCE_CI_CD, manager: "kapp/shop/web", inferred: true},
	{name: "an app record someone edited", kind: "ConfigMap", ns: "shop", object: "web", labels: map[string]string{kappIsAppLabel: ""},
		writes: []write{{"kapp", ""}, {"kubectl-edit", ""}}, want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "kapp and kubectl leave it unmanaged", kind: "ConfigMap", ns: "shop",
		writes: []write{{"kapp", ""}, {"kubectl-edit", ""}}, want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "two deploy tools leave it unmanaged", kind: "ConfigMap", ns: "shop",
		writes: []write{{"HashiCorp", ""}, {"pulumi-kubernetes", ""}}, want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "a manager that only starts like pulumi's", kind: "ConfigMap", ns: "shop",
		writes: []write{{"pulumi-kubernetes2", ""}}, want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "a ci job's own field manager stays unmanaged", kind: "ConfigMap", ns: "shop",
		writes: []write{{"github-actions", ""}}, want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "argo cd's default project as argo cd made it", apiVersion: "argoproj.io/v1alpha1", kind: "AppProject", ns: "argocd", object: "default",
		spec: map[string]any{"sourceRepos": []any{"*"}, "destinations": []any{map[string]any{"server": "*", "namespace": "*"}},
			"clusterResourceWhitelist": []any{map[string]any{"group": "*", "kind": "*"}}},
		writes: []write{{"argocd-server", ""}}, want: snapshotv1alpha1.Source_SOURCE_ARGO_CD},
	{name: "argo cd's default project someone narrowed", apiVersion: "argoproj.io/v1alpha1", kind: "AppProject", ns: "argocd", object: "default",
		spec:   map[string]any{"sourceRepos": []any{"https://github.com/acme/shop"}, "destinations": []any{map[string]any{"server": "*", "namespace": "*"}}},
		writes: []write{{"argocd-server", ""}}, want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "another project with the default spec", apiVersion: "argoproj.io/v1alpha1", kind: "AppProject", ns: "argocd", object: "shop",
		spec: map[string]any{"sourceRepos": []any{"*"}, "destinations": []any{map[string]any{"server": "*", "namespace": "*"}},
			"clusterResourceWhitelist": []any{map[string]any{"group": "*", "kind": "*"}}},
		writes: []write{{"argocd-server", ""}}, want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "helm install --create-namespace", kind: "Namespace", object: "web", writes: []write{{"helm", ""}},
		want: snapshotv1alpha1.Source_SOURCE_HELM, inferred: true},
	{name: "a helmrelease's createnamespace", kind: "Namespace", object: "web", writes: []write{{"helm-controller", ""}},
		want: snapshotv1alpha1.Source_SOURCE_HELM, inferred: true},
	{name: "a helm namespace someone labeled", kind: "Namespace", object: "web", writes: []write{{"helm", ""}, {"kubectl-label", ""}},
		want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "only helm wrote a configmap", kind: "ConfigMap", ns: "shop", writes: []write{{"helm", ""}},
		want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "a secret cert-manager issued", kind: "Secret", ns: "shop", object: "shop-tls", ann: map[string]string{certManagerCertificate: "shop-tls"},
		writes: []write{{"cert-manager-certificates-issuing", ""}, {"cert-manager-certificates-key-manager", ""}},
		want:   snapshotv1alpha1.Source_SOURCE_OPERATOR, manager: "Certificate/shop/shop-tls", inferred: true},
	{name: "a cert-manager secret someone edited", kind: "Secret", ns: "shop", object: "shop-tls", ann: map[string]string{certManagerCertificate: "shop-tls"},
		writes: []write{{"cert-manager-certificates-issuing", ""}, {"kubectl-edit", ""}}, want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "a webhook certificate a chart's hook wrote", kind: "Secret", ns: "ingress", object: "ingress-nginx-admission",
		writes: []write{{"kube-webhook-certgen", ""}}, want: snapshotv1alpha1.Source_SOURCE_OPERATOR, manager: "kube-webhook-certgen", inferred: true},
	{name: "an operator's own configmap", kind: "ConfigMap", ns: "shop", object: "cnpg-default-monitoring",
		labels: map[string]string{managedByLabel: "cloudnative-pg"}, writes: []write{{"manager", ""}},
		want: snapshotv1alpha1.Source_SOURCE_OPERATOR, manager: "cloudnative-pg", inferred: true},
	{name: "cert-manager's webhook ca", kind: "Secret", ns: "cert-manager", object: "cert-manager-webhook-ca",
		labels: map[string]string{managedByLabel: "cert-manager-webhook"}, writes: []write{{"webhook", ""}},
		want: snapshotv1alpha1.Source_SOURCE_OPERATOR, manager: "cert-manager-webhook", inferred: true},
	{name: "an operator's configmap someone edited", kind: "ConfigMap", ns: "shop", object: "cnpg-default-monitoring",
		labels: map[string]string{managedByLabel: "cloudnative-pg"}, writes: []write{{"manager", ""}, {"kubectl-edit", ""}},
		want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "a managed-by label kubectl applied", kind: "ConfigMap", ns: "shop", labels: map[string]string{managedByLabel: "team-shop"},
		writes: []write{{"kubectl-client-side-apply", ""}}, want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
	{name: "helm's managed-by label isnt an operator's", kind: "ConfigMap", ns: "shop", labels: map[string]string{managedByLabel: "Helm"},
		writes: []write{{"manager", ""}}, want: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
}

// check that the classifier and Resolve agree on each mix of labels, markers and writers
func TestByWriter(t *testing.T) {
	// going over each object and the manager it should get
	for _, tc := range byWriterCases {
		t.Run(tc.name, func(t *testing.T) {
			// invoking checkByWriter, its defined below
			checkByWriter(t, tc)
		})
	}
}

// checkByWriter builds the object of tc and checks that Classify and Resolve give it tc's source and manager
func checkByWriter(t *testing.T, tc byWriterCase) {
	t.Helper()
	apiVersion, name := cmp.Or(tc.apiVersion, "v1"), cmp.Or(tc.object, "acme")
	o := object(apiVersion, tc.kind, tc.ns, name, tc.labels, tc.ann)
	// checking if the case has a spec, if so its set on the object
	if tc.spec != nil {
		o.Object["spec"] = tc.spec
	}
	var mf []metav1.ManagedFieldsEntry
	var fms []*snapshotv1alpha1.FieldManager
	// writing the managedFields entries, and the snapshot's field managers for Resolve
	for _, w := range tc.writes {
		mf = append(mf, metav1.ManagedFieldsEntry{Manager: w.manager, Subresource: w.subresource})
		fms = append(fms, &snapshotv1alpha1.FieldManager{Manager: w.manager, Subresource: w.subresource})
	}
	o.SetManagedFields(mf)
	// invoking Classify, its defined in provenance.go
	got := LabelClassifier{}.Classify(o)
	// checking if the classifier gave the expected source and manager
	if got.Source != tc.want || got.Manager != tc.manager {
		t.Fatalf("Classify = %s %q, want %s %q", got.Source, got.Manager, tc.want, tc.manager)
	}
	// checking if a manager told from the writer says so in its evidence, Argo CD's, a runner scale set's and Terraform's
	wantInferred := tc.want == snapshotv1alpha1.Source_SOURCE_ARGO_CD || tc.manager == TerraformManager ||
		strings.HasPrefix(tc.manager, "AutoscalingRunnerSet/") || tc.inferred
	if inferred := got.Evidence[InferredEvidence] == "writer"; inferred != wantInferred {
		t.Errorf("evidence %v, inferred %v", got.Evidence, inferred)
	}
	// checking that IsSetDriftOwn names exactly the agent's objects
	if own := IsSetDriftOwn(got); own != (tc.manager == SetDriftAgent) {
		t.Errorf("IsSetDriftOwn = %v", own)
	}
	// a snapshot from before these rules has the markers' provenance, Resolve should reach the same answer
	stored := LabelClassifier{}.pipeline(o, LabelClassifier{}.fromMarkers(o, nil))
	manifest, err := json.Marshal(o.Object)
	if err != nil {
		t.Fatal(err)
	}
	r := &snapshotv1alpha1.Resource{ApiVersion: apiVersion, Kind: tc.kind, Namespace: tc.ns, Name: name, ManifestJson: string(manifest), FieldManagers: fms, Provenance: stored}
	// invoking Resolve, its defined in writer.go
	if res := Resolve(r); res.Source != got.Source || res.Manager != got.Manager {
		t.Errorf("Resolve = %s %q, Classify %s %q", res.Source, res.Manager, got.Source, got.Manager)
	}
}

// check that Process names the kapp app of what kapp wrote from the app records it collected, in any namespace and with fully qualified record names
func TestKappApp(t *testing.T) {
	kapp := []metav1.ManagedFieldsEntry{{Manager: "kapp"}}
	// record builds a kapp app record for an app id, with the label key kapp gives it unless key is set
	record := func(ns, name, id, key string) *resource.Object {
		o := object("v1", "ConfigMap", ns, name, map[string]string{kappIsAppLabel: ""}, nil)
		o.Object["data"] = map[string]any{"spec": `{"labelKey":"` + cmp.Or(key, kappAppLabel) + `","labelValue":"` + id + `"}`}
		o.SetManagedFields(kapp)
		return o
	}
	// deployed builds an object deployed with an app id, written by the given managers
	deployed := func(name, id string, mf []metav1.ManagedFieldsEntry) *resource.Object {
		o := object("apps/v1", "Deployment", "shop", name, map[string]string{kappAppLabel: id}, nil)
		o.SetManagedFields(mf)
		return o
	}
	objs := []*resource.Object{
		record("shop", "web", "1", ""),
		record("default", "cart", "2", ""),
		record("shop", "fq.apps.k14s.io", "3", ""),
		record("shop", "other", "4", "acme.io/app"),
		deployed("web", "1", kapp),
		deployed("cart", "2", kapp),
		deployed("fq", "3", kapp),
		deployed("other", "4", kapp),
		deployed("unknown", "9", kapp),
		deployed("edited", "1", []metav1.ManagedFieldsEntry{{Manager: "kapp"}, {Manager: "kubectl-edit"}}),
		deployed("argo", "1", []metav1.ManagedFieldsEntry{{Manager: "argocd-controller"}}),
	}
	// each object by kind/namespace/name and the provenance it should get
	wants := map[string]struct {
		source  snapshotv1alpha1.Source
		manager string
	}{
		"ConfigMap/shop/web":             {snapshotv1alpha1.Source_SOURCE_CI_CD, "kapp/shop/web"},
		"ConfigMap/default/cart":         {snapshotv1alpha1.Source_SOURCE_CI_CD, "kapp/default/cart"},
		"ConfigMap/shop/fq.apps.k14s.io": {snapshotv1alpha1.Source_SOURCE_CI_CD, "kapp/shop/fq"},
		"ConfigMap/shop/other":           {snapshotv1alpha1.Source_SOURCE_CI_CD, "kapp/shop/other"},
		"Deployment/shop/web":            {snapshotv1alpha1.Source_SOURCE_CI_CD, "kapp/shop/web"},
		"Deployment/shop/cart":           {snapshotv1alpha1.Source_SOURCE_CI_CD, "kapp/default/cart"}, // the app's namespace, not the object's
		"Deployment/shop/fq":             {snapshotv1alpha1.Source_SOURCE_CI_CD, "kapp/shop/fq"},
		"Deployment/shop/other":          {snapshotv1alpha1.Source_SOURCE_CI_CD, KappManager}, // a record for another label key gives no id
		"Deployment/shop/unknown":        {snapshotv1alpha1.Source_SOURCE_CI_CD, KappManager}, // no record collected
		"Deployment/shop/edited":         {snapshotv1alpha1.Source_SOURCE_UNMANAGED, ""},
		"Deployment/shop/argo":           {snapshotv1alpha1.Source_SOURCE_ARGO_CD, ""},
	}
	// invoking Process, its defined in provenance.go
	out, _, err := LabelClassifier{}.Process(t.Context(), objs)
	if err != nil {
		t.Fatal(err)
	}
	// checking each object's provenance, and that a named app says which label it was told from
	for _, o := range out {
		key := o.GetKind() + "/" + o.GetNamespace() + "/" + o.GetName()
		w, got := wants[key], o.Provenance
		if got.GetSource() != w.source || got.GetManager() != w.manager {
			t.Errorf("%s: Process = %s %q, want %s %q", key, got.GetSource(), got.GetManager(), w.source, w.manager)
		}
		// checking if the app is named, if so the evidence has the label it came from
		if named := strings.HasPrefix(got.GetManager(), KappManager+"/"); named {
			_, byID := got.GetEvidence()[kappAppLabel]
			_, byRecord := got.GetEvidence()[kappIsAppLabel]
			if !byID && !byRecord {
				t.Errorf("%s: evidence %v names no kapp label", key, got.GetEvidence())
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

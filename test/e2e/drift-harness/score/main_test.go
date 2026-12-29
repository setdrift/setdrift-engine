package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/diff"
)

func TestScoreDiff(t *testing.T) {
	dep := Ref{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "web"}
	cm := Ref{Kind: "ConfigMap", Namespace: "shop", Name: "flags"}
	k := Key{Changes: []Entry{
		{ID: "label", Object: dep, Field: "metadata.labels.team", Actor: "kubectl-label", Expect: "finding"},
		{ID: "scale", Object: dep, Field: "spec.replicas", Expect: "finding"},
		{ID: "decoy", Object: dep, Field: "status", Expect: "none"},
		{ID: "gone", Object: cm, Field: "(removed)", Expect: "finding"},
	}}
	obj := func(r Ref, mgr string) diff.Object {
		return diff.Object{Key: diff.Key{Group: r.Group, Kind: r.Kind, Namespace: r.Namespace, Name: r.Name}, Manager: mgr}
	}
	res := diff.Result{
		Changed: []diff.Change{{A: obj(dep, "kubectl-label"), B: obj(dep, "kubectl-edit"),
			Fields: []diff.Field{{Path: "metadata.labels.team"}, {Path: "spec.template.spec.containers[0].image"}}}},
		OnlyA: []diff.Object{obj(cm, "kubectl")},
	}
	got := scoreDiff(k, res)
	if !reflect.DeepEqual(got.caught, []string{"label", "gone"}) || !reflect.DeepEqual(got.missed, []string{"scale"}) {
		t.Errorf("caught %v, missed %v", got.caught, got.missed)
	}
	if !reflect.DeepEqual(got.decoyQuiet, []string{"decoy"}) || len(got.unexplained) != 1 {
		t.Errorf("decoys quiet %v, unexplained %v, wrong actor %v", got.decoyQuiet, got.unexplained, got.actorWrong)
	}
	p, r := got.precisionRecall()
	if p != 2.0/3 || r != 2.0/3 {
		t.Errorf("precision %v recall %v, want 2/3 and 2/3", p, r)
	}
}

func TestPathUnder(t *testing.T) {
	for _, c := range []struct {
		p, want string
		ok      bool
	}{
		{"spec.template.spec.containers[0].image", "spec.template.spec.containers", true},
		{"spec.template", "spec.template.spec.containers", true},
		{"spec.replicas", "spec.replicasX", false},
		{`data["redis.conf"]`, "data.redis.conf", true},
	} {
		if got := pathUnder(c.p, c.want); got != c.ok {
			t.Errorf("pathUnder(%q, %q) = %v", c.p, c.want, got)
		}
	}
}

func TestPlanSameSeedSamePlan(t *testing.T) {
	objs := []Object{
		{Ref: Ref{Group: "apps", Kind: "Deployment", Namespace: "a", Name: "web"}, Containers: []string{"web"}, Replicas: true},
		{Ref: Ref{Kind: "ConfigMap", Namespace: "a", Name: "flags"}, Keys: []string{"beta"}},
		{Ref: Ref{Kind: "Secret", Namespace: "b", Name: "creds"}, Keys: []string{"token"}},
		{Ref: Ref{Kind: "Service", Namespace: "b", Name: "lb"}, Service: "LoadBalancer"},
	}
	k1, s1 := plan(7, objs, 3)
	k2, s2 := plan(7, objs, 3)
	if !reflect.DeepEqual(k1, k2) || s1 != s2 {
		t.Fatal("the same seed made two plans")
	}
	// three changes plus one object made by hand per namespace touched
	if n := len(k1.Changes); n < 4 || n > 5 {
		t.Errorf("%d changes, want 3 and one or two made by hand", n)
	}
	seen := map[Ref]bool{}
	for _, e := range k1.Changes[:3] {
		if seen[e.Object] {
			t.Errorf("two changes on %s", e.Object)
		}
		seen[e.Object] = true
	}
}

func TestPrepMovesIntoNamespace(t *testing.T) {
	dir := t.TempDir()
	in := "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: old\n---\napiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n  namespace: old\nspec:\n  template:\n    spec:\n      containers:\n      - name: web\n        image: nginx\n---\napiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: reader\n"
	if err := os.WriteFile(filepath.Join(dir, "all.yaml"), []byte(in), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out.yaml")
	var sb stringsBuilder
	if err := runPrep([]string{"--dir", dir, "--namespace", "sd-c-x", "--out", out}, &sb); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(out)
	if !slices.Contains(splitLines(string(b)), "  namespace: sd-c-x") || slices.Contains(splitLines(string(b)), "kind: Namespace") {
		t.Errorf("prep wrote\n%s", b)
	}
}

func TestPrepLeavesOutWhatCantApply(t *testing.T) {
	dir := t.TempDir()
	in := `apiVersion: monitoring.coreos.com/v1
kind: ServiceMonitor
metadata:
  name: shop
---
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: carts.acme.example
spec:
  group: acme.example
  names:
    kind: Cart
  versions:
  - name: v1
    served: true
  - name: v0
    served: false
---
apiVersion: acme.example/v1
kind: Cart
metadata:
  name: shop
---
apiVersion: acme.example/v0
kind: Cart
metadata:
  name: old-shop
---
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: applications.argoproj.io
spec:
  group: argoproj.io
  names:
    kind: Application
  versions:
  - name: v1alpha1
    served: true
---
apiVersion: apiregistration.k8s.io/v1
kind: APIService
metadata:
  name: v1beta1.metrics.k8s.io
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata:
  name: shop
webhooks:
- name: vshop.acme.example
  failurePolicy: Fail
  clientConfig:
    service:
      name: shop-webhook
      namespace: shop
---
apiVersion: v1
kind: Service
metadata:
  name: shop
---
apiVersion: extensions/v1beta1
kind: Ingress
metadata:
  name: shop
---
apiVersion: v1
kind: ServiceAccount
metadata:
  name: shop
  namespace: shop
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: shop
subjects:
- kind: ServiceAccount
  name: shop
  namespace: shop
- kind: ServiceAccount
  name: metrics-reader
  namespace: monitoring
---
apiVersion: v1
kind: Secret
metadata:
  name: shop-db
  annotations:
    helm.sh/hook: pre-install
    helm.sh/hook-weight: "-5"
---
apiVersion: batch/v1
kind: Job
metadata:
  name: shop-migrate
  annotations:
    helm.sh/hook: pre-install
---
apiVersion: v1
kind: Pod
metadata:
  name: shop-test
  annotations:
    helm.sh/hook: test
`
	write := func(name, s string) string {
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if err := os.WriteFile(filepath.Join(dir, "all.yaml"), []byte(in), 0o644); err != nil {
		t.Fatal(err)
	}
	served := write("served.txt", "v1 Service\nv1 ServiceAccount\nv1 Secret\nv1 Pod\nbatch/v1 Job\nnetworking.k8s.io/v1 Ingress\n"+
		"rbac.authorization.k8s.io/v1 RoleBinding\napiextensions.k8s.io/v1 CustomResourceDefinition\n"+
		"apiregistration.k8s.io/v1 APIService\nadmissionregistration.k8s.io/v1 ValidatingWebhookConfiguration\n")
	exists := write("exists.txt", "CustomResourceDefinition/applications.argoproj.io\n")
	out := filepath.Join(t.TempDir(), "out.yaml")
	crds := out + ".crds"
	var sb stringsBuilder
	if err := runPrep([]string{"--dir", dir, "--namespace", "sd-c-x", "--out", out, "--crds", crds, "--served", served, "--exists", exists}, &sb); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, l := range splitLines(string(sb.b)) {
		var objs []Object
		if json.Unmarshal([]byte(l), &objs) == nil {
			for _, o := range objs {
				kinds = append(kinds, o.Kind+"/"+o.Name)
			}
		}
	}
	want := []string{"CustomResourceDefinition/carts.acme.example", "Cart/shop", "ValidatingWebhookConfiguration/shop", "Service/shop",
		"ServiceAccount/shop", "RoleBinding/shop", "Secret/shop-db"}
	if !slices.Equal(kinds, want) {
		t.Errorf("prep kept %v, want %v", kinds, want)
	}
	b, _ := os.ReadFile(out)
	c, _ := os.ReadFile(crds)
	lines := splitLines(string(b))
	for _, l := range []string{"  failurePolicy: Ignore", "      namespace: sd-c-x", "  namespace: monitoring"} {
		if !slices.Contains(lines, l) {
			t.Errorf("prep wrote no line %q\n%s", l, b)
		}
	}
	for _, l := range []string{"  namespace: shop", "kind: CustomResourceDefinition", "    helm.sh/hook: pre-install", `    helm.sh/hook-weight: "-5"`} {
		if slices.Contains(lines, l) {
			t.Errorf("prep wrote %q\n%s", l, b)
		}
	}
	if !slices.Contains(splitLines(string(c)), "  name: carts.acme.example") {
		t.Errorf("prep wrote the CRDs\n%s", c)
	}
}

func TestLeaveOut(t *testing.T) {
	served := map[string]bool{"v1 Service": true, "apps/v1 Deployment": true, "apiextensions.k8s.io/v1 CustomResourceDefinition": true}
	exists := map[string]bool{"CustomResourceDefinition/applications.argoproj.io": true, "ClusterRole/argocd-server": true}
	obj := func(api, kind, ns, name string) Object {
		return Object{Ref: Ref{Kind: kind, Namespace: ns, Name: name}, APIVersion: api}
	}
	hooked := func(h string) map[string]any {
		return map[string]any{"metadata": map[string]any{"annotations": map[string]any{hookAnnotation: h}}}
	}
	plain := map[string]any{"metadata": map[string]any{}}
	for _, c := range []struct {
		o      Object
		m      map[string]any
		check  bool
		reason string
	}{
		{obj("v1", "Service", "sd-c-x", "web"), plain, true, ""},
		{obj("apps/v1", "Deployment", "sd-c-x", "web"), plain, true, ""},
		{obj("apps/v1beta1", "Deployment", "sd-c-x", "web"), plain, true, "doesn't serve apps/v1beta1"},
		{obj("apps/v1beta1", "Deployment", "sd-c-x", "web"), plain, false, ""},
		{obj("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", "applications.argoproj.io"), plain, true, "CRD collision"},
		{obj("rbac.authorization.k8s.io/v1", "ClusterRole", "", "argocd-server"), plain, false, "already on the cluster"},
		{obj("v1", "Service", "sd-c-x", "argocd-server"), plain, true, ""},
		{obj("apiregistration.k8s.io/v1", "APIService", "", "v1beta1.metrics.k8s.io"), plain, false, "APIService"},
		{obj("v1", "Service", "sd-c-x", "web"), hooked("pre-install"), true, ""},
		{obj("v1", "Service", "sd-c-x", "web"), hooked("test-success"), true, "Helm test"},
		{obj("batch/v1", "Job", "sd-c-x", "migrate"), hooked("pre-upgrade"), false, "hook Job"},
	} {
		got := leaveOut(c.o, c.m, served, exists, c.check)
		if (c.reason == "") != (got == "") || !strings.Contains(got, c.reason) {
			t.Errorf("leaveOut(%s %s) = %q, want %q", c.o.APIVersion, refName(c.o), got, c.reason)
		}
	}
}

func TestLeaveOutAfterCRDCollision(t *testing.T) {
	// the set ships applications.argoproj.io serving v1beta1, the cluster's own serves only v1alpha1
	served := map[string]bool{"argoproj.io/v1alpha1 Application": true, "apiextensions.k8s.io/v1 CustomResourceDefinition": true}
	exists := map[string]bool{"CustomResourceDefinition/applications.argoproj.io": true}
	crd := map[string]any{"kind": "CustomResourceDefinition", "metadata": map[string]any{"name": "applications.argoproj.io"}, "spec": map[string]any{
		"group": "argoproj.io", "names": map[string]any{"kind": "Application"},
		"versions": []any{map[string]any{"name": "v1beta1", "served": true}},
	}}
	cart := map[string]any{"kind": "CustomResourceDefinition", "metadata": map[string]any{"name": "carts.acme.example"}, "spec": map[string]any{
		"group": "acme.example", "names": map[string]any{"kind": "Cart"},
		"versions": []any{map[string]any{"name": "v1", "served": true}},
	}}
	addCRDVersions([]map[string]any{crd, cart}, served, exists)
	plain := map[string]any{"metadata": map[string]any{}}
	app := Object{Ref: Ref{Kind: "Application", Namespace: "sd-c-x", Name: "shop"}, APIVersion: "argoproj.io/v1beta1"}
	if got := leaveOut(app, plain, served, exists, true); !strings.Contains(got, "doesn't serve argoproj.io/v1beta1") {
		t.Errorf("leaveOut(v1beta1 Application) = %q, want left out as not served", got)
	}
	app.APIVersion = "argoproj.io/v1alpha1"
	if got := leaveOut(app, plain, served, exists, true); got != "" {
		t.Errorf("leaveOut(v1alpha1 Application) = %q, want kept", got)
	}
	c := Object{Ref: Ref{Kind: "Cart", Namespace: "sd-c-x", Name: "shop"}, APIVersion: "acme.example/v1"}
	if got := leaveOut(c, plain, served, exists, true); got != "" {
		t.Errorf("leaveOut(Cart) = %q, want kept, its CRD is written", got)
	}
}

func TestCRDVersions(t *testing.T) {
	m := map[string]any{"kind": "CustomResourceDefinition", "spec": map[string]any{
		"group": "acme.example", "names": map[string]any{"kind": "Cart"},
		"versions": []any{map[string]any{"name": "v1", "served": true}, map[string]any{"name": "v0", "served": false}, map[string]any{"name": "v2"}},
	}}
	if got, want := crdVersions(m), []string{"acme.example/v1 Cart", "acme.example/v2 Cart"}; !slices.Equal(got, want) {
		t.Errorf("crdVersions = %v, want %v", got, want)
	}
}

func TestSubjectsFollowOnlyTheSetsServiceAccounts(t *testing.T) {
	m := map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRoleBinding", "metadata": map[string]any{"name": "shop"},
		"subjects": []any{
			map[string]any{"kind": "ServiceAccount", "name": "shop", "namespace": "shop"},
			map[string]any{"kind": "ServiceAccount", "name": "default", "namespace": "kube-system"},
			map[string]any{"kind": "Group", "name": "shop", "namespace": "shop"},
		}}
	if _, why := prepObject(m, "sd-c-x", map[string]bool{"shop": true}); why != "" {
		t.Fatal(why)
	}
	var got []string
	for _, s := range m["subjects"].([]any) {
		got = append(got, s.(map[string]any)["namespace"].(string))
	}
	if want := []string{"sd-c-x", "kube-system", "shop"}; !slices.Equal(got, want) {
		t.Errorf("subject namespaces %v, want %v", got, want)
	}
}

func TestHoldShare(t *testing.T) {
	a := Object{Ref: Ref{Kind: "Service", Namespace: "sd-c-x", Name: "a"}}
	b := Object{Ref: Ref{Kind: "Service", Namespace: "sd-c-x", Name: "b"}}
	kept, line := holdShare([]Object{a, b}, map[Ref]bool{a.Ref: true}, 0.8)
	if len(kept) != 1 || kept[0].Ref != a.Ref {
		t.Errorf("kept %v", kept)
	}
	if !strings.HasPrefix(line, "plan: 1 of 2 objects held by before, missing: Service sd-c-x/b") || !strings.Contains(line, "WARNING: before holds 50%") {
		t.Errorf("line %q", line)
	}
	if _, line := holdShare([]Object{a, b}, map[Ref]bool{a.Ref: true, b.Ref: true}, 0.8); line != "plan: 2 of 2 objects held by before" {
		t.Errorf("line %q", line)
	}
	if _, line := holdShare(nil, map[Ref]bool{}, 0.8); !strings.Contains(line, "WARNING: prep wrote no objects") {
		t.Errorf("line %q", line)
	}
}

type stringsBuilder struct{ b []byte }

func (s *stringsBuilder) Write(p []byte) (int, error) { s.b = append(s.b, p...); return len(p), nil }

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := range len(s) {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

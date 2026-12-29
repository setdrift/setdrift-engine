package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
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
---
apiVersion: acme.example/v1
kind: Cart
metadata:
  name: shop
---
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: applications.argoproj.io
spec:
  group: argoproj.io
  names:
    kind: Application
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
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: shop
subjects:
- kind: ServiceAccount
  name: shop
  namespace: shop
`
	write := func(name, s string) string {
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	all := filepath.Join(dir, "all.yaml")
	if err := os.WriteFile(all, []byte(in), 0o644); err != nil {
		t.Fatal(err)
	}
	served := write("served.txt", "Service\nRoleBinding.rbac.authorization.k8s.io\nCustomResourceDefinition.apiextensions.k8s.io\nAPIService.apiregistration.k8s.io\nValidatingWebhookConfiguration.admissionregistration.k8s.io\n")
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
	want := []string{"CustomResourceDefinition/carts.acme.example", "Cart/shop", "ValidatingWebhookConfiguration/shop", "Service/shop", "RoleBinding/shop"}
	if !slices.Equal(kinds, want) {
		t.Errorf("prep kept %v, want %v", kinds, want)
	}
	b, _ := os.ReadFile(out)
	c, _ := os.ReadFile(crds)
	if lines := splitLines(string(b)); !slices.Contains(lines, "  failurePolicy: Ignore") || !slices.Contains(lines, "      namespace: sd-c-x") || slices.Contains(lines, "  namespace: shop") ||
		slices.Contains(lines, "kind: CustomResourceDefinition") {
		t.Errorf("prep wrote\n%s", b)
	}
	if !slices.Contains(splitLines(string(c)), "  name: carts.acme.example") {
		t.Errorf("prep wrote the CRDs\n%s", c)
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

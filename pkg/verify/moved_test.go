// tests verify against the cluster an export came from when the export moved env values into a Secret

package verify

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// ssaCluster is a Cluster for tests that merges an apply the way a server-side apply does for env vars another manager set
// a value the apply doesnt send stays, so an env var given valueFrom without an empty value keeps the live value and is rejected
type ssaCluster struct {
	// live is the one live object
	live *unstructured.Unstructured
}

// Get gives back a copy of the live object
func (c ssaCluster) Get(context.Context, schema.GroupVersionResource, string, string) (*unstructured.Unstructured, error) {
	return c.live.DeepCopy(), nil
}

// DryRunApply takes an object and merges each container's env vars into the live ones by name, rejecting an env var left with both value and valueFrom
func (c ssaCluster) DryRunApply(_ context.Context, _ schema.GroupVersionResource, obj *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	out := obj.DeepCopy()
	liveEnv := map[string]map[string]any{}
	eachContainer(podSpec(c.live.DeepCopy().Object, "apps", "Deployment"), func(_, _ string, ctr map[string]any) {
		env, _ := ctr["env"].([]any)
		for _, e := range env {
			ev, _ := e.(map[string]any)
			liveEnv[ev["name"].(string)] = ev
		}
	})
	var rejected error
	eachContainer(podSpec(out.Object, "apps", "Deployment"), func(_, _ string, ctr map[string]any) {
		env, _ := ctr["env"].([]any)
		for _, e := range env {
			ev, _ := e.(map[string]any)
			// checking if the apply leaves value out, if so the live one stays
			if _, sent := ev["value"]; !sent && liveEnv[ev["name"].(string)]["value"] != nil {
				ev["value"] = liveEnv[ev["name"].(string)]["value"]
			}
			// checking if the env var ends with both, which the API server rejects
			if v, _ := ev["value"].(string); v != "" && ev["valueFrom"] != nil {
				rejected = apierrors.NewInvalid(schema.GroupKind{Group: "apps", Kind: "Deployment"}, "web", nil)
			}
			// an empty value is left out, as the API server writes it
			if ev["value"] == "" {
				delete(ev, "value")
			}
		}
	})
	if rejected != nil {
		return nil, rejected
	}
	return out, nil
}

// check that a workload whose env value and args item the export moved into a Secret dry-runs against its source cluster, and differs only in an explained way
func TestVerifyMovedValues(t *testing.T) {
	repo := writeRepo(t, map[string]string{
		"clusters/c/kustomization.yaml": kustomization("web.yaml"),
		"clusters/c/web.yaml": `apiVersion: apps/v1
kind: Deployment
metadata: {name: web, namespace: shop}
spec:
  template:
    spec:
      containers:
      - name: web
        image: nginx
        args: ["--token", "$(SETDRIFT_ARGS_1)"]
        env:
        - {name: LOG_LEVEL, value: info}
        - name: API_TOKEN
          valueFrom: {secretKeyRef: {name: web-deployment-secrets, key: API_TOKEN}}
        - name: SETDRIFT_ARGS_1
          valueFrom: {secretKeyRef: {name: web-deployment-secrets, key: web.args.1}}
`,
	})
	live := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{"name": "web", "namespace": "shop", "generation": int64(1)},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{
			"name": "web", "image": "nginx", "args": []any{"--token", "live-arg"},
			"env": []any{
				map[string]any{"name": "LOG_LEVEL", "value": "info"},
				map[string]any{"name": "API_TOKEN", "value": "live-value"},
			},
		}}}}},
	}}
	m := meta.NewDefaultRESTMapper(nil)
	m.Add(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}, meta.RESTScopeNamespace)
	// invoking Verify on the cluster's directory, its defined in dryrun.go
	report, err := DryRunVerifier{Cluster: ssaCluster{live}, Mapper: m, MovedSecrets: []string{"shop/web-deployment-secrets"}}.Verify(context.Background(), filepath.Join(repo, "clusters", "c"))
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Diffs) != 1 {
		t.Fatalf("diffs = %+v, want one", report.Diffs)
	}
	d := report.Diffs[0]
	if d.Kind != KindChanged {
		t.Fatalf("kind = %s, paths %v, want changed", d.Kind, d.Paths)
	}
	if want := "the export reads 2 secret values from Secret web-deployment-secrets, which it made from them and wrote to redacted/ to be filled as RESTORE.md says"; d.Explanation != want {
		t.Errorf("explanation = %q, want %q", d.Explanation, want)
	}
	if report.Unexplained() != 0 {
		t.Errorf("unexplained = %d, want 0", report.Unexplained())
	}
}

// check that a workload reading a moved Secret but differing in anything else isnt explained
func TestMovedOnlyOtherChange(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "web"},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{
			"name": "web", "image": "nginx:2",
			"env": []any{map[string]any{"name": "API_TOKEN", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "web-deployment-secrets", "key": "API_TOKEN"}}}},
		}}}}},
	}}
	live := obj.DeepCopy()
	unstructured.SetNestedSlice(live.Object, []any{map[string]any{"name": "web", "image": "nginx:1",
		"env": []any{map[string]any{"name": "API_TOKEN", "value": "live-value"}}}}, "spec", "template", "spec", "containers")
	if got := movedOnly(obj, live, obj, []string{"/web-deployment-secrets"}); got != "" {
		t.Errorf("explanation = %q, want none, the image differs too", got)
	}
}

// check that a workload reading the cluster's own Secret that happens to have the moved name isnt explained when its key differs, the export didnt make that Secret
func TestMovedOnlyOwnSecret(t *testing.T) {
	ref := func(key string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "api", "namespace": "shop"},
			"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{
				"name": "api", "image": "app:1",
				"env": []any{map[string]any{"name": "DB_PASSWORD", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "api-deployment-secrets", "key": key}}}},
			}}}}},
		}}
	}
	obj, live := ref("password"), ref("db-password")
	// checking the key mismatch isnt explained when the export made no Secret, or a different one
	for _, made := range [][]string{nil, {"shop/web-deployment-secrets"}} {
		if got := movedOnly(obj, live, obj, made); got != "" {
			t.Errorf("made %v: explanation = %q, want none, the Secret is the cluster's own", made, got)
		}
	}
	// checking a whole verify run reports it as a difference nothing explains
	repo := writeRepo(t, map[string]string{
		"clusters/c/kustomization.yaml": kustomization("api.yaml"),
		"clusters/c/api.yaml": `apiVersion: apps/v1
kind: Deployment
metadata: {name: api, namespace: shop}
spec:
  template:
    spec:
      containers:
      - name: api
        image: app:1
        env:
        - name: DB_PASSWORD
          valueFrom: {secretKeyRef: {name: api-deployment-secrets, key: password}}
`,
	})
	m := meta.NewDefaultRESTMapper(nil)
	m.Add(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}, meta.RESTScopeNamespace)
	report, err := DryRunVerifier{Cluster: ssaCluster{live}, Mapper: m}.Verify(context.Background(), filepath.Join(repo, "clusters", "c"))
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Diffs) != 1 || report.Diffs[0].Explanation != "" || report.Unexplained() != 1 {
		t.Errorf("diffs = %+v, want one unexplained", report.Diffs)
	}
	// checking the run gets no hint either, the live side reads another key, which exporting again wouldnt move
	if len(report.Diffs) == 1 && report.Diffs[0].Hint != "" {
		t.Errorf("hint = %q", report.Diffs[0].Hint)
	}
	// checking the other key isnt explained even when the export made the Secret, only the key the export wrote is
	if got := movedOnly(obj, live, obj, []string{"shop/api-deployment-secrets"}); got != "" {
		t.Errorf("explanation = %q, want none, the live side reads another key", got)
	}
	// checking the live side reading exactly the key the export wrote, or holding the value itself, is explained when the export made the Secret
	for _, l := range []*unstructured.Unstructured{ref("password"), literalEnv("api", "app:1", "DB_PASSWORD", "live-password")} {
		if got := movedOnly(obj, l, obj, []string{"shop/api-deployment-secrets"}); got == "" {
			t.Errorf("no explanation for live %v", l.Object["spec"])
		}
	}
}

// literalEnv gives back the shop Deployment with one container of the name and image holding the env var's value itself, as the cluster the export came from does
func literalEnv(name, image, env, value string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": name, "namespace": "shop"},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{
			"name": name, "image": image, "env": []any{map[string]any{"name": env, "value": value}},
		}}}}},
	}}
}

// check that an export listing no Secrets it made, like one from an earlier version, gets a hint to export again when only a moved value differs, and one listing them doesnt
func TestMovedHint(t *testing.T) {
	ref := func(key string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "api", "namespace": "shop"},
			"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{
				"name": "api", "image": "app:1",
				"env": []any{map[string]any{"name": "DB_PASSWORD", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "api-deployment-secrets", "key": key}}}},
			}}}}},
		}}
	}
	obj, live := ref("password"), literalEnv("api", "app:1", "DB_PASSWORD", "live-password")
	// invoking movedHint with no list, its defined in moved.go, checking the hint names the Secret and says to export again
	if got := movedHint(obj, live, obj, nil); !strings.Contains(got, "api-deployment-secrets") || !strings.Contains(got, "export again with this version") {
		t.Errorf("hint = %q", got)
	}
	// checking an export that lists its Secrets gets no hint, the list says whether the export made it
	if got := movedHint(obj, live, obj, []string{"shop/web-deployment-secrets"}); got != "" {
		t.Errorf("listed: hint = %q", got)
	}
	// checking an export that lists no Secrets, because nothing moved, gets no hint, exporting again wouldnt record the cluster's own Secret
	if got := movedHint(obj, live, obj, []string{}); got != "" {
		t.Errorf("empty list: hint = %q", got)
	}
	// checking a difference beyond the moved values gets no hint, exporting again wouldnt explain it
	other := live.DeepCopy()
	unstructured.SetNestedField(other.Object, int64(3), "spec", "replicas")
	if got := movedHint(obj, other, obj, nil); got != "" {
		t.Errorf("other change: hint = %q", got)
	}
}

// revDeploy gives back the shop/web Deployment with one container of the env vars and args, nil args for none
func revDeploy(env, args []any) *unstructured.Unstructured {
	c := map[string]any{"name": "web", "image": "nginx", "env": env}
	// checking if there are args, if so theyre added
	if args != nil {
		c["args"] = args
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "web", "namespace": "shop"},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{c}}}},
	}}
}

// revRef gives back a valueFrom reading the key from the Secret the export makes for shop/web
func revRef(key string) map[string]any {
	return map[string]any{"secretKeyRef": map[string]any{"name": "web-deployment-secrets", "key": key}}
}

// check that a moved env var the live side doesnt have at all isnt explained
func TestMovedOnlyLiveMissing(t *testing.T) {
	obj := revDeploy([]any{map[string]any{"name": "LOG", "value": "info"}, map[string]any{"name": "API_TOKEN", "valueFrom": revRef("API_TOKEN")}}, nil)
	live := revDeploy([]any{map[string]any{"name": "LOG", "value": "info"}}, nil)
	if got := movedOnly(obj, live, obj, []string{"shop/web-deployment-secrets"}); got != "" {
		t.Errorf("explained a missing env var: %q", got)
	}
}

// check that a moved env var the live side reads from another Secret isnt explained
func TestMovedOnlyLiveOtherSecret(t *testing.T) {
	obj := revDeploy([]any{map[string]any{"name": "API_TOKEN", "valueFrom": revRef("API_TOKEN")}}, nil)
	live := revDeploy([]any{map[string]any{"name": "API_TOKEN", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "vault-token", "key": "t"}}}}, nil)
	if got := movedOnly(obj, live, obj, []string{"shop/web-deployment-secrets"}); got != "" {
		t.Errorf("explained a different Secret ref: %q", got)
	}
}

// check that a moved env var of the user's own named like SETDRIFT_TOKEN counts as a moved value, only SETDRIFT_COMMAND_N and SETDRIFT_ARGS_N are an item's
func TestMovedOnlyUserSetdriftEnv(t *testing.T) {
	obj := revDeploy([]any{map[string]any{"name": "SETDRIFT_TOKEN", "valueFrom": revRef("SETDRIFT_TOKEN")}}, nil)
	live := literalEnv("web", "nginx", "SETDRIFT_TOKEN", "live-token")
	if got := movedOnly(obj, live, obj, []string{"shop/web-deployment-secrets"}); got == "" {
		t.Error("no explanation for the moved SETDRIFT_TOKEN")
	}
	// checking the live side missing it isnt explained
	if got := movedOnly(obj, revDeploy([]any{}, nil), obj, []string{"shop/web-deployment-secrets"}); got != "" {
		t.Errorf("explained a missing env var: %q", got)
	}
}

// check that a user's own moved env var named like an item's, SETDRIFT_ARGS_0, counts as a moved value when no item points at it
func TestMovedOnlyUserItemNamedEnv(t *testing.T) {
	obj := revDeploy([]any{map[string]any{"name": "SETDRIFT_ARGS_0", "valueFrom": revRef("SETDRIFT_ARGS_0")}}, nil)
	live := literalEnv("web", "nginx", "SETDRIFT_ARGS_0", "--password=Hunter2Hunter2x")
	if got := movedOnly(obj, live, obj, []string{"shop/web-deployment-secrets"}); got == "" {
		t.Error("no explanation for the moved SETDRIFT_ARGS_0")
	}
	// checking the live side missing it isnt explained
	if got := movedOnly(obj, revDeploy([]any{}, nil), obj, []string{"shop/web-deployment-secrets"}); got != "" {
		t.Errorf("explained a missing env var: %q", got)
	}
}

// check that a moved args item the live side holds another flag in isnt explained, and one holding the secret value is
func TestMovedOnlyLiveArgChanged(t *testing.T) {
	obj := revDeploy([]any{map[string]any{"name": "SETDRIFT_ARGS_1", "valueFrom": revRef("web.args.1")}}, []any{"--token", "$(SETDRIFT_ARGS_1)"})
	live := revDeploy([]any{}, []any{"--token", "--insecure-skip-verify"})
	if got := movedOnly(obj, live, obj, []string{"shop/web-deployment-secrets"}); got != "" {
		t.Errorf("explained a changed arg: %q", got)
	}
	// checking a live side holding the token itself, or with no item there at all
	if got := movedOnly(obj, revDeploy([]any{}, []any{"--token", "live-token"}), obj, []string{"shop/web-deployment-secrets"}); got == "" {
		t.Error("no explanation for the live token")
	}
	if got := movedOnly(obj, revDeploy([]any{}, []any{"--token"}), obj, []string{"shop/web-deployment-secrets"}); got != "" {
		t.Errorf("explained a missing arg: %q", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests that nothing the chart installs keeps a node pool from scaling to zero: no PodDisruptionBudget, finalizer, preStop hook,
// do-not-disrupt mark or extra replica, a short grace period, and every pod that a new pod can pick up after marked safe to evict
// for autoscalers that skip local storage; a pod holding the ingest key on an emptyDir isn't, since the enrollment token works once

package agent

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	"sigs.k8s.io/yaml"
)

const safeToEvict = "cluster-autoscaler.kubernetes.io/safe-to-evict"

// renderScale renders the whole chart and gives back each document's kind and the Deployments by name, skipping the test without helm
func renderScale(t *testing.T, args ...string) ([]string, map[string]appsv1.Deployment) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm isn't installed")
	}
	base := []string{"template", "setdrift-agent", "../../charts/setdrift-agent", "--namespace", "setdrift", "--set", "rbac.renderedGroupsOnly=true"}
	out, err := exec.Command("helm", append(base, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, out)
	}
	var kinds []string
	deployments := map[string]appsv1.Deployment{}
	for _, doc := range bytes.Split(out, []byte("\n---")) {
		var meta struct {
			Kind     string
			Metadata struct{ Finalizers []string }
		}
		if err := yaml.Unmarshal(doc, &meta); err != nil {
			t.Fatal(err)
		}
		if len(meta.Metadata.Finalizers) > 0 {
			t.Errorf("a %s has finalizers %v", meta.Kind, meta.Metadata.Finalizers)
		}
		kinds = append(kinds, meta.Kind)
		if meta.Kind == "Deployment" {
			var d appsv1.Deployment
			if err := yaml.Unmarshal(doc, &d); err != nil {
				t.Fatal(err)
			}
			deployments[d.Name] = d
		}
	}
	return kinds, deployments
}

// splitArgs are what topology split needs to render without a cluster
func splitArgs(t *testing.T) []string {
	keys := filepath.Join(t.TempDir(), "keys.json")
	if err := os.WriteFile(keys, []byte(`{"keys":[{"kty":"RSA","kid":"acme","n":"AQAB","e":"AQAB"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{"--set", "topology=split", "--set", "networkPolicy.apiServer.cidrs={10.0.0.1/32}", "--set-file", "gatekeeper.serviceAccountKeys=" + keys}
}

var ingestArgs = []string{"--set", "destination.type=ingest", "--set", "ingest.url=https://ingest.example.com"}

func with(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// check each install shape leaves the node pool free to scale to zero, except a pod that would lose its ingest key
func TestScaleToZero(t *testing.T) {
	noPersist := []string{"--set", "buffer.persistence.enabled=false"}
	gk, agent := "setdrift-agent-gatekeeper", "setdrift-agent"
	for name, c := range map[string]struct {
		args []string
		// the safe-to-evict value each Deployment's pod should carry, "" for none
		want map[string]string
	}{
		"ingest":                     {ingestArgs, map[string]string{agent: "true"}},
		"ingest, emptyDir":           {with(noPersist, ingestArgs), map[string]string{agent: ""}},
		"split":                      {with(splitArgs(t), ingestArgs), map[string]string{agent: "true", gk: "true"}},
		"split, emptyDir":            {with(splitArgs(t), noPersist, ingestArgs), map[string]string{agent: "true", gk: ""}},
		"s3":                         {[]string{"--set", "destination.type=s3", "--set", "s3.bucket=acme-snapshots"}, map[string]string{agent: "true"}},
		"priority class":             {with([]string{"--set", "priorityClass.create=true"}, ingestArgs), map[string]string{agent: "true"}},
		"ingest, emptyDir, opted in": {with(noPersist, ingestArgs, []string{"--set", `podAnnotations.cluster-autoscaler\.kubernetes\.io/safe-to-evict=true`}), map[string]string{agent: "true"}},
	} {
		t.Run(name, func(t *testing.T) {
			kinds, deployments := renderScale(t, c.args...)
			for _, k := range kinds {
				if k == "PodDisruptionBudget" {
					t.Error("the chart renders a PodDisruptionBudget, which can hold a node pool's last node")
				}
			}
			if len(deployments) != len(c.want) {
				t.Fatalf("rendered %d Deployments, want %d", len(deployments), len(c.want))
			}
			for dn, want := range c.want {
				d, ok := deployments[dn]
				if !ok {
					t.Fatalf("no Deployment %s", dn)
				}
				pod := d.Spec.Template
				if got := pod.Annotations[safeToEvict]; got != want {
					t.Errorf("%s: %s is %q, want %q", dn, safeToEvict, got, want)
				}
				if v, ok := pod.Annotations["karpenter.sh/do-not-disrupt"]; ok {
					t.Errorf("%s: karpenter.sh/do-not-disrupt is %q", dn, v)
				}
				if d.Spec.Replicas != nil && *d.Spec.Replicas > 1 {
					t.Errorf("%s: %d replicas", dn, *d.Spec.Replicas)
				}
				if g := pod.Spec.TerminationGracePeriodSeconds; g != nil && *g > 30 {
					t.Errorf("%s: a %d second grace period holds each node drain", dn, *g)
				}
				for _, ct := range append(pod.Spec.InitContainers, pod.Spec.Containers...) {
					if ct.Lifecycle != nil && ct.Lifecycle.PreStop != nil {
						t.Errorf("%s: container %s has a preStop hook", dn, ct.Name)
					}
				}
			}
		})
	}
}

// check podAnnotations turns the mark off however false is given, a string or a bool, and keeps its own annotations
func TestScaleToZeroOverride(t *testing.T) {
	values := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(values, []byte("podAnnotations:\n  cluster-autoscaler.kubernetes.io/safe-to-evict: false\n  team: shop\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	key := `podAnnotations.cluster-autoscaler\.kubernetes\.io/safe-to-evict`
	for name, args := range map[string][]string{
		"--set-string": {"--set-string", key + "=false", "--set", "podAnnotations.team=shop"},
		"--set bool":   {"--set", key + "=false", "--set", "podAnnotations.team=shop"},
		"--set-json":   {"--set-json", `podAnnotations={"cluster-autoscaler.kubernetes.io/safe-to-evict":false,"team":"shop"}`},
		"values file":  {"-f", values},
	} {
		t.Run(name, func(t *testing.T) {
			_, deployments := renderScale(t, with(splitArgs(t), ingestArgs, args)...)
			if len(deployments) != 2 {
				t.Fatalf("rendered %d Deployments, want the collector and the gatekeeper", len(deployments))
			}
			for dn, d := range deployments {
				a := d.Spec.Template.Annotations
				if a[safeToEvict] != "false" || a["team"] != "shop" {
					t.Errorf("%s: annotations %v, want safe-to-evict false and team shop", dn, a)
				}
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

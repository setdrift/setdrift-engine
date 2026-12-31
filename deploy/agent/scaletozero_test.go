// tests that nothing the chart installs keeps a node pool from scaling to zero: no PodDisruptionBudget, finalizer, preStop hook,
// do-not-disrupt mark or extra replica, a short grace period, and every pod marked safe to evict for autoscalers that skip local storage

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

// renderAll renders the whole chart and gives back each document's kind and the Deployments, skipping the test without helm
func renderAll(t *testing.T, args ...string) ([]string, []appsv1.Deployment) {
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
	var deployments []appsv1.Deployment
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
			deployments = append(deployments, d)
		}
	}
	return kinds, deployments
}

// check each install shape leaves the node pool free to scale to zero
func TestScaleToZero(t *testing.T) {
	keys := filepath.Join(t.TempDir(), "keys.json")
	if err := os.WriteFile(keys, []byte(`{"keys":[{"kty":"RSA","kid":"acme","n":"AQAB","e":"AQAB"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ingest := []string{"--set", "destination.type=ingest", "--set", "ingest.url=https://ingest.example.com"}
	for name, args := range map[string][]string{
		"ingest":           ingest,
		"ingest, emptyDir": append([]string{"--set", "buffer.persistence.enabled=false"}, ingest...),
		"split":            append([]string{"--set", "topology=split", "--set", "networkPolicy.apiServer.cidrs={10.0.0.1/32}", "--set-file", "gatekeeper.serviceAccountKeys=" + keys}, ingest...),
		"s3":               {"--set", "destination.type=s3", "--set", "s3.bucket=acme-snapshots"},
		"priority class":   append([]string{"--set", "priorityClass.create=true"}, ingest...),
	} {
		t.Run(name, func(t *testing.T) {
			kinds, deployments := renderAll(t, args...)
			for _, k := range kinds {
				if k == "PodDisruptionBudget" {
					t.Error("the chart renders a PodDisruptionBudget, which can hold a node pool's last node")
				}
			}
			if len(deployments) == 0 {
				t.Fatal("the chart rendered no Deployment")
			}
			for _, d := range deployments {
				pod := d.Spec.Template
				if pod.Annotations[safeToEvict] != "true" {
					t.Errorf("%s: pod annotation %s is %q, want \"true\"", d.Name, safeToEvict, pod.Annotations[safeToEvict])
				}
				if v, ok := pod.Annotations["karpenter.sh/do-not-disrupt"]; ok {
					t.Errorf("%s: karpenter.sh/do-not-disrupt is %q", d.Name, v)
				}
				if d.Spec.Replicas != nil && *d.Spec.Replicas > 1 {
					t.Errorf("%s: %d replicas", d.Name, *d.Spec.Replicas)
				}
				if g := pod.Spec.TerminationGracePeriodSeconds; g != nil && *g > 30 {
					t.Errorf("%s: a %d second grace period holds each node drain", d.Name, *g)
				}
				for _, c := range append(pod.Spec.InitContainers, pod.Spec.Containers...) {
					if c.Lifecycle != nil && c.Lifecycle.PreStop != nil {
						t.Errorf("%s: container %s has a preStop hook", d.Name, c.Name)
					}
				}
			}
		})
	}
}

// check podAnnotations can turn the mark off, and keeps its own annotations
func TestScaleToZeroOverride(t *testing.T) {
	_, deployments := renderAll(t, "--set", "destination.type=s3", "--set", "s3.bucket=acme-snapshots",
		"--set-string", "podAnnotations.cluster-autoscaler\\.kubernetes\\.io/safe-to-evict=false", "--set", "podAnnotations.team=shop")
	for _, d := range deployments {
		a := d.Spec.Template.Annotations
		if a[safeToEvict] != "false" || a["team"] != "shop" {
			t.Errorf("%s: annotations %v, want safe-to-evict false and team shop", d.Name, a)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

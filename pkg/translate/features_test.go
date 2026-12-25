// tests the feature notes, the target's equivalent of the export's mesh and monitoring features said in the README

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// featureNotes translates objects and gives back the notes that start as a feature's do
func featureNotes(t *testing.T, from, to platform.Distribution, docs ...string) []string {
	t.Helper()
	var objs []*unstructured.Unstructured
	for _, d := range docs {
		objs = append(objs, u(t, d))
	}
	r, err := Translate(objs, from, to, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, n := range r.Notes {
		if strings.HasPrefix(n, "The export uses ") {
			out = append(out, n)
		}
	}
	return out
}

const podMonitoring = `apiVersion: monitoring.googleapis.com/v1
kind: PodMonitoring
metadata: {name: web, namespace: shop}
spec: {selector: {matchLabels: {app: web}}, endpoints: [{port: metrics}]}`

const serviceMonitor = `apiVersion: monitoring.coreos.com/v1
kind: ServiceMonitor
metadata: {name: web, namespace: shop}
spec: {selector: {matchLabels: {app: web}}, endpoints: [{port: metrics}]}`

const virtualNode = `apiVersion: appmesh.k8s.aws/v1beta2
kind: VirtualNode
metadata: {name: web, namespace: shop}
spec: {podSelector: {matchLabels: {app: web}}}`

const envoyFilter = `apiVersion: networking.istio.io/v1alpha3
kind: EnvoyFilter
metadata: {name: web, namespace: shop}
spec: {}`

// check that GKE's Managed Prometheus on AKS names Azure's and the monitors' gap, not the rules', and on GKE itself says nothing
func TestFeatureNoteManagedPrometheus(t *testing.T) {
	notes := featureNotes(t, platform.GKE, platform.AKS, podMonitoring)
	if len(notes) != 1 {
		t.Fatalf("notes %q, want one", notes)
	}
	n := notes[0]
	for _, want := range []string{"Google Cloud Managed Service for Prometheus (PodMonitoring)", "On AKS the equivalent is Azure Monitor managed service for Prometheus", "azmonitoring.coreos.com/v1"} {
		if !strings.Contains(n, want) {
			t.Errorf("note %q doesn't say %q", n, want)
		}
	}
	if strings.Contains(n, "rule groups") {
		t.Errorf("note %q speaks of rules the export doesn't have", n)
	}
	if notes := featureNotes(t, platform.AKS, platform.GKE, podMonitoring); len(notes) != 0 {
		t.Errorf("on GKE, its own feature got notes %q", notes)
	}
}

// check that the Prometheus Operator's monitors get a note on every cloud, since they run anywhere
func TestFeatureNoteOperatorMonitors(t *testing.T) {
	for to, says := range map[platform.Distribution]string{platform.AKS: "group, `azmonitoring.coreos.com/v1`", platform.GKE: "PodMonitorings", platform.EKS: "aws amp create-scraper"} {
		from := platform.EKS
		if to == platform.EKS {
			from = platform.AKS
		}
		notes := featureNotes(t, from, to, serviceMonitor)
		if len(notes) != 1 || !strings.Contains(notes[0], says) || !strings.Contains(notes[0], "carry over as they are") {
			t.Errorf("%s: notes %q, want one saying %q", to, notes, says)
		}
	}
}

// check that retired App Mesh is said retired on every target, its own EKS too, with what to run instead
func TestFeatureNoteRetiredAppMesh(t *testing.T) {
	for to, says := range map[platform.Distribution]string{platform.EKS: "Run Istio yourself", platform.AKS: "On AKS the equivalent is AKS's Istio", platform.GKE: "On GKE the equivalent is Cloud Service Mesh"} {
		// a translation within EKS needs a target profile, so the EKS case comes from another cloud
		from := platform.EKS
		if to == platform.EKS {
			from = platform.AKS
		}
		notes := featureNotes(t, from, to, virtualNode)
		if len(notes) != 1 || !strings.Contains(notes[0], "September 30, 2026") || !strings.Contains(notes[0], says) || !strings.Contains(notes[0], "Write their routing again") {
			t.Errorf("%s: notes %q, want one saying %q", to, notes, says)
		}
	}
}

// check that an EnvoyFilter on AKS gets the add-on's support caveat, and on EKS the note says theres no managed mesh
func TestFeatureNoteIstio(t *testing.T) {
	notes := featureNotes(t, platform.GKE, platform.AKS, envoyFilter)
	if len(notes) != 1 || !strings.Contains(notes[0], "outside its support") || strings.Contains(notes[0], "blocks ProxyConfig") {
		t.Errorf("AKS: notes %q", notes)
	}
	notes = featureNotes(t, platform.GKE, platform.EKS, envoyFilter)
	if len(notes) != 1 || !strings.Contains(notes[0], "EKS has no managed service mesh") {
		t.Errorf("EKS: notes %q", notes)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests the note on a Pod that asks Azure Workload Identity for no proxy sidecar in a way its webhook takes as yes

package translate

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// proxyDeployment gives back the web Deployment, using the orders ServiceAccount, with the Pod template annotations and labels given as YAML flow maps
func proxyDeployment(t *testing.T, ann, labels string) *unstructured.Unstructured {
	return u(t, "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web, namespace: shop}\nspec:\n  template:\n    metadata: {annotations: "+ann+", labels: "+labels+"}\n    spec: {serviceAccountName: orders, containers: [{name: web, image: acme/web}]}")
}

// proxyNote gives back the notes that name the proxy sidecar
func proxyNote(notes []string) []string {
	return slices.DeleteFunc(slices.Clone(notes), func(n string) bool { return !strings.Contains(n, "proxy sidecar") })
}

const (
	// useLabel is the Pod labels with the label Azure Workload Identity's webhook selects on
	useLabel = `{app: web, azure.workload.identity/use: "true"}`
	// noUseLabel is the Pod labels without it
	noUseLabel = `{app: web}`
)

// proxyAnn gives back the Pod annotations with inject-proxy-sidecar set to v
func proxyAnn(v string) string {
	return `{azure.workload.identity/inject-proxy-sidecar: ` + v + `}`
}

// TestProxySidecarNote checks a value that reads as off gets a note saying the proxy is on and to delete the key, on an AKS target only, and only when the output Pod has the use label
func TestProxySidecarNote(t *testing.T) {
	for name, c := range map[string]struct {
		ann, labels, prof string
		from, to          platform.Distribution
		want              bool
	}{
		"false to AKS":             {proxyAnn(`"false"`), useLabel, "", platform.EKS, platform.AKS, true},
		"no to AKS":                {proxyAnn(`"no"`), useLabel, "", platform.GKE, platform.AKS, true},
		"true to AKS":              {proxyAnn(`"true"`), useLabel, "", platform.EKS, platform.AKS, false},
		"on to AKS":                {proxyAnn(`"on"`), useLabel, "", platform.EKS, platform.AKS, false},
		"no key":                   {`{app.kubernetes.io/part-of: shop}`, useLabel, "", platform.EKS, platform.AKS, false},
		"no use label":             {proxyAnn(`"false"`), noUseLabel, "", platform.GKE, platform.AKS, false},
		"use label translate adds": {proxyAnn(`"false"`), noUseLabel, "target:\n  platform: aks\nmap:\n  identities:\n    shop/orders: 11111111-2222-3333-4444-555555555555\n", platform.GKE, platform.AKS, true},
		"false to EKS":             {proxyAnn(`"false"`), useLabel, "", platform.AKS, platform.EKS, false},
	} {
		objs := []*unstructured.Unstructured{
			u(t, "apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: orders, namespace: shop, annotations: {iam.gke.io/gcp-service-account: orders@example-project.iam.gserviceaccount.com}}"),
			proxyDeployment(t, c.ann, c.labels),
		}
		src := Source{}
		// checking if the case has a target profile, if so it maps the identity, so translate adds the use label
		if c.prof != "" {
			src.Profile = profile(t, c.prof)
		}
		r, err := Translate(objs, c.from, c.to, load(t), nil, src)
		if err != nil {
			t.Fatal(err)
		}
		got := proxyNote(r.Notes)
		// checking if the note is there only when it should be
		if (len(got) == 1) != c.want || len(got) > 1 {
			t.Errorf("%s: notes %q", name, r.Notes)
			continue
		}
		// checking if the note names the Deployment, says any value turns the proxy on, and says to delete the key
		if c.want && (!strings.HasPrefix(got[0], "Deployment shop/web: ") || !strings.Contains(got[0], "checks only that the key is there, so any value turns on the proxy sidecar.") || !strings.Contains(got[0], "Delete the key to keep the proxy off.")) {
			t.Errorf("%s: note %q", name, got[0])
		}
	}
}

// TestProxySidecarNoteLeftOut checks a StatefulSet the translation leaves out gets no note, no Pod of it is created
func TestProxySidecarNoteLeftOut(t *testing.T) {
	sts := "apiVersion: apps/v1\nkind: StatefulSet\nmetadata: {name: db, namespace: shop}\nspec:\n  serviceName: db\n  volumeClaimTemplates:\n  - metadata: {name: data}\n    spec: {storageClassName: fast-local, accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}}\n" +
		"  template:\n    metadata: {annotations: " + proxyAnn(`"false"`) + ", labels: " + useLabel + "}\n    spec: {containers: [{name: db, image: postgres:16}]}"
	r := translateObjs(t, platform.EKS, platform.AKS, nil, Source{}, sts)
	// checking if the StatefulSet is noted while its kept, so the leave-out below is what takes the note away
	if len(proxyNote(r.Notes)) != 1 {
		t.Fatalf("kept: notes %q", r.Notes)
	}
	d := decisionFor(r, "claim-class/fast-local")
	if d == nil {
		t.Fatalf("decisions %+v", r.Decisions)
	}
	d.Choose = LeaveOut
	r = translateObjs(t, platform.EKS, platform.AKS, []Decision{*d}, Source{}, sts)
	// checking if the StatefulSet is left out and has no note
	if p := patchFor(r, "StatefulSet", "db"); p == nil || !p.Delete {
		t.Fatalf("StatefulSet: %+v", p)
	}
	if got := proxyNote(r.Notes); len(got) != 0 {
		t.Errorf("left out: notes %q", got)
	}
}

// TestProxySidecarHostNetwork checks a Pod on the node's network with the key, any value, gets a note that the webhook refuses to create it, and no proxy-on note, on an AKS target only, and only with the use label
func TestProxySidecarHostNetwork(t *testing.T) {
	for name, c := range map[string]struct {
		ann, labels, hostNet string
		to                   platform.Distribution
		want                 bool
	}{
		"true on host network":  {proxyAnn(`"true"`), useLabel, "true", platform.AKS, true},
		"false on host network": {proxyAnn(`"false"`), useLabel, "true", platform.AKS, true},
		"hostNetwork false":     {proxyAnn(`"true"`), useLabel, "false", platform.AKS, false},
		"no key":                {`{app.kubernetes.io/part-of: shop}`, useLabel, "true", platform.AKS, false},
		"no use label":          {proxyAnn(`"true"`), noUseLabel, "true", platform.AKS, false},
		"host network to EKS":   {proxyAnn(`"true"`), useLabel, "true", platform.EKS, false},
	} {
		dep := "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web, namespace: shop}\nspec:\n  template:\n    metadata: {annotations: " + c.ann + ", labels: " + c.labels + "}\n" +
			"    spec: {hostNetwork: " + c.hostNet + ", serviceAccountName: orders, containers: [{name: web, image: acme/web}]}"
		from := platform.GKE
		// checking if the target is EKS, if so the source is AKS
		if c.to == platform.EKS {
			from = platform.AKS
		}
		r := translateObjs(t, from, c.to, nil, Source{}, dep)
		var got []string
		// collecting the notes that say the webhook refuses the Pod
		for _, n := range r.Notes {
			if strings.Contains(n, "refuses to create it") {
				got = append(got, n)
			}
		}
		// checking if the note is there only when it should be
		if (len(got) == 1) != c.want || len(got) > 1 {
			t.Errorf("%s: notes %q", name, r.Notes)
			continue
		}
		// checking if the note names the Deployment and says what to change, and the proxy-on note is left out
		if c.want && (!strings.HasPrefix(got[0], "Deployment shop/web: the Pod has hostNetwork set to true") || !strings.Contains(got[0], "Delete the key, or set hostNetwork to false.") || len(proxyNote(r.Notes)) != 1) {
			t.Errorf("%s: notes %q", name, r.Notes)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

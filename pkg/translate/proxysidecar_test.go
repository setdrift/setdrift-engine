// tests the note on a Pod that asks Azure Workload Identity for no proxy sidecar in a way its webhook takes as yes

package translate

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// proxyDeployment gives back the web Deployment with the inject-proxy-sidecar annotation set to v on its Pod template
func proxyDeployment(t *testing.T, v string) *unstructured.Unstructured {
	return u(t, `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: shop
spec:
  template:
    metadata:
      annotations:
        azure.workload.identity/inject-proxy-sidecar: `+v+`
      labels:
        app: web
        azure.workload.identity/use: "true"
    spec:
      containers: [{name: web, image: acme/web}]`)
}

// proxyNote gives back the notes that name the proxy sidecar
func proxyNote(notes []string) []string {
	return slices.DeleteFunc(slices.Clone(notes), func(n string) bool { return !strings.Contains(n, "proxy sidecar") })
}

// TestProxySidecarNote checks a value that reads as off gets a note saying the proxy is on and to delete the key, on an AKS target only
func TestProxySidecarNote(t *testing.T) {
	for _, c := range []struct {
		value    string
		from, to platform.Distribution
		want     bool
	}{
		{`"false"`, platform.EKS, platform.AKS, true},
		{`"no"`, platform.GKE, platform.AKS, true},
		{`"true"`, platform.EKS, platform.AKS, false},
		{`"false"`, platform.AKS, platform.EKS, false},
	} {
		r, err := Translate([]*unstructured.Unstructured{proxyDeployment(t, c.value)}, c.from, c.to, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		got := proxyNote(r.Notes)
		// checking if the note is there only when it should be
		if (len(got) == 1) != c.want || len(got) > 1 {
			t.Errorf("%s %s to %s: notes %q", c.value, c.from, c.to, r.Notes)
			continue
		}
		// checking if the note names the Deployment, says any value turns the proxy on, and says to delete the key
		if c.want && (!strings.HasPrefix(got[0], "Deployment shop/web: ") || !strings.Contains(got[0], `"false" included, turns on the proxy sidecar`) || !strings.Contains(got[0], "delete the key to keep the Pod plain")) {
			t.Errorf("%s: note %q", c.value, got[0])
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

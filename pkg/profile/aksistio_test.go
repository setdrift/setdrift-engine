// tests that the profile tells AKS's Istio add-on apart from Istio run yourself, by where istiod runs, its revision and the namespaces labeled with it

package profile

import (
	"slices"
	"testing"
)

// meshComponents builds a profile from the objects and gives back its service mesh components as name version <- workload
func meshComponents(t *testing.T, docs ...string) []string {
	t.Helper()
	var out []string
	for _, c := range Build(objects(t, docs...)).Components {
		if c.Role == "service-mesh" {
			out = append(out, c.Name+" "+c.Version+" <- "+c.Workload)
		}
	}
	return out
}

const addonIstiod = `
apiVersion: apps/v1
kind: Deployment
metadata: {name: istiod-asm-1-24, namespace: aks-istio-system, labels: {app: istiod, istio.io/rev: asm-1-24}}
spec:
  template:
    spec:
      containers: [{name: discovery, image: mcr.microsoft.com/oss/istio/pilot:1.24.3-distroless}]
`

const ownIstiod = `
apiVersion: apps/v1
kind: Deployment
metadata: {name: istiod, namespace: istio-system, labels: {app: istiod}}
spec:
  template:
    spec:
      containers: [{name: discovery, image: docker.io/istio/pilot:1.24.3}]
`

// check that istiod in aks-istio-system with an asm revision is the add-on, and istiod in istio-system is Istio
func TestBuildAKSIstioAddon(t *testing.T) {
	if got, want := meshComponents(t, addonIstiod), []string{"aks-istio-addon 1.24.3-distroless <- apps/Deployment aks-istio-system/istiod-asm-1-24"}; !slices.Equal(got, want) {
		t.Errorf("add-on: %v, want %v", got, want)
	}
	if got, want := meshComponents(t, ownIstiod), []string{"istio 1.24.3 <- apps/Deployment istio-system/istiod"}; !slices.Equal(got, want) {
		t.Errorf("own Istio: %v, want %v", got, want)
	}
}

// check that a revision in the Deployment's name alone is enough, and that the application routing add-on's unrevisioned istiod in aks-istio-system stays Istio
func TestBuildAKSIstioRevisionSources(t *testing.T) {
	byName := `
apiVersion: apps/v1
kind: Deployment
metadata: {name: istiod-asm-1-25, namespace: aks-istio-system}
spec:
  template:
    spec:
      containers: [{name: discovery, image: mcr.microsoft.com/oss/istio/pilot:1.25.1-distroless}]
`
	if got := meshComponents(t, byName); len(got) != 1 || got[0] != "aks-istio-addon 1.25.1-distroless <- apps/Deployment aks-istio-system/istiod-asm-1-25" {
		t.Errorf("by name: %v", got)
	}
	appRouting := `
apiVersion: apps/v1
kind: Deployment
metadata: {name: istiod, namespace: aks-istio-system}
spec:
  template:
    spec:
      containers: [{name: discovery, image: mcr.microsoft.com/oss/istio/pilot:1.26.2-distroless}]
`
	if got := meshComponents(t, appRouting); len(got) != 1 || got[0] != "istio 1.26.2-distroless <- apps/Deployment aks-istio-system/istiod" {
		t.Errorf("application routing: %v", got)
	}
}

// check that a namespace labeled with an add-on revision lists the add-on, takes istiod's version when its found later, and other revisions list nothing
func TestBuildAKSIstioNamespaceLabel(t *testing.T) {
	shop := `
apiVersion: v1
kind: Namespace
metadata: {name: shop, labels: {istio.io/rev: asm-1-24}}
`
	if got, want := meshComponents(t, shop), []string{"aks-istio-addon  <- Namespace shop"}; !slices.Equal(got, want) {
		t.Errorf("namespace only: %v, want %v", got, want)
	}
	if got, want := meshComponents(t, shop, addonIstiod), []string{"aks-istio-addon 1.24.3-distroless <- Namespace shop"}; !slices.Equal(got, want) {
		t.Errorf("namespace and istiod: %v, want %v", got, want)
	}
	// Cloud Service Mesh's managed revision, an older Anthos Service Mesh revision, a revision tag and the default injection label
	for _, labels := range []string{"{istio.io/rev: asm-managed}", "{istio.io/rev: asm-1157-3}", "{istio.io/rev: prod-stable}", "{istio-injection: enabled}"} {
		ns := "apiVersion: v1\nkind: Namespace\nmetadata: {name: shop, labels: " + labels + "}\n"
		if got := meshComponents(t, ns); len(got) != 0 {
			t.Errorf("%s: %v, want none", labels, got)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

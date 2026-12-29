// tests that the profile tells AKS's Istio add-on apart from Istio run yourself, by where istiod runs, its revision and the namespaces labeled with it

package profile

import (
	"slices"
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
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

// check that a revision in the Deployment's name alone is enough, and that the application routing add-on's unrevisioned istiod in aks-istio-system is no mesh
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
	if got := meshComponents(t, appRouting); len(got) != 0 {
		t.Errorf("application routing: %v, want no mesh", got)
	}
}

// check that a namespace labeled with an add-on revision lists the add-on, named by istiod with its version when its collected, and other revisions list nothing
func TestBuildAKSIstioNamespaceLabel(t *testing.T) {
	shop := `
apiVersion: v1
kind: Namespace
metadata: {name: shop, labels: {istio.io/rev: asm-1-24}}
`
	if got, want := meshComponents(t, shop), []string{"aks-istio-addon  <- Namespace shop"}; !slices.Equal(got, want) {
		t.Errorf("namespace only: %v, want %v", got, want)
	}
	if got, want := meshComponents(t, shop, addonIstiod), []string{"aks-istio-addon 1.24.3-distroless <- apps/Deployment aks-istio-system/istiod-asm-1-24"}; !slices.Equal(got, want) {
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

// routingIstiod is the istiod the application routing add-on's Gateway API implementation runs, as Microsoft Learn shows it, the Deployment istiod in aks-istio-system
const routingIstiod = `
apiVersion: apps/v1
kind: Deployment
metadata: {name: istiod, namespace: aks-istio-system, labels: {app: istiod, istio.io/rev: default}}
spec:
  template:
    spec:
      containers: [{name: discovery, image: mcr.microsoft.com/oss/istio/pilot:1.28.2-distroless}]
`

// componentsOf builds a profile from the objects and gives back every component as role name version <- workload
func componentsOf(t *testing.T, docs ...string) []string {
	t.Helper()
	var out []string
	for _, c := range Build(objects(t, docs...)).Components {
		out = append(out, c.Role+" "+c.Name+" "+c.Version+" <- "+c.Workload)
	}
	return out
}

// check that the application routing add-on's istiod lists aks-app-routing as an ingress with istiod's version, its GatewayClass alone lists it too, and neither lists Istio
func TestBuildAKSAppRoutingIstiod(t *testing.T) {
	if got, want := componentsOf(t, routingIstiod), []string{"ingress aks-app-routing 1.28.2-distroless <- apps/Deployment aks-istio-system/istiod"}; !slices.Equal(got, want) {
		t.Errorf("istiod: %v, want %v", got, want)
	}
	class := `
apiVersion: gateway.networking.k8s.io/v1
kind: GatewayClass
metadata: {name: approuting-istio}
spec: {controllerName: istio.io/gateway-controller}
`
	if got, want := componentsOf(t, class), []string{"ingress aks-app-routing  <- gateway.networking.k8s.io/GatewayClass approuting-istio"}; !slices.Equal(got, want) {
		t.Errorf("GatewayClass: %v, want %v", got, want)
	}
	// the Istio add-on's own class is istio, which lists nothing
	if got := componentsOf(t, strings.Replace(class, "approuting-istio", "istio", 1)); len(got) != 0 {
		t.Errorf("istio GatewayClass: %v, want none", got)
	}
}

// check that a namespace still labeled with an add-on revision lists no mesh beside the application routing add-on's istiod, AKS never runs both, and does beside the add-on's own istiod
func TestBuildAKSAppRoutingLeftoverLabel(t *testing.T) {
	shop := "apiVersion: v1\nkind: Namespace\nmetadata: {name: shop, labels: {istio.io/rev: asm-1-24}}\n"
	if got := meshComponents(t, shop, routingIstiod); len(got) != 0 {
		t.Errorf("leftover label: %v, want no mesh", got)
	}
	if got := meshComponents(t, shop, routingIstiod, addonIstiod); len(got) != 1 || !strings.HasPrefix(got[0], "aks-istio-addon 1.24.3-distroless") {
		t.Errorf("both istiods: %v", got)
	}
}

// check that a namespace labeled with a revision tag lists the add-on once the tag's webhook points at an add-on revision, and not without the webhook or for another revision
func TestBuildAKSIstioRevisionTag(t *testing.T) {
	shop := "apiVersion: v1\nkind: Namespace\nmetadata: {name: shop, labels: {istio.io/rev: prod-stable}}\n"
	webhook := func(rev string) string {
		return "apiVersion: admissionregistration.k8s.io/v1\nkind: MutatingWebhookConfiguration\n" +
			"metadata: {name: istio-revision-tag-prod-stable-aks-istio-system, labels: {istio.io/tag: prod-stable, istio.io/rev: " + rev + "}}\n"
	}
	if got, want := meshComponents(t, shop, webhook("asm-1-24")), []string{"aks-istio-addon  <- Namespace shop"}; !slices.Equal(got, want) {
		t.Errorf("tag: %v, want %v", got, want)
	}
	p := Build(objects(t, shop, webhook("asm-1-24")))
	var tagged bool
	for _, e := range p.Evidence {
		tagged = tagged || e.Value == "istio revision tag prod-stable (asm-1-24)"
	}
	if !tagged {
		t.Errorf("evidence %v doesn't name the tag", p.Evidence)
	}
	if got := meshComponents(t, shop); len(got) != 0 {
		t.Errorf("tag without its webhook: %v, want none", got)
	}
	if got := meshComponents(t, shop, webhook("1-24-3")); len(got) != 0 {
		t.Errorf("tag of another revision: %v, want none", got)
	}
	if got := meshComponents(t, shop, webhook("asm-1-24"), routingIstiod); len(got) != 0 {
		t.Errorf("tag beside the application routing istiod: %v, want none", got)
	}
}

// check that istiod run yourself outside aks-istio-system stays Istio, named for an add-on revision or labeled with one, on a current profile and named the same way by AsCurrent
func TestBuildOwnIstiodAddonRevision(t *testing.T) {
	for _, meta := range []string{"{name: istiod-asm-1-24, namespace: istio-system}", "{name: istiod, namespace: istio-system, labels: {istio.io/rev: asm-1-24}}"} {
		doc := "apiVersion: apps/v1\nkind: Deployment\nmetadata: " + meta + "\nspec:\n  template:\n    spec:\n      containers: [{name: discovery, image: docker.io/istio/pilot:1.24.3}]\n"
		if got := meshComponents(t, doc); len(got) != 1 || !strings.HasPrefix(got[0], "istio 1.24.3 <- ") {
			t.Errorf("%s: %v, want istio", meta, got)
		}
	}
	old := &snapshotv1alpha1.Profile{Components: []*snapshotv1alpha1.ProfileComponent{{Role: "service-mesh", Name: "istio", Workload: "apps/Deployment istio-system/istiod-asm-1-24"}}}
	if got := AsCurrent(old).GetComponents()[0].GetName(); got != "istio" {
		t.Errorf("AsCurrent named istio-system/istiod-asm-1-24 %s, want istio", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

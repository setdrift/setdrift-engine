// tests what comes over as it is but leans on the target: unknown registries and Ingress classes no cloud provides

package translate

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// check that an unknown registry and an Ingress class no cloud provides are noted, and public registries, mapped ones and a class the export brings aren't
func TestPassThroughNoted(t *testing.T) {
	dep := "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web, namespace: shop}\nspec: {template: {spec: {containers: [{name: app, image: registry.acme.example/shop/web:1.2}, {name: proxy, image: nginx:1.27}, {name: metrics, image: registry.k8s.io/metrics:1}]}}}"
	ing := "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: web, namespace: shop}\nspec: {ingressClassName: nginx}"
	r := translateObjs(t, platform.AKS, platform.EKS, nil, Source{}, dep, ing)
	n := notes(r)
	if !strings.Contains(n, "images from registry.acme.example (Deployment shop/web)") || !strings.Contains(n, "Ingress shop/web uses class nginx, which no cloud provides") {
		t.Fatalf("not noted:\n%s", n)
	}
	if strings.Contains(n, "registry.k8s.io") || strings.Count(n, "come over as they are") != 1 {
		t.Errorf("public registries noted:\n%s", n)
	}
	// checking if a registry the profile maps, and a class the export brings, are left alone
	prof := &targetprofile.Profile{Target: targetprofile.Target{Platform: "eks"}, Map: targetprofile.Map{Registries: map[string]string{"registry.acme.example": targetprofile.Keep}}}
	cls := "apiVersion: networking.k8s.io/v1\nkind: IngressClass\nmetadata: {name: nginx}\nspec: {controller: k8s.io/ingress-nginx}"
	if n := notes(translateObjs(t, platform.AKS, platform.EKS, nil, Source{Profile: prof}, dep, ing, cls)); strings.Contains(n, "come over as they are") || strings.Contains(n, "no cloud provides") {
		t.Errorf("mapped or brought:\n%s", n)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

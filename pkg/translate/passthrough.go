// says what comes over as it is but leans on something the target must have, so nothing passes silently:
// an image from a registry SetDrift doesn't know, and an Ingress whose class no cloud provides

package translate

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// publicRegistries are registry hosts anyone pulls from without credentials, which need no note
var publicRegistries = []string{"docker.io", "index.docker.io", "registry-1.docker.io", "registry.k8s.io", "ghcr.io", "quay.io", "mcr.microsoft.com", "public.ecr.aws"}

// passThrough takes the export's objects and notes each unknown registry and each Ingress class no cloud provides, with the objects using it
func (t *translator) passThrough(objs []*unstructured.Unstructured) {
	var mapped map[string]string
	if t.profile != nil {
		mapped = t.profile.Map.Registries
	}
	registries := map[string][]string{}
	classes := map[string][]string{}
	brought := map[string]bool{}
	for _, o := range objs {
		gvk := o.GroupVersionKind()
		ref := o.GetKind() + " " + qualified(o)
		if gvk.Group == "networking.k8s.io" && o.GetKind() == "IngressClass" {
			brought[o.GetName()] = true
		}
		// checking if its an Ingress whose class no platform owns, like nginx, if so its controller must run on the target
		if gvk.Group == "networking.k8s.io" && o.GetKind() == "Ingress" {
			cls, _, _ := unstructured.NestedString(o.Object, "spec", "ingressClassName")
			if cls == "" {
				cls = o.GetAnnotations()["kubernetes.io/ingress.class"]
			}
			if cls != "" && len(t.m.IngressClassOwners(cls)) == 0 && !slices.Contains(classes[cls], ref) {
				classes[cls] = append(classes[cls], ref)
			}
		}
		base, ok := podSpecPath(o.GetKind())
		if !ok {
			continue
		}
		for _, field := range []string{"initContainers", "containers"} {
			cs, _, _ := unstructured.NestedSlice(o.Object, append(append([]string{}, base...), field)...)
			for _, c := range cs {
				img, _ := c.(map[string]any)["image"].(string)
				host, repo, _ := parseImage(img)
				// checking if its Docker Hub, a public registry, a cloud's, or one the profile maps, if so theres nothing unknown about it
				if host == "" || slices.Contains(publicRegistries, host) || public(t.m, img) {
					continue
				}
				if cloud, _ := cloudOf(t.m, host); cloud != "" {
					continue
				}
				if _, _, ok := registryFor(mapped, host, repo); ok {
					continue
				}
				if !slices.Contains(registries[host], ref) {
					registries[host] = append(registries[host], ref)
				}
			}
		}
	}
	for _, host := range slices.Sorted(maps.Keys(registries)) {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("images from %s (%s) come over as they are, from a registry SetDrift doesn't know: make sure %s's nodes can reach it and pull from it, with the same imagePullSecrets, or map it in the target profile's map.registries",
			host, strings.Join(registries[host], ", "), t.tgt.Name))
	}
	for _, cls := range slices.Sorted(maps.Keys(classes)) {
		if brought[cls] {
			continue
		}
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s %s class %s, which no cloud provides: its controller and its IngressClass must run on %s before applying, and setdrift verify checks the class is there",
			strings.Join(classes[cls], ", "), useWord(len(classes[cls])), cls, t.tgt.Name))
	}
}

// useWord gives uses for one, use for more
func useWord(n int) string {
	if n == 1 {
		return "uses"
	}
	return "use"
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

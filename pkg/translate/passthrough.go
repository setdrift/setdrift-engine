// says what comes over as it is but leans on something the target must have, so nothing passes silently:
// an image from a registry SetDrift doesn't know, and an Ingress whose class no cloud provides

package translate

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/text"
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
		// checking if its an Ingress no platform's controller serves, like nginx, if so its controller must run on the target
		if gvk.Group == "networking.k8s.io" && o.GetKind() == "Ingress" {
			cls, _, _ := unstructured.NestedString(o.Object, "spec", "ingressClassName")
			if cls == "" {
				cls = o.GetAnnotations()["kubernetes.io/ingress.class"]
			}
			// invoking IngressServedBy for the controller that serves it, by its IngressClass's spec.controller, its defined in pkg/capability/ingress.go
			if cls != "" && t.m.IngressServedBy(o.Object, t.from, t.ingressFacts) == nil && !slices.Contains(classes[cls], ref) {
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
				// a null container is skipped, reading a nil map gives no image
				ctr, _ := c.(map[string]any)
				img, _ := ctr["image"].(string)
				// invoking unknownRegistry to tell if the image comes from a registry SetDrift doesnt know, its defined below
				host, unknown := t.unknownRegistry(mapped, img)
				if unknown && !slices.Contains(registries[host], ref) {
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
			strings.Join(classes[cls], ", "), text.Word(len(classes[cls]), "uses", "use"), cls, t.tgt.Name))
	}
}

// unknownRegistry takes the profile's registry map and an image, and gives back the image's registry host and whether SetDrift doesnt know it
// Docker Hub, a public registry, a cloud's and one the profile maps are known, theres nothing to note about them
func (t *translator) unknownRegistry(mapped map[string]string, img string) (string, bool) {
	host, repo, _ := parseImage(img)
	// checking if its Docker Hub or a public registry
	if host == "" || slices.Contains(publicRegistries, host) || public(t.m, img) {
		return host, false
	}
	// checking if its a cloud's registry
	if cloud, _ := cloudOf(t.m, host); cloud != "" {
		return host, false
	}
	// checking if the profile maps it
	if _, _, ok := registryFor(mapped, host, repo); ok {
		return host, false
	}
	return host, true
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

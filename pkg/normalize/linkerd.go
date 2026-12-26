// removes what Linkerd's proxy injector added to a bare Pod when it was created, the same way injection.go does for Istio
// Linkerd keeps no list of what it added, so the evidence is its created-by annotation, written by the injector and owned by no field manager
// with that evidence, only the proxy's own containers, volumes, labels and annotations go, and each only when no field manager owns it

package normalize

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// LinkerdProxyRemoved is the code of the finding on a Pod whose Linkerd proxy injection was left out
const LinkerdProxyRemoved = "LINKERD_PROXY_REMOVED"

// LinkerdCreatedByAnnotation is the annotation Linkerd's proxy injector writes on each Pod it injects, naming itself and its version
const LinkerdCreatedByAnnotation = "linkerd.io/created-by"

// linkerdInjector starts the created-by annotation's value when the proxy injector wrote it, the CLI's linkerd inject writes linkerd/cli instead
const linkerdInjector = "linkerd/proxy-injector"

// the names the injector gives what it adds, from linkerd2's pkg/k8s/labels.go and charts/patch/templates/patch.json, each removed only when no one sent it
var (
	// the proxy runs among the containers, or among the init containers as a native sidecar, linkerd-network-validator replaces linkerd-init with the CNI plugin,
	// linkerd-debug is added when config.linkerd.io/enable-debug-sidecar is on
	linkerdContainers = []string{"linkerd-proxy", "linkerd-init", "linkerd-network-validator", "linkerd-debug"}
	// linkerd-podinfo is the downward API volume the proxy reads its trace attributes from, added when proxy tracing is on
	linkerdVolumes = []string{"linkerd-proxy-init-xtables-lock", "linkerd-identity-end-entity", "linkerd-identity-token", "linkerd-podinfo"}
	linkerdLabels  = []string{"linkerd.io/control-plane-ns", "linkerd.io/workload-ns"}
	// the labels naming the Pod's owner, linkerd.io/proxy-deployment and the like, start with this
	linkerdOwnerLabelPrefix = "linkerd.io/proxy-"
	linkerdAnnotations      = []string{LinkerdCreatedByAnnotation, "linkerd.io/proxy-version", "linkerd.io/trust-root-sha256", "linkerd.io/identity-mode",
		"kubectl.kubernetes.io/default-container"}
	// the injector copies its config annotations and linkerd.io/inject from the namespace onto a Pod without them, and adds config.linkerd.io/opaque-ports
	// when the Pod exposes one of the default opaque ports, so these start with or are one of these
	linkerdConfigPrefixes   = []string{"config.linkerd.io/", "config.alpha.linkerd.io/"}
	linkerdInjectAnnotation = "linkerd.io/inject"
)

// linkerdProxy takes a bare Pod and removes what Linkerd's proxy injector added, its proxy and init containers, volumes, labels and annotations
// Linkerd doesnt rewrite the app's probes or scrape annotations, so theres nothing to put back
func linkerdProxy(o *resource.Object) {
	// checking if the injector wrote its created-by annotation and no one sent it, if not theres nothing Linkerd added, invoking injected which is defined in injection.go
	if !strings.HasPrefix(o.GetAnnotations()[LinkerdCreatedByAnnotation], linkerdInjector) || !injected(o, "metadata", "annotations", LinkerdCreatedByAnnotation) {
		return
	}
	spec, _, _ := unstructured.NestedMap(o.Object, "spec")
	// checking if the Pod has no spec, if so theres nothing to remove
	if spec == nil {
		return
	}
	// invoking linkerdSidecarSent to check if someone sent a proxy, its defined below
	// with one the injector skips the Pod and would add nothing back, so the whole injected set stays as on the live Pod
	if linkerdSidecarSent(o, spec) {
		return
	}
	var removed []string
	// removing the proxy's containers from both lists, invoking dropInjected which is defined in injection.go
	for _, field := range []string{"initContainers", "containers"} {
		for _, c := range dropInjected(o, spec, field, linkerdContainers) {
			removed = append(removed, fmt.Sprint(c["name"]))
		}
	}
	// the injector runs again and appends its volumes without looking for one of the same name, so a kept one would be refused as a duplicate
	vols := dropInjected(o, spec, "volumes", linkerdVolumes)
	o.Object["spec"] = spec
	// invoking linkerdMetadata to remove the labels and annotations, its defined below
	linkerdMetadata(o)

	// checking if anything was removed, if so a finding says what and that Linkerd adds it again
	if len(removed) == 0 && len(vols) == 0 {
		return
	}
	// invoking AddFinding to note the injection was left out, its defined in pkg/resource/resource.go
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, LinkerdProxyRemoved,
		"left out what Linkerd's proxy injection added (containers %s, %d volumes, its labels and annotations); "+
			"Linkerd adds them again when the Pod is created in a namespace with injection on", strings.Join(removed, ", "), len(vols))
}

// linkerdMetadata takes a Pod with no proxy someone sent and removes the labels and annotations the injector added, which it adds back when it runs again
func linkerdMetadata(o *resource.Object) {
	labels := o.GetLabels()
	// removing the labels the injector added that no one sent
	for l := range labels {
		// checking if its one of the injector's, by name or as an owner label, and no one sent it
		if (containsName(linkerdLabels, l) || strings.HasPrefix(l, linkerdOwnerLabelPrefix)) && injected(o, "metadata", "labels", l) {
			delete(labels, l)
		}
	}
	setLabels(o, labels)
	ann := o.GetAnnotations()
	// removing the annotations the injector added that no one sent
	for _, a := range linkerdAnnotations {
		// checking if its there and no one sent it
		if _, ok := ann[a]; ok && injected(o, "metadata", "annotations", a) {
			delete(ann, a)
		}
	}
	// removing the config annotations the injector copied or added, which the proxy and the control plane read,
	// someone can set the same ones on the Pod, so only managedFields can show no one sent them
	for a := range ann {
		// checking if its one the injector copies and it was set during admission, invoking admissionSet which is defined in defaults.go
		if linkerdConfigAnnotation(a) && admissionSet(o, "metadata", "annotations", a) {
			delete(ann, a)
		}
	}
	o.SetAnnotations(ann)
}

// linkerdConfigAnnotation tells if the annotation is one the injector copies from the namespace or adds as config, linkerd.io/inject or one of its config prefixes
func linkerdConfigAnnotation(a string) bool {
	// checking if its the inject annotation
	if a == linkerdInjectAnnotation {
		return true
	}
	// checking if it starts with one of the config prefixes
	for _, p := range linkerdConfigPrefixes {
		if strings.HasPrefix(a, p) {
			return true
		}
	}
	return false
}

// linkerdSidecarSent takes a Pod and its spec, and tells if a container the injector counts as a sidecar is one someone sent,
// so it stays and the injector skips the Pod, a container the injector names and no field manager owns doesnt count
func linkerdSidecarSent(o *resource.Object, spec map[string]any) bool {
	sent := map[string]any{}
	for _, field := range []string{"initContainers", "containers"} {
		var kept []any
		for _, c := range items(spec, field) {
			name, _ := c["name"].(string)
			// checking if the injector names it and no one sent it, invoking injectedItem which is defined in injection.go
			if containsName(linkerdContainers, name) && injectedItem(o, field, name) {
				continue
			}
			kept = append(kept, c)
		}
		sent[field] = kept
	}
	// invoking linkerdSidecarLeft on what someone sent, its defined below
	return linkerdSidecarLeft(sent)
}

// linkerdSidecarLeft tells if the pod spec still has a container the injector counts as a sidecar, so it skips the Pod
// it checks what linkerd2's pkg/healthcheck/sidecar.go HasExistingSidecars does, the proxy and init containers of Linkerd and Istio, by name or image
func linkerdSidecarLeft(spec map[string]any) bool {
	for _, field := range []string{"initContainers", "containers"} {
		for _, c := range items(spec, field) {
			name, _ := c["name"].(string)
			image, _ := c["image"].(string)
			// checking if its a proxy, in either list
			if name == "linkerd-proxy" || name == "istio-proxy" || strings.HasPrefix(image, "cr.l5d.io/linkerd/proxy:") || strings.HasPrefix(image, "gcr.io/istio-release/proxyv2:") {
				return true
			}
			// checking if its an init container that sets up a proxy's traffic
			if field == "initContainers" && (name == "linkerd-init" || name == "istio-init" ||
				strings.HasPrefix(image, "cr.l5d.io/linkerd/proxy-init:") || strings.HasPrefix(image, "gcr.io/istio-release/proxy_init:")) {
				return true
			}
		}
	}
	return false
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

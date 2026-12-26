// reads platform signals out of manifests read from a directory, which has no nodes or API server to ask
// the evidence is what the manifests themselves name, cloud node labels in node selectors and affinity, cloud identity annotations on ServiceAccounts and cloud load balancer annotations on Services

package platform

import (
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// nodeLabelClouds are the label prefixes each managed service puts on its nodes, a manifest selecting one was written for that service
var nodeLabelClouds = []struct {
	prefix string
	dist   Distribution
	infra  Infrastructure
}{
	{"eks.amazonaws.com/", EKS, AWS},
	{"karpenter.k8s.aws/", EKS, AWS},
	{"kubernetes.azure.com/", AKS, Azure},
	{"cloud.google.com/gke-", GKE, GCP},
}

// identityAnnotations are the ServiceAccount annotations each managed service's workload identity reads
var identityAnnotations = map[string]struct {
	dist  Distribution
	infra Infrastructure
}{
	"eks.amazonaws.com/role-arn":        {EKS, AWS},
	"azure.workload.identity/client-id": {AKS, Azure},
	"iam.gke.io/gcp-service-account":    {GKE, GCP},
}

// lbAnnotationClouds are the Service annotation prefixes each cloud's load balancer reads
// they name the cloud, and a directory has no control plane to tell its managed service from VMs, so they count for the managed service, its what translate and target-profile work with
var lbAnnotationClouds = []struct {
	prefix string
	dist   Distribution
	infra  Infrastructure
}{
	{"service.beta.kubernetes.io/aws-load-balancer-", EKS, AWS},
	{"service.beta.kubernetes.io/azure-", AKS, Azure},
	{"cloud.google.com/load-balancer-type", GKE, GCP},
	{"networking.gke.io/", GKE, GCP},
}

// FromManifests takes objects read from a directory and gives back the signals in them, and a note when they name more than one cloud
// each kind of evidence counts as medium, since anyone can write any label or annotation, and only once however many objects show it
// evidence for more than one cloud gives back no signals at all, so a mixed directory is never put on either cloud
func FromManifests(objs []*resource.Object) ([]Signal, string) {
	var out []Signal
	seen := map[string]bool{}
	clouds := map[Infrastructure]bool{}
	// add records one signal, once per key, the detail names the first object that showed it
	add := func(key string, d Distribution, i Infrastructure, detail string) {
		clouds[i] = true
		// checking if this evidence was already recorded from another object, if so its skipped
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, Signal{Source: "manifest", Detail: detail, Distribution: d, Infrastructure: i, Weight: Medium})
	}
	// going through each object, invoking objectSignals for its node labels, identity annotations and load balancer annotations, its defined below
	for _, o := range objs {
		objectSignals(o, add)
	}
	// checking if the evidence names more than one cloud, if so none of it counts
	if len(clouds) > 1 {
		var names []string
		// going through the clouds in a stable order for their names
		for _, i := range slices.Sorted(maps.Keys(clouds)) {
			names = append(names, i.Name())
		}
		return nil, "the manifests name more than one cloud (" + strings.Join(names, ", ") + "), so no cloud is inferred from them"
	}
	return out, ""
}

// objectSignals takes an object and hands add each signal its annotations and node selection show, keyed so each kind of evidence counts once
func objectSignals(o *resource.Object, add func(key string, d Distribution, i Infrastructure, detail string)) {
	gk := o.GroupVersionKind().GroupKind()
	// what the detail calls the object, like Deployment shop/web
	ref := gk.Kind + " " + o.GetName()
	// checking if the object has a namespace, if so its put before the name
	if ns := o.GetNamespace(); ns != "" {
		ref = gk.Kind + " " + ns + "/" + o.GetName()
	}
	// checking if the object is a ServiceAccount or a Service, if so its annotations may name the cloud
	switch {
	case gk.Group == "" && gk.Kind == "ServiceAccount":
		// going through the annotations in a stable order
		for _, a := range slices.Sorted(maps.Keys(o.GetAnnotations())) {
			// checking if its a cloud's workload identity annotation
			if c, ok := identityAnnotations[a]; ok {
				add("identity "+a, c.dist, c.infra, "annotation "+a+" on "+ref)
			}
		}
	case gk.Group == "" && gk.Kind == "Service":
		// going through the annotations in a stable order
		for _, a := range slices.Sorted(maps.Keys(o.GetAnnotations())) {
			// going through the clouds' load balancer prefixes
			for _, c := range lbAnnotationClouds {
				// checking if the annotation starts with the cloud's prefix
				if strings.HasPrefix(a, c.prefix) {
					add("load balancer "+c.prefix, c.dist, c.infra, "load balancer annotation "+a+" on "+ref)
				}
			}
		}
	}
	// invoking podSpecOf for the Pod spec, its defined below
	spec := podSpecOf(o)
	// checking if the object has no Pod spec, if so theres no node label to read
	if spec == nil {
		return
	}
	// invoking nodeLabelKeys for the label keys the Pod spec selects nodes by, its defined below
	for _, k := range nodeLabelKeys(spec) {
		// going through the managed services' node label prefixes
		for _, c := range nodeLabelClouds {
			// checking if the key starts with the service's prefix
			if strings.HasPrefix(k, c.prefix) {
				add("node label "+k, c.dist, c.infra, "node label "+k+" selected by "+ref)
			}
		}
	}
}

// podSpecOf takes an object and gives back its Pod spec, nil for a kind with none
func podSpecOf(o *resource.Object) map[string]any {
	var path []string
	// checking which kind it is, a Pod, a workload with a template, or a CronJob with a job template
	switch o.GetKind() {
	case "Pod":
		path = []string{"spec"}
	case "Deployment", "StatefulSet", "DaemonSet", "ReplicaSet", "Job", "ReplicationController":
		path = []string{"spec", "template", "spec"}
	case "CronJob":
		path = []string{"spec", "jobTemplate", "spec", "template", "spec"}
	default:
		return nil
	}
	spec, _, _ := unstructured.NestedMap(o.Object, path...)
	return spec
}

// nodeLabelKeys takes a Pod spec and gives back the label keys its nodeSelector and node affinity name
func nodeLabelKeys(spec map[string]any) []string {
	sel, _, _ := unstructured.NestedStringMap(spec, "nodeSelector")
	keys := slices.Sorted(maps.Keys(sel))
	required, _, _ := unstructured.NestedSlice(spec, "affinity", "nodeAffinity", "requiredDuringSchedulingIgnoredDuringExecution", "nodeSelectorTerms")
	preferred, _, _ := unstructured.NestedSlice(spec, "affinity", "nodeAffinity", "preferredDuringSchedulingIgnoredDuringExecution")
	var terms []any
	terms = append(terms, required...)
	// going through the preferred terms, each holds its term under preference
	for _, p := range preferred {
		// checking if the entry is a map with a preference, if so its term is read like a required one
		if m, ok := p.(map[string]any); ok {
			if t, ok := m["preference"]; ok {
				terms = append(terms, t)
			}
		}
	}
	// going through each term for the keys its expressions match on
	for _, t := range terms {
		m, ok := t.(map[string]any)
		// checking if the term isnt a map, if so its skipped
		if !ok {
			continue
		}
		exprs, _, _ := unstructured.NestedSlice(m, "matchExpressions")
		// going through the expressions for their keys
		for _, e := range exprs {
			// checking if the expression is a map with a string key, if so the key is kept
			if em, ok := e.(map[string]any); ok {
				if k, ok := em["key"].(string); ok {
					keys = append(keys, k)
				}
			}
		}
	}
	return keys
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

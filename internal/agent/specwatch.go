// watches the few types whose objects change all the time but a person can still write, by a hash of their spec, so a hand edit to one sends within the settle time
// the cache keeps each object's metadata and that hash, never its spec or status, so it stays as small as the metadata watch

package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"strconv"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/tools/cache"
)

// specTypes have no generation and change all the time, so the metadata watch cant tell a status update from a spec change, theyre watched whole through a cache transform
// HorizontalPodAutoscalers and ResourceQuotas rewrite their status as load and usage move, the controllers rewrite the Endpoints and EndpointSlices of every Service with a selector as pods come and go
// a person writes the HPAs, the quotas and the Endpoints and EndpointSlices of a Service without a selector, those signal when what they hold changes
var specTypes = map[schema.GroupResource]bool{
	{Group: "autoscaling", Resource: "horizontalpodautoscalers"}: true,
	{Group: "", Resource: "resourcequotas"}:                      true,
	{Group: "", Resource: "endpoints"}:                           true,
	{Group: "discovery.k8s.io", Resource: "endpointslices"}:      true,
}

// specHashKey is the annotation the cache keeps a spec type's hash in, its only in the agent's memory, never written to the cluster
const specHashKey = "setdrift.io/spec-hash"

// generatedHash is the hash every object a controller writes gets, so an update to one never signals
const generatedHash = "generated"

// leaderAnnotation is the leader election lock older control planes kept on an Endpoints, rewritten every few seconds
const leaderAnnotation = "control-plane.alpha.kubernetes.io/leader"

// watchSpec takes a spec type and if its namespaced and starts its informer on the dynamic client, signalling when an object a person writes changes, the caller holds the lock
func (w *Watcher) watchSpec(gvr schema.GroupVersionResource, namespaced bool) {
	// invoking FieldSelector for the selector leaving out the excluded namespaces, its defined in pkg/collect/limits.go
	sel := w.Limits.FieldSelector(gvr.GroupResource(), namespaced)
	f, ok := w.specFactories[sel]
	// checking if theres no factory for this selector yet, if so its made
	if !ok {
		f = dynamicinformer.NewFilteredDynamicSharedInformerFactory(w.Dynamic, 0, metav1.NamespaceAll, func(o *metav1.ListOptions) { o.FieldSelector = sel })
		w.specFactories[sel] = f
	}
	inf := f.ForResource(gvr).Informer()
	w.specInformers[gvr] = inf
	// a type the agent may not watch fails quietly in the informer, the capture reports what it cant read
	_ = inf.SetWatchErrorHandlerWithContext(func(context.Context, *cache.Reflector, error) {})
	// invoking specDigest so the cache keeps metadata and a hash only, its defined below
	_ = inf.SetTransform(specDigest(gvr.GroupResource()))
	// invoking specHandler for the events that count, its defined below
	_, _ = inf.AddEventHandler(w.specHandler(gvr.GroupResource()))
	// checking if its Endpoints, if so the Services are watched for whether each has a selector, invoking watchSelectors, its defined below
	if gvr.GroupResource() == (schema.GroupResource{Resource: "endpoints"}) {
		w.watchSelectors(f)
	}
}

// hasSelectorKey is the annotation the Service cache keeps whether a Service has a selector in, only in the agent's memory
const hasSelectorKey = "setdrift.io/has-selector"

// watchSelectors takes the Endpoints' informer factory and starts a Service informer on it that keeps only whether each Service has a selector, the caller holds the lock
// the endpoints controller writes the Endpoints of every Service with a selector, as pkg/ownership/generated.go tells them, its trigger-time annotation is often missing
// and its managed-by label came only in Kubernetes 1.33, so without this a pod's readiness changing would signal on 1.31 and 1.32
// it never signals itself, the metadata watch already counts a change to a Service
func (w *Watcher) watchSelectors(f dynamicinformer.DynamicSharedInformerFactory) {
	inf := f.ForResource(schema.GroupVersionResource{Version: "v1", Resource: "services"}).Informer()
	_ = inf.SetWatchErrorHandlerWithContext(func(context.Context, *cache.Reflector, error) {})
	_ = inf.SetTransform(func(obj any) (any, error) {
		u, ok := obj.(*unstructured.Unstructured)
		// checking if its not a whole object, like one already turned into its digest, if so its kept as it is
		if !ok {
			return obj, nil
		}
		sel, _, _ := unstructured.NestedMap(u.Object, "spec", "selector")
		return &metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Namespace: u.GetNamespace(), Name: u.GetName(), UID: u.GetUID(),
			ResourceVersion: u.GetResourceVersion(), Annotations: map[string]string{hasSelectorKey: strconv.FormatBool(len(sel) > 0)}}}, nil
	})
	// set takes a Service from the cache and notes whether it has a selector
	set := func(obj any) {
		if m, ok := obj.(*metav1.PartialObjectMetadata); ok {
			w.selMu.Lock()
			w.selectors[m.Namespace+"/"+m.Name] = m.Annotations[hasSelectorKey] == "true"
			w.selMu.Unlock()
		}
	}
	_, _ = inf.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    set,
		UpdateFunc: func(_, cur any) { set(cur) },
		DeleteFunc: func(obj any) {
			if t, ok := obj.(cache.DeletedFinalStateUnknown); ok {
				obj = t.Obj
			}
			if m, ok := obj.(*metav1.PartialObjectMetadata); ok {
				w.selMu.Lock()
				delete(w.selectors, m.Namespace+"/"+m.Name)
				w.selMu.Unlock()
			}
		},
	})
}

// hasSelector tells if the Service of a namespace and name has a selector, as last seen
func (w *Watcher) hasSelector(ns, name string) bool {
	w.selMu.RLock()
	defer w.selMu.RUnlock()
	return w.selectors[ns+"/"+name]
}

// specInformer takes a spec type and gives back its informer, if its watched
func (w *Watcher) specInformer(gvr schema.GroupVersionResource) (cache.SharedIndexInformer, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	inf, ok := w.specInformers[gvr]
	return inf, ok
}

// specDigest takes a spec type and gives back the cache transform that turns each object into its metadata and a hash of what a person writes in it
// the hash covers every field but metadata and status, the spec, an Endpoints' subsets or an EndpointSlice's endpoints and ports, and the labels and annotations that dont churn
// an object a controller writes gets generatedHash, see generatedSpec
func specDigest(gr schema.GroupResource) cache.TransformFunc {
	return func(obj any) (any, error) {
		u, ok := obj.(*unstructured.Unstructured)
		// checking if its not a whole object, like one already turned into its digest, if so its kept as it is
		if !ok {
			return obj, nil
		}
		hash := generatedHash
		// invoking generatedSpec to tell if a controller wrote it, its defined below
		if !generatedSpec(gr, u) {
			content := maps.Clone(u.Object)
			delete(content, "apiVersion")
			delete(content, "kind")
			delete(content, "metadata")
			delete(content, "status")
			ann := map[string]string{}
			// going through the annotations, leaving out the ones that change without anyone writing them
			for k, v := range u.GetAnnotations() {
				if k == lastApplied || k == leaderAnnotation || strings.HasPrefix(k, "autoscaling.alpha.kubernetes.io/") || strings.HasPrefix(k, "endpoints.kubernetes.io/") {
					continue
				}
				ann[k] = v
			}
			content["labels"] = u.GetLabels()
			content["annotations"] = ann
			// encoding/json sorts map keys, so the same object always gives the same hash
			b, err := json.Marshal(content)
			if err != nil {
				return nil, err
			}
			sum := sha256.Sum256(b)
			hash = hex.EncodeToString(sum[:16])
		}
		return &metav1.PartialObjectMetadata{TypeMeta: metav1.TypeMeta{APIVersion: u.GetAPIVersion(), Kind: u.GetKind()},
			ObjectMeta: metav1.ObjectMeta{Namespace: u.GetNamespace(), Name: u.GetName(), UID: u.GetUID(), ResourceVersion: u.GetResourceVersion(),
				Annotations: map[string]string{specHashKey: hash}}}, nil
	}
}

// generatedSpec takes a spec type's group and an object and tells if a controller writes it, as the capture's generated rules do in pkg/ownership/generated.go
// the EndpointSlice controllers label their slices with a managed-by ending in .k8s.io, the endpoints controller annotates the Endpoints it writes with the last change's trigger time
// and from Kubernetes 1.33 labels them, the API server writes the kubernetes Service's, and the Prometheus Operator the kubelet Service's
// an Endpoints of a Service with a selector is told by the Service when its event comes, see hasSelector
func generatedSpec(gr schema.GroupResource, u *unstructured.Unstructured) bool {
	labels := u.GetLabels()
	// checking if its the kubernetes Service's or the Prometheus Operator's kubelet Service's, either way Endpoints or EndpointSlice
	if (u.GetNamespace() == "default" && u.GetName() == "kubernetes") ||
		(labels["app.kubernetes.io/managed-by"] == "prometheus-operator" && labels["app.kubernetes.io/name"] == "kubelet" && labels["k8s-app"] == "kubelet") {
		return gr.Resource == "endpoints" || gr.Resource == "endpointslices"
	}
	switch gr {
	case schema.GroupResource{Group: "discovery.k8s.io", Resource: "endpointslices"}:
		return strings.HasSuffix(labels["endpointslice.kubernetes.io/managed-by"], ".k8s.io")
	case schema.GroupResource{Resource: "endpoints"}:
		_, triggered := u.GetAnnotations()["endpoints.kubernetes.io/last-change-trigger-time"]
		return triggered || labels["endpoints.kubernetes.io/managed-by"] != ""
	}
	return false
}

// specHandler takes a spec type and gives back its informer event handler, an add after the initial list, an update that changes the hash and a delete signal
// the objects a controller writes never signal, they come and go with the Services and pods that do
func (w *Watcher) specHandler(gr schema.GroupResource) cache.ResourceEventHandlerDetailedFuncs {
	return cache.ResourceEventHandlerDetailedFuncs{
		AddFunc: func(obj any, initial bool) {
			// the initial list isnt a change, invoking specHash, its defined below
			if !initial && w.specHash(gr, obj) != generatedHash {
				w.signal()
			}
		},
		UpdateFunc: func(old, cur any) {
			// checking if the controller writes it now, if so its update doesnt count, whatever the hash says
			if h := w.specHash(gr, cur); h != generatedHash && h != w.specHash(gr, old) {
				w.signal()
			}
		},
		DeleteFunc: func(obj any) {
			// checking if its a delete the informer missed, if so its last known state is checked
			if t, ok := obj.(cache.DeletedFinalStateUnknown); ok {
				obj = t.Obj
			}
			if w.specHash(gr, obj) != generatedHash {
				w.signal()
			}
		},
	}
}

// specHash takes a spec type and an object from its cache and gives back its hash, generatedHash for an Endpoints whose Service has a selector, empty when it isnt a digest, so it counts as a change
func (w *Watcher) specHash(gr schema.GroupResource, obj any) string {
	m, ok := obj.(*metav1.PartialObjectMetadata)
	if !ok {
		return ""
	}
	// invoking hasSelector to tell the endpoints controller's Endpoints by their Service, its defined above
	if gr == (schema.GroupResource{Resource: "endpoints"}) && w.hasSelector(m.Namespace, m.Name) {
		return generatedHash
	}
	return m.Annotations[specHashKey]
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

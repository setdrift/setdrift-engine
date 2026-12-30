// watches every type the agent can list for changes, metadata only, and signals the agent when something changed

package agent

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/metadata/metadatainformer"
	"k8s.io/client-go/tools/cache"

	"setdrift.io/setdrift-engine/internal/discover"
	"setdrift.io/setdrift-engine/pkg/collect"
)

// noisyTypes change all the time without changing what a snapshot holds, so watching them would never let the cluster settle
// the collector already skips the runtime state types like Events, Leases and Nodes, so theyre never watched
// Cilium's endpoints and nodes and Calico's IPAM blocks, handles and affinities are the network's own records, written as pods come and go and nodes report
// the capture leaves them out as generated, see pkg/ownership/generated.go
// Endpoints, EndpointSlices, HorizontalPodAutoscalers and ResourceQuotas change all the time too, but a person can write them, so theyre watched by their spec, see specwatch.go
var noisyTypes = map[schema.GroupResource]bool{
	{Group: "cilium.io", Resource: "ciliumendpoints"}:             true,
	{Group: "cilium.io", Resource: "ciliumendpointslices"}:        true,
	{Group: "cilium.io", Resource: "ciliumnodes"}:                 true,
	{Group: "crd.projectcalico.org", Resource: "ipamblocks"}:      true,
	{Group: "crd.projectcalico.org", Resource: "ipamhandles"}:     true,
	{Group: "crd.projectcalico.org", Resource: "blockaffinities"}: true,
}

// metadataOnlyTypes count only label, annotation and owner changes when they have no generation, like Pods before Kubernetes gave them one, whose status changes all the time
var metadataOnlyTypes = map[schema.GroupResource]bool{
	{Group: "", Resource: "pods"}: true,
}

// lastApplied is the annotation client-side kubectl apply writes, which holds the whole object as applied, a Secret's values included
const lastApplied = "kubectl.kubernetes.io/last-applied-configuration"

// Watcher runs a metadata informer per type and sends on Changes after any change that counts
type Watcher struct {
	// finds the types
	Discovery discover.Interface
	// watches them, metadata only, so the agent never holds every object in memory
	Metadata metadata.Interface
	// Dynamic watches the specTypes whole, keeping only a hash of their spec, nil leaves them to the timer
	Dynamic dynamic.Interface
	// Changes gets a value for each change that counts, a full channel drops it since one waiting signal is enough
	Changes chan struct{}
	Log     *slog.Logger
	// Detector finds hand edits to GitOps-owned objects, nil turns change capture off and the cache keeps no managed fields
	Detector *Detector
	// Limits are the capture's, the kinds they leave out arent watched and the excluded namespaces are left out of each watch
	Limits collect.Limits

	mu sync.Mutex
	// factories holds an informer factory per field selector, the excluded namespaces make one for namespaced types and one for Namespaces
	factories map[string]metadatainformer.SharedInformerFactory
	// specFactories holds the dynamic informer factories for the specTypes, one per field selector as for factories
	specFactories map[string]dynamicinformer.DynamicSharedInformerFactory
	specInformers map[schema.GroupVersionResource]cache.SharedIndexInformer
	// selMu guards selectors, which the Service informer's handler writes while Start may hold mu
	selMu sync.RWMutex
	// selectors holds whether each "<namespace>/<name>" Service has a selector, see watchSelectors in specwatch.go
	selectors map[string]bool
	watched   map[schema.GroupVersionResource]bool
	// registrations holds each handler's, WaitSynced waits until every handler, not only every cache, has had the first list
	registrations []cache.ResourceEventHandlerRegistration
	// handled, when set, is called after each event a handler took, so a test knows the event was looked at before it checks Changes
	handled func()
}

// Start discovers the types and starts watching them, call it again to pick up types added since, like a new CRD
func (w *Watcher) Start(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.factories == nil {
		w.factories = map[string]metadatainformer.SharedInformerFactory{}
		w.specFactories = map[string]dynamicinformer.DynamicSharedInformerFactory{}
		w.specInformers = map[schema.GroupVersionResource]cache.SharedIndexInformer{}
		w.selectors = map[string]bool{}
		w.watched = map[schema.GroupVersionResource]bool{}
	}
	lists, err := discover.PreferredResources(ctx, w.Discovery)
	// checking if discovery failed outright, a partial result still watches what it found
	if err != nil && !discover.IsPartial(err) {
		return err
	}
	added := 0
	for _, l := range lists {
		gv, err := schema.ParseGroupVersion(l.GroupVersion)
		if err != nil {
			continue
		}
		for _, r := range l.APIResources {
			gvr := gv.WithResource(r.Name)
			// checking if its a type worth watching, one the agent can list and watch that holds configuration
			// and one the capture's limits dont leave out, invoking SkipKind, its defined in pkg/collect/limits.go
			if w.watched[gvr] || !slices.Contains(r.Verbs, "list") || !slices.Contains(r.Verbs, "watch") ||
				collect.DefaultSkip(gvr.GroupResource()) || noisyTypes[gvr.GroupResource()] ||
				w.Limits.SkipKind(schema.GroupKind{Group: gvr.Group, Kind: r.Kind}) {
				continue
			}
			// checking if its one of the types watched by their spec, if so it needs the dynamic client, without one it waits for the timer
			if specTypes[gvr.GroupResource()] {
				if w.Dynamic == nil {
					continue
				}
				w.watched[gvr] = true
				added++
				// invoking watchSpec to start its informer, its defined in specwatch.go
				w.watchSpec(gvr, r.Namespaced)
				continue
			}
			w.watched[gvr] = true
			added++
			// invoking watchType to start this type's informer, its defined below
			w.watchType(gvr, r.Kind, r.Namespaced)
		}
	}
	// starting the informers added, a started factory starts only the new ones
	for _, f := range w.factories {
		f.Start(ctx.Done())
	}
	for _, f := range w.specFactories {
		f.Start(ctx.Done())
	}
	if added > 0 && w.Log != nil {
		w.Log.Info("watching", "types", len(w.watched), "new", added)
	}
	return nil
}

// watchType takes a type, its kind and if its namespaced and starts its informer, signalling on each change that counts, the caller holds the lock
func (w *Watcher) watchType(gvr schema.GroupVersionResource, kind string, namespaced bool) {
	// invoking factory for the one whose watch leaves the excluded namespaces out, its defined below
	inf := w.factory(gvr.GroupResource(), namespaced).ForResource(gvr).Informer()
	// a type the agent may not watch fails quietly in the informer, the capture reports what it cant read
	_ = inf.SetWatchErrorHandlerWithContext(func(context.Context, *cache.Reflector, error) {})
	gr := gvr.GroupResource()
	// the cache never keeps the last-applied annotation, which can hold a Secret's values, or managed fields, stripCache is defined below
	transform := cache.TransformFunc(stripCache)
	// checking if change capture is on, if so GitOps-owned objects keep a summary of their managed fields, transform is defined below
	if w.Detector != nil {
		transform = w.transform(gr.Group, kind)
	}
	_ = inf.SetTransform(transform)
	// a type whose status changes all the time counts only metadata changes
	counts := changed
	if metadataOnlyTypes[gr] {
		counts = changedMetadata
	}
	// invoking handler for the events that count, its defined below
	w.register(inf, w.handler(gr.Group, kind, counts))
}

// register takes an informer and a handler and adds it, keeping its registration for WaitSynced, the caller holds the lock
func (w *Watcher) register(inf cache.SharedIndexInformer, h cache.ResourceEventHandler) {
	if w.handled != nil {
		h = observed{h: h, done: w.handled}
	}
	// a stopped informer refuses a handler, and Start never adds one to an informer it stopped
	if reg, err := inf.AddEventHandler(h); err == nil {
		w.registrations = append(w.registrations, reg)
	}
}

// observed is a handler that calls done after each event its handler took
type observed struct {
	h    cache.ResourceEventHandler
	done func()
}

func (o observed) OnAdd(obj any, initial bool) { o.h.OnAdd(obj, initial); o.done() }
func (o observed) OnUpdate(old, cur any)       { o.h.OnUpdate(old, cur); o.done() }
func (o observed) OnDelete(obj any)            { o.h.OnDelete(obj); o.done() }

// handler takes a type's group and kind and how its updates count, and gives back its informer's event handler
// an add after the initial list, an update that counts and every delete signal, a delete the informer missed comes as a DeletedFinalStateUnknown and signals too
func (w *Watcher) handler(group, kind string, counts func(old, cur any) bool) cache.ResourceEventHandlerDetailedFuncs {
	return cache.ResourceEventHandlerDetailedFuncs{
		AddFunc: func(obj any, initial bool) {
			// the initial list isnt a change
			if !initial {
				w.signal()
			}
		},
		UpdateFunc: func(old, cur any) {
			// checking if change capture is on, if so the update is checked for hand edits before the counts filter, update is defined in handedit.go
			if w.Detector != nil {
				w.Detector.update(group, kind, old, cur)
			}
			if counts(old, cur) {
				w.signal()
			}
		},
		DeleteFunc: func(obj any) {
			// checking if change capture is on, if so the object stops being tracked, deleted is defined in handedit.go
			if w.Detector != nil {
				w.Detector.deleted(obj)
			}
			w.signal()
		},
	}
}

// factory takes a type and gives back the informer factory for it, the one whose lists and watches carry the field selector leaving out the excluded namespaces
// the caller holds the lock
func (w *Watcher) factory(gr schema.GroupResource, namespaced bool) metadatainformer.SharedInformerFactory {
	// invoking FieldSelector for the type's selector, its defined in pkg/collect/limits.go
	sel := w.Limits.FieldSelector(gr, namespaced)
	f, ok := w.factories[sel]
	// checking if theres no factory for this selector yet, if so its made
	if !ok {
		f = metadatainformer.NewFilteredSharedInformerFactory(w.Metadata, 0, metav1.NamespaceAll, func(o *metav1.ListOptions) { o.FieldSelector = sel })
		w.factories[sel] = f
	}
	return f
}

// WaitSynced waits until every handler has had its informer's first list, so the changes after it are real ones
// a cache can hold the first list before its handler had it, and the Endpoints' handler reads what the Services' handler noted
func (w *Watcher) WaitSynced(ctx context.Context) {
	w.mu.Lock()
	synced := make([]cache.InformerSynced, 0, len(w.registrations))
	for _, r := range w.registrations {
		synced = append(synced, r.HasSynced)
	}
	w.mu.Unlock()
	sctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cache.WaitForCacheSync(sctx.Done(), synced...)
}

// stripCache takes an object on its way into an informer's cache and drops the last-applied annotation and managed fields
// neither is used to tell a change, and the annotation can hold a Secret's values in plain text
func stripCache(obj any) (any, error) {
	if m, ok := obj.(*metav1.PartialObjectMetadata); ok {
		m.ManagedFields = nil
		stripLastApplied(m)
	}
	return obj, nil
}

// stripLastApplied takes an object's metadata and drops the last-applied annotation
func stripLastApplied(m *metav1.PartialObjectMetadata) {
	// checking if the annotation is there, if so the annotations are copied without it
	if _, ok := m.Annotations[lastApplied]; ok {
		a := maps.Clone(m.Annotations)
		delete(a, lastApplied)
		m.Annotations = a
	}
}

// transform takes a type's group and kind and gives back the cache transform for change capture
// it drops the last-applied annotation as stripCache does, and keeps a summary of the managed fields only for a GitOps-owned object the Detector tracks
func (w *Watcher) transform(group, kind string) cache.TransformFunc {
	return func(obj any) (any, error) {
		m, ok := obj.(*metav1.PartialObjectMetadata)
		// checking if its not object metadata, or the Detector doesnt track it, if so its stripped as always
		if !ok || !w.Detector.keep(group, kind, m) {
			return stripCache(obj)
		}
		// invoking summarize to keep each entry's manager, operation, subresource, time and fields digest, its defined in handedit.go
		m.ManagedFields = summarize(m.ManagedFields)
		// invoking stripLastApplied to drop the annotation, its defined above
		stripLastApplied(m)
		return m, nil
	}
}

// signal sends a change without blocking
func (w *Watcher) signal() {
	select {
	case w.Changes <- struct{}{}:
	default:
	}
}

// changed takes an object's metadata before and after an update and tells if the update counts
// an object with a generation counts only spec changes, which bump it, and label, annotation or owner changes, so status updates dont
// one without a generation, like a ConfigMap, counts any change
func changed(old, cur any) bool {
	o, ok1 := old.(*metav1.PartialObjectMetadata)
	n, ok2 := cur.(*metav1.PartialObjectMetadata)
	if !ok1 || !ok2 {
		return true
	}
	if n.Generation == 0 {
		return o.ResourceVersion != n.ResourceVersion
	}
	return o.Generation != n.Generation || metadataChanged(o, n)
}

// changedMetadata is changed for a type whose status changes all the time, an object without a generation counts only label, annotation and owner changes
func changedMetadata(old, cur any) bool {
	o, ok1 := old.(*metav1.PartialObjectMetadata)
	n, ok2 := cur.(*metav1.PartialObjectMetadata)
	if !ok1 || !ok2 {
		return true
	}
	if n.Generation != 0 {
		return changed(old, cur)
	}
	return metadataChanged(o, n)
}

// metadataChanged tells if an object's labels, annotations or owners changed
func metadataChanged(o, n *metav1.PartialObjectMetadata) bool {
	return !maps.Equal(o.Labels, n.Labels) || !maps.Equal(o.Annotations, n.Annotations) ||
		!slices.EqualFunc(o.OwnerReferences, n.OwnerReferences, func(a, b metav1.OwnerReference) bool { return a.UID == b.UID })
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

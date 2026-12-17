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
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/metadata/metadatainformer"
	"k8s.io/client-go/tools/cache"

	"setdrift.io/setdrift-engine/internal/discover"
	"setdrift.io/setdrift-engine/pkg/collect"
)

// noisyTypes change all the time without changing what a snapshot holds, so watching them would never let the cluster settle
// endpoints follow pods, and the collector already skips the runtime state types like Events and Leases
var noisyTypes = map[schema.GroupResource]bool{
	{Group: "", Resource: "endpoints"}:                      true,
	{Group: "discovery.k8s.io", Resource: "endpointslices"}: true,
}

// Watcher runs a metadata informer per type and sends on Changes after any change that counts
type Watcher struct {
	// finds the types
	Discovery discover.Interface
	// watches them, metadata only, so the agent never holds every object in memory
	Metadata metadata.Interface
	// Changes gets a value for each change that counts, a full channel drops it since one waiting signal is enough
	Changes chan struct{}
	Log     *slog.Logger

	mu      sync.Mutex
	factory metadatainformer.SharedInformerFactory
	watched map[schema.GroupVersionResource]bool
}

// Start discovers the types and starts watching them, call it again to pick up types added since, like a new CRD
func (w *Watcher) Start(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.factory == nil {
		w.factory = metadatainformer.NewSharedInformerFactory(w.Metadata, 0)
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
			if w.watched[gvr] || !slices.Contains(r.Verbs, "list") || !slices.Contains(r.Verbs, "watch") ||
				collect.DefaultSkip(gvr.GroupResource()) || noisyTypes[gvr.GroupResource()] {
				continue
			}
			w.watched[gvr] = true
			added++
			inf := w.factory.ForResource(gvr).Informer()
			// a type the agent may not watch fails quietly in the informer, the capture reports what it cant read
			_ = inf.SetWatchErrorHandlerWithContext(func(context.Context, *cache.Reflector, error) {})
			_, _ = inf.AddEventHandler(cache.ResourceEventHandlerDetailedFuncs{
				AddFunc: func(_ any, initial bool) {
					// the initial list isnt a change
					if !initial {
						w.signal()
					}
				},
				UpdateFunc: func(old, cur any) {
					if changed(old, cur) {
						w.signal()
					}
				},
				DeleteFunc: func(any) { w.signal() },
			})
		}
	}
	w.factory.Start(ctx.Done())
	if added > 0 && w.Log != nil {
		w.Log.Info("watching", "types", len(w.watched), "new", added)
	}
	return nil
}

// WaitSynced waits for every informer's first list, so the changes after it are real ones
func (w *Watcher) WaitSynced(ctx context.Context) {
	w.mu.Lock()
	f := w.factory
	w.mu.Unlock()
	if f != nil {
		sctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		f.WaitForCacheSync(sctx.Done())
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
	return o.Generation != n.Generation || !maps.Equal(o.Labels, n.Labels) || !maps.Equal(o.Annotations, n.Annotations) ||
		!slices.EqualFunc(o.OwnerReferences, n.OwnerReferences, func(a, b metav1.OwnerReference) bool { return a.UID == b.UID })
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

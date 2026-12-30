// tests hydration races, every corpus in testdata/corpus is served through fake cluster clients and exported with ClusterCollector, while objects are deleted, recreated or made unreadable between the metadata list and the fetch that follows it
// the oracle is that when objects vanish after the metadata list, the export must equal an export of a cluster where those objects never existed, collected without the metadata-only path, so with no hydration and no race
// both clusters serve the same API types and namespaces, so owner lookups agree
// the run must never fail, and never let a metadata-only object reach the snapshot

package collect_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	metadatafake "k8s.io/client-go/metadata/fake"
	clienttesting "k8s.io/client-go/testing"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/collect/kbuild"
	"setdrift.io/setdrift-engine/pkg/ownership"
	"setdrift.io/setdrift-engine/pkg/pipeline"
	"setdrift.io/setdrift-engine/pkg/resource"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// raceConfig is one way of running the collector
type raceConfig struct {
	// the config's name, for the subtest
	name string
	// metadataOnly picks the types listed metadata-only, "all" makes every type metadata-only so owner chains of any depth go through hydration (Deployment -> ReplicaSet -> Pod, CronJob -> Job -> Pod)
	metadataOnly func(schema.GroupResource) bool
	// getLimit is HydrateGetLimit, positive fetches with GETs, negative lists
	getLimit int
	// namespaced runs with -n set to every namespace in the corpus
	namespaced bool
}

// raceConfigs is every combination of metadata-only choice, fetch strategy and namespaced or not
var raceConfigs = func() []raceConfig {
	var out []raceConfig
	// pairing each metadata-only choice
	for _, md := range []struct {
		name string
		fn   func(schema.GroupResource) bool
	}{
		{"default", func(gr schema.GroupResource) bool { return collect.DefaultMetadataOnly(gr) }},
		{"all", func(schema.GroupResource) bool { return true }},
	} {
		// with each fetch strategy
		for _, fetch := range []struct {
			name  string
			limit int
		}{{"get", 100}, {"list", -1}} {
			// and with and without namespaces
			for _, ns := range []bool{false, true} {
				name := md.name + "/" + fetch.name
				// checking if its namespaced, if so the name says so
				if ns {
					name += "/namespaced"
				}
				out = append(out, raceConfig{name: name, metadataOnly: md.fn, getLimit: fetch.limit, namespaced: ns})
			}
		}
	}
	return out
}()

// mutation changes the cluster after the metadata lists, before hydration
type mutation struct {
	vanish   map[types.UID]bool           // deleted
	recreate map[types.UID]bool           // deleted and recreated under the same name
	forbid   *schema.GroupVersionResource // can be listed but not fetched
}

// check that every corpus exports the same as a race-free cluster, whatever vanishes, gets recreated or is forbidden between the metadata list and the fetch
func TestHydrationRaces(t *testing.T) {
	dirs, err := filepath.Glob("../../testdata/corpus/*/input")
	// checking if the corpus could be found
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no corpus found: %v", err)
	}
	// running each corpus
	for _, dir := range dirs {
		corpus := filepath.Base(filepath.Dir(dir))
		objs := loadCorpus(t, dir)
		// with each config, in its own subtest
		for _, cfg := range raceConfigs {
			t.Run(corpus+"/"+cfg.name, func(t *testing.T) {
				testRaces(t, objs, cfg)
			})
		}
	}
}

// testRaces runs every race on one corpus with one config
func testRaces(t *testing.T, objs []*unstructured.Unstructured, cfg raceConfig) {
	scope := objs
	// checking if the run is namespaced, if so the cluster-scoped objects are out of its scope
	if cfg.namespaced {
		scope = slices.DeleteFunc(slices.Clone(objs), func(u *unstructured.Unstructured) bool { return u.GetNamespace() == "" })
	}

	// with no race the cluster export equals the static export
	assertSameExport(t, "no race", runCluster(t, objs, cfg, mutation{}), runStatic(t, objs, objs, cfg))

	// hydration fetches the metadata-only objects with no exported controller owner, racing each of them
	for _, x := range hydrated(scope, cfg) {
		ref := refOf(x)
		children := descendants(objs, x)

		// the object vanishes, its children werent fetched since their owner was present at list time, so they must be now
		assertSameExport(t, "vanish "+ref,
			runCluster(t, objs, cfg, mutation{vanish: uidSet(x)}),
			runStatic(t, objs, without(objs, uidSet(x)), cfg))

		// the object and everything it owns vanish, as with cascading deletion, every fetch in every round finds its object gone
		subtree := uidSet(append([]*unstructured.Unstructured{x}, children...)...)
		assertSameExport(t, "vanish subtree of "+ref,
			runCluster(t, objs, cfg, mutation{vanish: subtree}),
			runStatic(t, objs, without(objs, subtree), cfg))

		// the object is deleted and recreated under the same name, the new object wasnt part of this capture
		assertSameExport(t, "recreate "+ref,
			runCluster(t, objs, cfg, mutation{recreate: uidSet(x)}),
			runStatic(t, objs, without(objs, uidSet(x)), cfg))
	}

	// a type that can be listed but not fetched, every object of it that needs fetching is dropped with HYDRATE_FAILED and their children are fetched instead
	// the run must not fail
	forbidden := map[schema.GroupVersionResource]bool{}
	// collecting the types of the objects hydration fetches
	for _, x := range hydrated(scope, cfg) {
		forbidden[gvrOf(x)] = true
	}
	// forbidding fetches of each of those types in turn
	for gvr := range forbidden {
		snap, err := runClusterErr(objs, objs, cfg, mutation{forbid: &gvr}, true)
		if err != nil {
			t.Errorf("forbid %s: export failed: %v", gvr, err)
			continue
		}
		// checking if the dropped objects were reported, core Secrets a view-only role refuses with SECRETS_NOT_LISTED
		want := "HYDRATE_FAILED"
		if gvr.Group == "" && gvr.Resource == "secrets" {
			want = collect.SecretsNotListed
		}
		if !hasFinding(snap, want) {
			t.Errorf("forbid %s: no %s finding", gvr, want)
		}
	}
}

// hydrated gives back the objects the collector fetches in full in its first round, the metadata-only objects whose controller owner isnt collected
func hydrated(scope []*unstructured.Unstructured, cfg raceConfig) []*unstructured.Unstructured {
	present := map[types.UID]bool{}
	// marking every object in scope present
	for _, u := range scope {
		present[u.GetUID()] = true
	}
	var out []*unstructured.Unstructured
	// keeping each metadata-only object that isnt a child of a present object
	for _, u := range scope {
		// checking if its type is listed in full, if so its never hydrated
		if !cfg.metadataOnly(gvrOf(u).GroupResource()) {
			continue
		}
		// invoking ownership.IsChild for the rule the collector uses, its defined in pkg/ownership/ownership.go
		if !ownership.IsChild(resource.New(u), present) {
			out = append(out, u)
		}
	}
	return out
}

// descendants gives back everything root owns through controller references, at any depth
func descendants(objs []*unstructured.Unstructured, root *unstructured.Unstructured) []*unstructured.Unstructured {
	var out []*unstructured.Unstructured
	parents := uidSet(root)
	// repeating until a pass adds no descendant
	for changed := true; changed; {
		changed = false
		// going through every object
		for _, u := range objs {
			// checking if its controller owner is a known descendant and its not one yet, if so its added
			if owner := metav1.GetControllerOfNoCopy(u); owner != nil && parents[owner.UID] && !parents[u.GetUID()] {
				parents[u.GetUID()] = true
				out = append(out, u)
				changed = true
			}
		}
	}
	return out
}

// runCluster exports objs through fake cluster clients with m applied, failing the test on an error
func runCluster(t *testing.T, objs []*unstructured.Unstructured, cfg raceConfig, m mutation) string {
	t.Helper()
	snap, err := runClusterErr(objs, objs, cfg, m, true)
	// checking if the export failed, if so its a terminal error for the test
	if err != nil {
		t.Fatalf("cluster export: %v", err)
	}
	return canonical(t, snap)
}

// runClusterErr exports served through fake cluster clients, all sets the API types and the namespaces requested, so a cluster with objects removed still serves the same types
// with metadataOnly false the collector has no metadata client
func runClusterErr(all, served []*unstructured.Unstructured, cfg raceConfig, m mutation, metadataOnly bool) (*snapshotv1alpha1.Snapshot, error) {
	resources := map[schema.GroupVersionResource]metav1.APIResource{}
	// collecting each type the objects need, namespaced when any of its objects is
	for _, u := range all {
		gvr := gvrOf(u)
		r := resources[gvr]
		r.Name, r.Kind, r.Verbs = gvr.Resource, u.GetKind(), []string{"get", "list"}
		r.Namespaced = r.Namespaced || u.GetNamespace() != ""
		resources[gvr] = r
	}

	// the metadata client serves the cluster as it was when listed, the dynamic client, used for fetches, serves it after the mutation
	var listed, fetched []runtime.Object
	phases := map[types.UID]string{}
	// splitting each served object into what the metadata list sees and what a fetch finds
	for _, u := range served {

		listed = append(listed, partialOf(u))
		// checking if it has a phase, if so the phase lists filter on it
		if phase, ok, _ := unstructured.NestedString(u.Object, "status", "phase"); ok {
			phases[u.GetUID()] = phase
		}
		// checking how the mutation treats this object, a vanished one isnt fetched, a recreated one comes back with a new uid
		switch {
		case m.vanish[u.GetUID()]:
		case m.recreate[u.GetUID()]:
			n := u.DeepCopy()
			n.SetUID(u.GetUID() + "-recreated")
			fetched = append(fetched, n)
		default:
			fetched = append(fetched, u.DeepCopy())
		}
	}

	byGV := map[string][]metav1.APIResource{}
	listKinds := map[schema.GroupVersionResource]string{}
	var namespaces []string
	// grouping the types by group version, with their list kinds
	for gvr, r := range resources {
		gv := gvr.GroupVersion().String()
		byGV[gv] = append(byGV[gv], r)
		listKinds[gvr] = r.Kind + "List"
	}
	// collecting each namespace the objects are in, once each
	for _, u := range all {
		// checking if its namespaced and not seen yet
		if ns := u.GetNamespace(); ns != "" && !slices.Contains(namespaces, ns) {
			namespaces = append(namespaces, ns)
		}
	}
	disc := &fakediscovery.FakeDiscovery{Fake: &clienttesting.Fake{}}
	// adding one discovery list per group version
	for gv, rs := range byGV {
		disc.Resources = append(disc.Resources, &metav1.APIResourceList{GroupVersion: gv, APIResources: rs})
	}

	// checking if Namespaces are served yet, if not theyre added, the access checks list them to name the existing ones
	if _, ok := listKinds[schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}]; !ok {
		listKinds[schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}] = "NamespaceList"
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, fetched...)
	// checking if a type is forbidden, if so fetches of it are refused
	if m.forbid != nil {
		gvr := *m.forbid
		// deny refuses a request for the forbidden type and lets the fake answer the others
		deny := func(a clienttesting.Action) (bool, runtime.Object, error) {
			// checking if its another type, if so the fake answers as usual
			if a.GetResource() != gvr {
				return false, nil, nil
			}
			return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", fmt.Errorf("denied by test"))
		}
		// refusing GETs for the get strategy and lists for the list strategy, full lists of types that arent metadata-only stay allowed
		dyn.PrependReactor("get", "*", deny)
		// checking if the type is listed metadata-only, if so its full lists are refused too
		if cfg.metadataOnly(gvr.GroupResource()) {
			dyn.PrependReactor("list", "*", deny)
		}
	}

	scheme := metadatafake.NewTestScheme()
	if err := metav1.AddMetaToScheme(scheme); err != nil {
		return nil, err
	}
	md := metadatafake.NewSimpleMetadataClient(scheme, listed...)
	// the fake ignores field selectors, so this applies status.phase like the API server does
	md.PrependReactor("list", "pods", func(a clienttesting.Action) (bool, runtime.Object, error) {
		la := a.(clienttesting.ListAction)
		sel := la.GetListRestrictions().Fields
		// checking if theres no field selector, if so the fake answers as usual
		if sel == nil || sel.Empty() {
			return false, nil, nil
		}
		list := &metav1.List{}
		// keeping each Pod in the namespace whose phase matches the selector
		for _, o := range listed {
			p := o.(*metav1.PartialObjectMetadata)
			// checking if its not a Pod or in another namespace, if so its skipped
			if p.Kind != "Pod" || (la.GetNamespace() != "" && p.Namespace != la.GetNamespace()) {
				continue
			}
			// checking if its phase matches
			if sel.Matches(fields.Set{"status.phase": phases[p.UID]}) {
				list.Items = append(list.Items, runtime.RawExtension{Object: p})
			}
		}
		return true, list, nil
	})

	c := &collect.ClusterCollector{
		Discovery:       disc,
		Dynamic:         dyn,
		MetadataOnly:    cfg.metadataOnly,
		HydrateGetLimit: cfg.getLimit,
	}
	// checking if the run goes through the metadata-only path, if so the collector gets the metadata client
	if metadataOnly {
		c.Metadata = md
	}
	// checking if the config is namespaced, if so every namespace is given with -n
	if cfg.namespaced {
		c.Namespaces = namespaces
	}
	return pipeline.New(c).Run(context.Background(), raceMeta())
}

// runStatic exports served, a cluster of all's types with only served in it, without the metadata-only path, so no hydration and no race
func runStatic(t *testing.T, all, served []*unstructured.Unstructured, cfg raceConfig) string {
	t.Helper()
	snap, err := runClusterErr(all, served, cfg, mutation{}, false)
	// checking if the export failed, if so its a terminal error for the test
	if err != nil {
		t.Fatalf("static export: %v", err)
	}
	return canonical(t, snap)
}

// raceMeta is the capture metadata every test export uses
func raceMeta() snapshot.Meta {
	return snapshot.Meta{ID: "race", Cluster: &snapshotv1alpha1.Cluster{Name: "race", KubernetesVersion: "v1.35.0"}}
}

// canonical renders a snapshot for comparison, with capture-level findings sorted since their order follows collection order, which differs between the two collectors
func canonical(t *testing.T, s *snapshotv1alpha1.Snapshot) string {
	t.Helper()
	sort.SliceStable(s.Findings, func(i, j int) bool {
		a, b := s.Findings[i], s.Findings[j]
		return a.Code+a.Message < b.Code+b.Message
	})
	b, err := snapshot.MarshalInspectJSON(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// assertSameExport fails the test when the two exports differ, showing the first differing line
func assertSameExport(t *testing.T, what, got, want string) {
	t.Helper()
	// checking if the exports differ
	if got != want {
		t.Errorf("%s: cluster export differs from expected\n%s", what, firstDiff(got, want))
	}
}

// firstDiff gives back the first line where got and want differ, empty when theyre the same
func firstDiff(got, want string) string {
	g, w := strings.Split(got, "\n"), strings.Split(want, "\n")
	// comparing line by line, as far as the longer one goes
	for i := 0; i < len(g) || i < len(w); i++ {
		var gl, wl string
		// checking if got has this line
		if i < len(g) {
			gl = g[i]
		}
		// checking if want has this line
		if i < len(w) {
			wl = w[i]
		}
		// checking if the lines differ, if so this is the first
		if gl != wl {
			return fmt.Sprintf("line %d:\n  got:  %s\n  want: %s", i+1, gl, wl)
		}
	}
	return ""
}

// hasFinding tells if the snapshot has a capture-level finding with code
func hasFinding(s *snapshotv1alpha1.Snapshot, code string) bool {
	// looking for a finding with the code
	for _, f := range s.Findings {
		// checking if this one has it
		if f.Code == code {
			return true
		}
	}
	return false
}

// loadCorpus reads a corpus as a cluster would hold it, one object per identity (the first, as snapshot.Build keeps) and each with a uid
func loadCorpus(t *testing.T, dir string) []*unstructured.Unstructured {
	t.Helper()
	// checking if the corpus directory is missing, if so the test stops
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
	res, err := collect.FileSource{Dir: dir, Build: kbuild.Build}.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []*unstructured.Unstructured
	seen := map[string]bool{}
	// keeping the first object of each identity
	for _, o := range res.Objects {
		// checking if its identity was seen, if so its skipped
		if seen[o.Ref()] {
			continue
		}
		seen[o.Ref()] = true
		u := o.Unstructured
		// checking if it has no uid, if so it gets one from its ref
		if u.GetUID() == "" {
			u.SetUID(types.UID("uid-" + o.Ref()))
		}
		out = append(out, u)
	}
	return out
}

// gvrOf guesses the resource of u from its kind
func gvrOf(u *unstructured.Unstructured) schema.GroupVersionResource {
	gvr, _ := meta.UnsafeGuessKindToResource(u.GroupVersionKind())
	return gvr
}

// partialOf gives back the metadata-only view of u, as the metadata API serves it
func partialOf(u *unstructured.Unstructured) *metav1.PartialObjectMetadata {
	p := &metav1.PartialObjectMetadata{TypeMeta: metav1.TypeMeta{APIVersion: u.GetAPIVersion(), Kind: u.GetKind()}}
	m, _ := u.Object["metadata"].(map[string]any)
	// checking if the metadata converts, a corpus object always does so a failure is a bug in the test
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(m, &p.ObjectMeta); err != nil {
		panic(err)
	}
	return p
}

// refOf gives back u's ref, for naming it in messages
func refOf(u *unstructured.Unstructured) string { return resource.New(u).Ref() }

// uidSet gives back the uids of objs as a set
func uidSet(objs ...*unstructured.Unstructured) map[types.UID]bool {
	out := map[types.UID]bool{}
	// adding each uid
	for _, u := range objs {
		out[u.GetUID()] = true
	}
	return out
}

// without gives back a copy of objs leaving out the uids in drop
func without(objs []*unstructured.Unstructured, drop map[types.UID]bool) []*unstructured.Unstructured {
	return slices.DeleteFunc(slices.Clone(objs), func(u *unstructured.Unstructured) bool { return drop[u.GetUID()] })
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

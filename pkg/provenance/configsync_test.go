// tests that GKE's Config Sync install is the platform's, and what Config Sync syncs from Git is its RootSync's or RepoSync's

package provenance

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/resource"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// loadConfigSync reads testdata/gke-config-sync.json, the objects of GKE's Config Sync install and the fleet's agents, and what a RootSync and a RepoSync synced from Git,
// from a GKE 1.37 cluster with Config Sync turned on from the fleet (2026-12-25), trimmed to their labels, Config Sync's annotations and their field managers, with the project and repository replaced
func loadConfigSync(t *testing.T) []*resource.Object {
	t.Helper()
	b, err := os.ReadFile("testdata/gke-config-sync.json")
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		t.Fatal(err)
	}
	var objs []*resource.Object
	for _, it := range list.Items {
		objs = append(objs, resource.New(&unstructured.Unstructured{Object: it}))
	}
	return objs
}

// check that on GKE each object of the install is GKE's, each synced object its RootSync's or RepoSync's, and Config Sync's ResourceGroups stay an operator's
func TestGKEConfigSync(t *testing.T) {
	objs := loadConfigSync(t)
	out, _, err := LabelClassifier{Platform: confidentlyOn(platform.GKE)}.Process(context.Background(), objs)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[snapshotv1alpha1.Source]int{}
	for _, o := range out {
		p := o.Provenance
		counts[p.GetSource()]++
		// checking each synced object names the RootSync or RepoSync its inventory annotation does
		if p.GetSource() == snapshotv1alpha1.Source_SOURCE_CONFIG_SYNC {
			want := "config-management-system/root-sync"
			if o.GetNamespace() == "gamestore" && o.GetAnnotations()[configSyncInventory] == "gamestore_repo-sync" {
				want = "gamestore/repo-sync"
			}
			if p.GetManager() != want {
				t.Errorf("%s %s/%s: manager %q, want %q", o.GetKind(), o.GetNamespace(), o.GetName(), p.GetManager(), want)
			}
		}
		// checking nothing of the install is left as applied by hand
		if p.GetSource() == snapshotv1alpha1.Source_SOURCE_UNMANAGED {
			t.Errorf("%s %s/%s: unmanaged, managers %v", o.GetKind(), o.GetNamespace(), o.GetName(), writers(o))
		}
		// checking no finding says GKE's object was changed, or that a sync is missing, both are in the capture
		if slices.ContainsFunc(o.Findings, func(f *snapshotv1alpha1.Finding) bool { return f.GetCode() == ManagerNotFound }) {
			t.Errorf("%s %s/%s: %s", o.GetKind(), o.GetNamespace(), o.GetName(), ManagerNotFound)
		}
		if slices.ContainsFunc(o.Findings, func(f *snapshotv1alpha1.Finding) bool { return f.GetCode() == "PLATFORM_OBJECT_CHANGED" }) {
			t.Errorf("%s %s/%s: PLATFORM_OBJECT_CHANGED", o.GetKind(), o.GetNamespace(), o.GetName())
		}
	}
	// the 52 objects of the install, the 30 synced from Git and Config Sync's 2 ResourceGroups, which its reconciler writes
	want := map[snapshotv1alpha1.Source]int{
		snapshotv1alpha1.Source_SOURCE_PLATFORM:    52,
		snapshotv1alpha1.Source_SOURCE_CONFIG_SYNC: 30,
		snapshotv1alpha1.Source_SOURCE_OPERATOR:    2,
	}
	for src, n := range want {
		if counts[src] != n {
			t.Errorf("%s: %d objects, want %d", src, counts[src], n)
		}
	}
}

// check that off GKE nothing of the install is the platform's, while what Config Sync syncs is still its own, Config Sync runs on any cluster
// the fleet's Membership CRD is the exception, the add-on manager's EnsureExists label makes it the platform's on any cluster while only system managers wrote it
func TestConfigSyncOffGKE(t *testing.T) {
	out, _, err := LabelClassifier{Platform: confidentlyOn(platform.EKS)}.Process(context.Background(), loadConfigSync(t))
	if err != nil {
		t.Fatal(err)
	}
	synced := 0
	for _, o := range out {
		switch o.Provenance.GetSource() {
		case snapshotv1alpha1.Source_SOURCE_PLATFORM:
			if o.GetLabels()[addonModeLabel] != "" {
				continue
			}
			t.Errorf("%s %s/%s: the platform's off GKE", o.GetKind(), o.GetNamespace(), o.GetName())
		case snapshotv1alpha1.Source_SOURCE_CONFIG_SYNC:
			synced++
		}
	}
	if synced != 30 {
		t.Errorf("%d synced objects, want 30", synced)
	}
}

// check the near misses of the rules, each one a single change to an object of the capture
func TestConfigSyncNearMisses(t *testing.T) {
	// obj builds an object with labels, annotations and one write per manager
	obj := func(apiVersion, kind, ns, name string, labels, ann map[string]string, managers ...string) *resource.Object {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind}}
		u.SetNamespace(ns)
		u.SetName(name)
		u.SetLabels(labels)
		u.SetAnnotations(ann)
		var mf []metav1.ManagedFieldsEntry
		for _, m := range managers {
			mf = append(mf, metav1.ManagedFieldsEntry{Manager: m, Operation: metav1.ManagedFieldsOperationUpdate})
		}
		u.SetManagedFields(mf)
		return resource.New(u)
	}
	crd := func(group string, managers ...string) *resource.Object {
		o := obj("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", "configsyncs."+group, nil, nil, managers...)
		o.Object["spec"] = map[string]any{"group": group}
		return o
	}
	hub := map[string]string{"hub.gke.io/owner-feature": "metering"}
	install := map[string]string{"configdelivery.gke.io/configsync": "config-sync"}
	synced := map[string]string{managedByLabel: configSyncManagedBy}
	syncedAnn := map[string]string{configSyncResourceID: "_configmap_shop_web", configSyncInventory: "config-management-system_root-sync"}
	for _, tc := range []struct {
		name    string
		o       *resource.Object
		want    snapshotv1alpha1.Source
		manager string
	}{
		{"the install's ConfigMap", obj("v1", "ConfigMap", "config-management-system", "reconciler-manager-cm", install, nil, "ConfigSync-applyset"), snapshotv1alpha1.Source_SOURCE_PLATFORM, "gke"},
		{"the install's ConfigMap edited with kubectl", obj("v1", "ConfigMap", "config-management-system", "reconciler-manager-cm", install, nil, "ConfigSync-applyset", "kubectl-edit"), snapshotv1alpha1.Source_SOURCE_UNMANAGED, ""},
		{"the fleet's RBAC", obj("rbac.authorization.k8s.io/v1", "ClusterRole", "", "metering", hub, nil, "Go-http-client"), snapshotv1alpha1.Source_SOURCE_PLATFORM, "gke"},
		{"Go-http-client without the fleet's label", obj("rbac.authorization.k8s.io/v1", "ClusterRole", "", "metering", nil, nil, "Go-http-client"), snapshotv1alpha1.Source_SOURCE_UNMANAGED, ""},
		{"the fleet's label written by kubectl too", obj("rbac.authorization.k8s.io/v1", "ClusterRole", "", "metering", hub, nil, "Go-http-client", "kubectl-client-side-apply"), snapshotv1alpha1.Source_SOURCE_UNMANAGED, ""},
		{"configsync.gke.io without the fleet's label", obj("apps/v1", "Deployment", "config-management-monitoring", "otel-collector", nil, nil, "configsync.gke.io"), snapshotv1alpha1.Source_SOURCE_UNMANAGED, ""},
		{"the fleet's CRD", crd("configdelivery.gke.io", "Go-http-client"), snapshotv1alpha1.Source_SOURCE_PLATFORM, "gke"},
		{"a CRD of another group by Go-http-client", crd("acme.com", "Go-http-client"), snapshotv1alpha1.Source_SOURCE_UNMANAGED, ""},
		{"a reconciler in config-management-system", obj("apps/v1", "Deployment", "config-management-system", "root-reconciler", nil, nil, "reconciler-manager"), snapshotv1alpha1.Source_SOURCE_PLATFORM, "gke"},
		{"reconciler-manager in another namespace", obj("apps/v1", "Deployment", "shop", "web", nil, nil, "reconciler-manager"), snapshotv1alpha1.Source_SOURCE_UNMANAGED, ""},
		{"synced from Git", obj("v1", "ConfigMap", "shop", "web", synced, syncedAnn, "configsync.gke.io"), snapshotv1alpha1.Source_SOURCE_CONFIG_SYNC, "config-management-system/root-sync"},
		{"synced from Git with the fleet's label", obj("v1", "ConfigMap", "shop", "web", map[string]string{managedByLabel: configSyncManagedBy, "hub.gke.io/project": "acme-shop"}, syncedAnn, "configsync.gke.io"), snapshotv1alpha1.Source_SOURCE_CONFIG_SYNC, "config-management-system/root-sync"},
		{"the label without the resource id", obj("v1", "ConfigMap", "shop", "web", synced, map[string]string{configSyncInventory: "config-management-system_root-sync"}, "configsync.gke.io"), snapshotv1alpha1.Source_SOURCE_OPERATOR, "configmanagement.gke.io"},
		{"an inventory that names no namespace", obj("v1", "ConfigMap", "shop", "web", synced, map[string]string{configSyncResourceID: "_configmap_shop_web", configSyncInventory: "root-sync"}, "configsync.gke.io"), snapshotv1alpha1.Source_SOURCE_OPERATOR, "configmanagement.gke.io"},
		{"the resource id without the label", obj("v1", "ConfigMap", "shop", "web", nil, syncedAnn, "kubectl-client-side-apply"), snapshotv1alpha1.Source_SOURCE_UNMANAGED, ""},
	} {
		p := LabelClassifier{Platform: confidentlyOn(platform.GKE)}.Classify(tc.o)
		if p.GetSource() != tc.want || p.GetManager() != tc.manager {
			t.Errorf("%s: %s %q, want %s %q", tc.name, p.GetSource(), p.GetManager(), tc.want, tc.manager)
		}
	}
}

// check that an object with Config Sync's markers whose RootSync or RepoSync isnt in the cluster is flagged, and doesnt name the sync thats gone
func TestConfigSyncNotFound(t *testing.T) {
	// synced builds a ConfigMap Config Sync synced, its inventory naming the sync as namespace_name
	synced := func(name, inventory string) *resource.Object {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap"}}
		u.SetNamespace("shop")
		u.SetName(name)
		u.SetLabels(map[string]string{managedByLabel: configSyncManagedBy})
		u.SetAnnotations(map[string]string{configSyncResourceID: "_configmap_shop_" + name, configSyncInventory: inventory})
		return resource.New(u)
	}
	// sync builds a RootSync or RepoSync
	sync := func(kind, ns, name string) *resource.Object {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "configsync.gke.io/v1beta1", "kind": kind}}
		u.SetNamespace(ns)
		u.SetName(name)
		return resource.New(u)
	}
	objs := []*resource.Object{
		synced("web", "config-management-system_root-sync"),
		synced("cart", "config-management-system_old-sync"),
		synced("stock", "shop_repo-sync"),
		synced("orders", "shop_gone"),
		sync("RootSync", "config-management-system", "root-sync"),
		sync("RepoSync", "shop", "repo-sync"),
		// a RepoSync of the old RootSync's name in another namespace isnt it
		sync("RepoSync", "shop", "old-sync"),
	}
	out, _, err := LabelClassifier{Platform: confidentlyOn(platform.GKE)}.Process(resource.WithReadScope(context.Background(), syncScope(snapshot.ScopeCluster)), objs)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]struct{ manager, missing string }{
		"web":    {"config-management-system/root-sync", ""},
		"cart":   {"", "Config Sync RootSync config-management-system/old-sync"},
		"stock":  {"shop/repo-sync", ""},
		"orders": {"", "Config Sync RepoSync shop/gone"},
	}
	for _, o := range out {
		w, ok := want[o.GetName()]
		if !ok || o.GetKind() != "ConfigMap" {
			continue
		}
		p := o.Provenance
		if p.GetSource() != snapshotv1alpha1.Source_SOURCE_CONFIG_SYNC || p.GetManager() != w.manager {
			t.Errorf("%s: %s %q, want SOURCE_CONFIG_SYNC %q", o.GetName(), p.GetSource(), p.GetManager(), w.manager)
		}
		var msgs []string
		for _, f := range o.Findings {
			if f.GetCode() == ManagerNotFound {
				msgs = append(msgs, f.GetMessage())
			}
		}
		switch {
		case w.missing == "" && len(msgs) > 0:
			t.Errorf("%s: flagged %v, its sync is there", o.GetName(), msgs)
		case w.missing != "" && (len(msgs) != 1 || !strings.Contains(msgs[0], w.missing+", which is not in the cluster")):
			t.Errorf("%s: findings %v, want one naming %s", o.GetName(), msgs, w.missing)
		}
	}
}

// syncScope builds a read scope of the mode and namespaces given, that listed RootSyncs and RepoSyncs
func syncScope(mode string, namespaces ...string) *snapshotv1alpha1.ReadScope {
	return &snapshotv1alpha1.ReadScope{Mode: mode, Namespaces: namespaces, Listed: []*snapshotv1alpha1.ListedType{
		{Group: configSyncGroup, Kind: "RootSync"}, {Group: configSyncGroup, Kind: "RepoSync"}, {Kind: "ConfigMap"}}}
}

// check that a RootSync or RepoSync the capture couldnt have read isnt taken for gone, in a namespaced read, when Config Sync's kinds werent listable, and with no scope
func TestConfigSyncNotFoundOutOfScope(t *testing.T) {
	// inNamespace gives back the fixture's objects in the namespace, as snapshot -n reads them, leaving out cluster-scoped ones
	inNamespace := func(ns string) []*resource.Object {
		var objs []*resource.Object
		for _, o := range loadConfigSync(t) {
			if o.GetNamespace() == ns {
				objs = append(objs, o)
			}
		}
		return objs
	}
	refused := syncScope(snapshot.ScopeCluster)
	refused.Listed = []*snapshotv1alpha1.ListedType{{Kind: "ConfigMap"}}
	refused.Unread = []*snapshotv1alpha1.Unread{{Group: configSyncGroup, Kind: "RootSync", Reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_FORBIDDEN},
		{Group: configSyncGroup, Kind: "RepoSync", Reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_FORBIDDEN}}
	deniedThere := syncScope(snapshot.ScopeCluster)
	deniedThere.Unread = []*snapshotv1alpha1.Unread{{Namespace: "config-management-system", Group: configSyncGroup, Kind: "RootSync", Reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_FORBIDDEN}}
	// without gives back the fixture without its RootSyncs and RepoSyncs, as credentials that cant list them read it
	without := func() []*resource.Object {
		var objs []*resource.Object
		for _, o := range loadConfigSync(t) {
			if k := o.GetKind(); k != "RootSync" && k != "RepoSync" {
				objs = append(objs, o)
			}
		}
		return objs
	}
	for _, tc := range []struct {
		name  string
		scope *snapshotv1alpha1.ReadScope
		objs  []*resource.Object
		// want is how many objects are flagged
		want int
	}{
		{"snapshot -n gamestore", syncScope(snapshot.ScopeNamespaces, "gamestore"), inNamespace("gamestore"), 0},
		{"Config Sync's kinds refused", refused, without(), 0},
		{"RootSyncs refused in config-management-system", deniedThere, without(), 2},
		{"no scope, as in a replay", nil, without(), 0},
		{"a directory of manifests", &snapshotv1alpha1.ReadScope{Mode: "files"}, without(), 0},
		{"a cluster read without them, theyre gone, the RepoSync was one of the 30 synced", syncScope(snapshot.ScopeCluster), without(), 29},
	} {
		ctx := context.Background()
		if tc.scope != nil {
			ctx = resource.WithReadScope(ctx, tc.scope)
		}
		out, _, err := LabelClassifier{Platform: confidentlyOn(platform.GKE)}.Process(ctx, tc.objs)
		if err != nil {
			t.Fatal(err)
		}
		flagged := 0
		for _, o := range out {
			if slices.ContainsFunc(o.Findings, func(f *snapshotv1alpha1.Finding) bool { return f.GetCode() == ManagerNotFound }) {
				flagged++
			}
		}
		if flagged != tc.want {
			t.Errorf("%s: %d flagged, want %d", tc.name, flagged, tc.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests that verify names the CRDs a target serves at other versions and the namespaces it has that the export doesnt

package verify

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// crd takes a name and the versions it serves and builds a CRD, with an unserved v0 to show only served ones count
func crd(name string, served ...string) *unstructured.Unstructured {
	o := object("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", name)
	versions := []any{map[string]any{"name": "v0", "served": false}}
	for _, v := range served {
		versions = append(versions, map[string]any{"name": v, "served": true})
	}
	o.Object["spec"] = map[string]any{"versions": versions}
	return o
}

// check that a CRD the cluster serves at other versions is named with both, and one at the same versions, one missing, and other kinds arent
func TestCRDVersions(t *testing.T) {
	objs := []*unstructured.Unstructured{
		crd("widgets.acme.io", "v1"),
		crd("gadgets.acme.io", "v1", "v1beta1"),
		crd("orders.acme.io", "v1"),
		object("v1", "ConfigMap", "shop", "settings"),
	}
	live := []*unstructured.Unstructured{crd("widgets.acme.io", "v1beta1"), crd("gadgets.acme.io", "v1beta1", "v1"), nil, objs[3].DeepCopy()}
	got := crdVersions(objs, live)
	want := []CRDVersions{{Name: "widgets.acme.io", Cluster: []string{"v1beta1"}, Export: []string{"v1"}}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("crdVersions = %+v, want %+v", got, want)
	}
}

// check that the cluster's namespaces the export doesnt have are listed sorted, without the built-in ones, over pages
func TestUnrelatedNamespaces(t *testing.T) {
	var items []*unstructured.Unstructured
	// the cluster holds the built-in namespaces, the export's two and 600 others, more than one page
	for _, n := range []string{"default", "kube-system", "kube-public", "kube-node-lease", "shop", "catalog", "billing"} {
		items = append(items, object("v1", "Namespace", "", n))
	}
	for i := range 600 {
		items = append(items, object("v1", "Namespace", "", fmt.Sprintf("team-%03d", i)))
	}
	cluster := listCluster{items: map[string][]*unstructured.Unstructured{"namespaces/": items}}
	// the export has shop as a Namespace and catalog only through an object in it
	objs := []*unstructured.Unstructured{object("v1", "Namespace", "", "shop"), object("apps/v1", "Deployment", "catalog", "api")}
	got := DryRunVerifier{Cluster: cluster}.unrelatedNamespaces(context.Background(), objs)
	if len(got) != 601 || got[0] != "billing" || got[1] != "team-000" || !slices.IsSorted(got) {
		t.Fatalf("got %d namespaces, first %v", len(got), got[:min(3, len(got))])
	}
	if slices.Contains(got, "shop") || slices.Contains(got, "catalog") || slices.Contains(got, "default") {
		t.Fatalf("the export's or built-in namespaces were listed: %v", got[:3])
	}
	// a list that fails, and a cluster that cant list, give back none rather than a guess
	if got := (DryRunVerifier{Cluster: listCluster{err: errors.New("timeout")}}).unrelatedNamespaces(context.Background(), objs); got != nil {
		t.Fatalf("a failed list gave %v", got)
	}
	if got := (DryRunVerifier{Cluster: fakeCluster{}}).unrelatedNamespaces(context.Background(), objs); got != nil {
		t.Fatalf("a cluster that can't list gave %v", got)
	}
}

// check that verify lists both on another cluster with some of the export missing, only the CRD gap once all of it is there, and neither on the export's own cluster
func TestVerifyTargetLists(t *testing.T) {
	root := writeRepo(t, map[string]string{
		"kustomization.yaml": "resources:\n- crd.yaml\n- cm.yaml\n- fresh.yaml\n",
		"crd.yaml": "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: widgets.acme.io\n" +
			"spec:\n  versions:\n  - name: v1\n    served: true\n",
		"cm.yaml":    "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: settings\n  namespace: shop\n",
		"fresh.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: fresh\n  namespace: shop\n",
	})
	m := restoreMapper().(*meta.DefaultRESTMapper)
	m.Add(crd("x", "v1").GroupVersionKind(), meta.RESTScopeRoot)
	liveCM := object("v1", "ConfigMap", "shop", "settings")
	live := map[string]*unstructured.Unstructured{"widgets.acme.io": crd("widgets.acme.io", "v1beta1"), "settings": liveCM}
	namespaces := []*unstructured.Unstructured{object("v1", "Namespace", "", "shop"), object("v1", "Namespace", "", "billing")}
	cluster := listCluster{fakeCluster: fakeCluster{live: live}, items: map[string][]*unstructured.Unstructured{"namespaces/": namespaces}}

	report, err := DryRunVerifier{Cluster: cluster, Mapper: m, OtherCluster: true}.Verify(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.CRDVersions) != 1 || report.CRDVersions[0].Name != "widgets.acme.io" || !slices.Equal(report.Unrelated, []string{"billing"}) {
		t.Fatalf("another cluster, part way: CRDVersions %+v, Unrelated %v", report.CRDVersions, report.Unrelated)
	}

	// with every object there, the export counts as applied, so the namespaces are the cluster's own business
	cluster.live = map[string]*unstructured.Unstructured{"widgets.acme.io": live["widgets.acme.io"], "settings": liveCM, "fresh": object("v1", "ConfigMap", "shop", "fresh")}
	report, err = DryRunVerifier{Cluster: cluster, Mapper: m, OtherCluster: true}.Verify(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.CRDVersions) != 1 || report.Unrelated != nil {
		t.Fatalf("another cluster, all there: CRDVersions %+v, Unrelated %v", report.CRDVersions, report.Unrelated)
	}

	// on the export's own cluster neither is listed
	report, err = DryRunVerifier{Cluster: cluster, Mapper: m}.Verify(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if report.CRDVersions != nil || report.Unrelated != nil {
		t.Fatalf("own cluster: CRDVersions %+v, Unrelated %v", report.CRDVersions, report.Unrelated)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

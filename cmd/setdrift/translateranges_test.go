// tests the network ranges decision on an export shaped like a namespace export of an EKS Auto Mode cluster, whose snapshot knows the nodes addresses and no pod or Service range

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// autoModeExport takes the test and the Service ranges the profile knows, and writes an export of shop from an EKS Auto Mode cluster, giving back the cluster's directory
// like export -n shop on Auto Mode, its profile has the nodes addresses, one per zone, and no pod range, since pods take VPC addresses
func autoModeExport(t *testing.T, services []string) string {
	t.Helper()
	root := t.TempDir()
	cluster := filepath.Join(root, "clusters", "shop-eks")
	files := map[string]string{
		".setdrift-export":                        "cluster: shop-eks\nexportedAt: \"2026-12-25T07:51:33Z\"\nkubernetesVersion: v1.37.3-eks-0000000\nplatformDir: platform/aws/eks\n",
		"kustomization.yaml":                      "resources:\n- namespaces/shop\n",
		"namespaces/shop/kustomization.yaml":      "resources:\n- configmap/web-page.yaml\n",
		"namespaces/shop/configmap/web-page.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: web-page, namespace: shop}\ndata: {index.html: hello}\n",
	}
	// writing each file, with the directories it sits in
	for f, body := range files {
		path := filepath.Join(cluster, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	snap := &snapshotv1alpha1.Snapshot{
		SchemaVersion: snapshot.SchemaVersion,
		Cluster:       &snapshotv1alpha1.Cluster{Name: "shop-eks", Platform: "eks"},
		Scope:         &snapshotv1alpha1.ReadScope{Mode: snapshot.ScopeNamespaces, Namespaces: []string{"shop"}},
		Inventory: &snapshotv1alpha1.Inventory{Profile: &snapshotv1alpha1.Profile{
			Cloud: &snapshotv1alpha1.ProfileCloud{Provider: "aws", Region: "us-east-2", Zones: []string{"us-east-2a", "us-east-2b"}},
			Network: &snapshotv1alpha1.ProfileNetwork{
				NodeRanges:     []*snapshotv1alpha1.ProfileSubnet{{Cidr: "10.0.1.10/32", Zone: "us-east-2a", Use: "nodes"}, {Cidr: "10.0.2.20/32", Zone: "us-east-2b", Use: "nodes"}},
				ServiceCidrs:   services,
				MaxPodsPerNode: 27,
			},
		}},
	}
	body, err := snapshot.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	z, err := snapshot.Compress(body)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, snapshotsDir), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, snapshotsDir, "2026-12-25T075133Z-shop-eks.pb"), z, 0o600); err != nil {
		t.Fatal(err)
	}
	return cluster
}

// check that translate to GKE says the Auto Mode source's pods take addresses from the node network and its Service range wasn't found, not that it has none, and names the range once the ServiceCIDRs gave it
func TestTranslateAutoModeRanges(t *testing.T) {
	for _, c := range []struct {
		services []string
		want     string
	}{
		{nil, "The source's pods take addresses from the node network, and its Service range wasn't found."},
		{[]string{"172.20.0.0/16"}, "The source's pods take addresses from the node network, and its Service range is 172.20.0.0/16."},
	} {
		cluster := autoModeExport(t, c.services)
		out, _, err := runTranslate(cluster, "--to", "gke")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		ds, _ := os.ReadFile(filepath.Join(cluster, "translations", "te2g", "translate-decisions.yaml"))
		readme, _ := os.ReadFile(filepath.Join(cluster, "translations", "te2g", "README.md"))
		// the decisions file wraps its lines, so its words are compared without the breaks
		if got := strings.Join(strings.Fields(string(ds)), " "); !strings.Contains(got, c.want) || strings.Contains(got, "pods none") || strings.Contains(got, "Services none") {
			t.Errorf("decisions:\n%s", ds)
		}
		if !strings.Contains(string(readme), c.want+" Its nodes are in 10.0.1.10/32, 10.0.2.20/32.") {
			t.Errorf("README:\n%s", readme)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests the key tables against the cloud keys catalog, how much of it the engine recognizes, and that Kubernetes' own keys stay unowned

package capability

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// snapshot is the catalog the tables were generated from, written by scripts/catalogkeys
type snapshot struct {
	Updated string       `json:"updated"`
	Keys    []CatalogRow `json:"keys"`
}

// readSnapshot reads testdata/catalog-keys.json
func readSnapshot(t *testing.T) snapshot {
	t.Helper()
	b, err := os.ReadFile("testdata/catalog-keys.json")
	if err != nil {
		t.Fatal(err)
	}
	var s snapshot
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// covered tells if the engine recognizes a catalog row where it sits, as another platform's than the target
func covered(m *Map, r CatalogRow) bool {
	o, key := m.Sample(r)
	if o == nil {
		return false
	}
	owners := m.CatalogOwners(r)
	for _, f := range m.Findings(*o, nil) {
		if f.Key == key && slices.Contains(f.Owners, owners[0]) {
			return true
		}
	}
	return false
}

// coverage gives back the share of rows covered, the rows that arent, and the rows left out
// a row of a kind with no place in a cluster, like a cloud resource tag, is left out, theres no object for it to sit on
func coverage(m *Map, rows []CatalogRow) (float64, []CatalogRow, []CatalogRow) {
	var missed, outside []CatalogRow
	for _, r := range rows {
		if m.Locations.OutsideCluster(r.Kind) {
			outside = append(outside, r)
			continue
		}
		if !covered(m, r) {
			missed = append(missed, r)
		}
	}
	return 1 - float64(len(missed))/float64(len(rows)-len(outside)), missed, outside
}

// rowNames gives back each row as its kind and name
func rowNames(rows []CatalogRow) []string {
	var names []string
	for _, r := range rows {
		names = append(names, r.Kind+" "+r.Name)
	}
	return names
}

// TestCatalogCoverage checks the engine recognizes at least 99.5% of the catalog where each key sits
func TestCatalogCoverage(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	s := readSnapshot(t)
	got, missed, outside := coverage(m, s.Keys)
	kinds := map[string]int{}
	for _, r := range missed {
		kinds[r.Kind]++
	}
	counted := len(s.Keys) - len(outside)
	t.Logf("catalog of %s: %d of %d rows covered (%.1f%%), not covered by kind %v", s.Updated, counted-len(missed), counted, got*100, kinds)
	t.Logf("left out, no place in a cluster: %d rows %v", len(outside), rowNames(outside))
	if counted == 0 {
		t.Fatal("no catalog rows counted")
	}
	if got < 0.995 {
		t.Errorf("coverage %.1f%% is under 99.5%%", got*100)
	}
}

// TestHeldOutCoverage checks a key the tables never saw is still recognized when it has a familiar shape
// every tenth row is held out, the tables are built from the rest, and the held-out rows are measured against them
func TestHeldOutCoverage(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	s := readSnapshot(t)
	var train, held []CatalogRow
	for i, r := range s.Keys {
		if i%10 == 0 {
			held = append(held, r)
		} else {
			train = append(train, r)
		}
	}
	owned, _ := BuildKeys(train, &m.Locations)
	m.Owned = map[platform.Distribution]Owned{}
	for d, o := range owned {
		m.Owned[d] = *o
	}
	got, missed, out := coverage(m, held)
	var names []string
	for _, r := range missed {
		names = append(names, r.Platform+" "+r.Kind+" "+r.Name)
	}
	t.Logf("held out %d rows, %d counted, %.1f%% recognized from the rest, not recognized %v", len(held), len(held)-len(out), got*100, names)
	if got < 0.94 {
		t.Errorf("held-out coverage %.1f%% is under 94%%", got*100)
	}
}

// TestMissedKeysCovered checks two keys the catalog post found missed are recognized where they sit, VPC resources' SecurityGroupPolicy and AKS's bare agentpool node label
func TestMissedKeysCovered(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []CatalogRow{
		{Name: "vpcresources.k8s.aws/SecurityGroupPolicy", Platform: "EKS", Kind: "CRD kind"},
		{Name: "eks.amazonaws.com/SecurityGroupPolicy", Platform: "EKS", Kind: "CRD kind"},
		{Name: "agentpool", Platform: "AKS", Kind: "Node label"},
	} {
		if !covered(m, r) {
			t.Errorf("%s %s %s isnt recognized", r.Platform, r.Kind, r.Name)
		}
	}
}

// TestPlatformEntryKeys checks GPU taints and built-in classes are recognized only where their platform entry puts them
func TestPlatformEntryKeys(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	pod := func(tol map[string]any) Object {
		return Object{Kind: "Pod", Content: map[string]any{"spec": map[string]any{"tolerations": []any{tol}}}}
	}
	deploy := func(tol map[string]any) Object {
		return Object{Group: "apps", Kind: "Deployment", Content: map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"tolerations": []any{tol}}}}}}
	}
	class := func(provisioner, name string) Object {
		return Object{Group: "storage.k8s.io", Kind: "StorageClass", Content: map[string]any{"metadata": map[string]any{"name": name}, "provisioner": provisioner}}
	}
	for _, c := range []struct {
		name string
		o    Object
		key  string
		want []platform.Distribution
	}{
		{"GKE GPU taint", pod(map[string]any{"key": "nvidia.com/gpu", "operator": "Equal", "value": "present", "effect": "NoSchedule"}), "nvidia.com/gpu", []platform.Distribution{platform.GKE}},
		{"AKS GPU taint", pod(map[string]any{"key": "sku", "operator": "Equal", "value": "gpu", "effect": "NoSchedule"}), "sku", []platform.Distribution{platform.AKS}},
		{"any GPU taint", pod(map[string]any{"key": "nvidia.com/gpu", "operator": "Exists", "effect": "NoSchedule"}), "nvidia.com/gpu", nil},
		{"AKS default class", class("disk.csi.azure.com", "default"), "default", []platform.Distribution{platform.AKS}},
		{"other default class", class("ebs.csi.aws.com", "default"), "default", nil},
		{"EKS GPU taint", pod(map[string]any{"key": "nvidia.com/gpu", "operator": "Equal", "value": "", "effect": "NoSchedule"}), "nvidia.com/gpu", nil},
		{"GKE GPU taint, other effect", pod(map[string]any{"key": "nvidia.com/gpu", "operator": "Equal", "value": "present", "effect": "NoExecute"}), "nvidia.com/gpu", nil},
		{"local standard class", class("rancher.io/local-path", "standard"), "standard", nil},
		{"GKE standard class", class("kubernetes.io/gce-pd", "standard"), "standard", []platform.Distribution{platform.GKE}},
		{"local default class", class("rancher.io/local-path", "default"), "default", nil},
		{"GKE GPU taint in a Deployment", deploy(map[string]any{"key": "nvidia.com/gpu", "operator": "Equal", "value": "present", "effect": "NoSchedule"}), "nvidia.com/gpu", []platform.Distribution{platform.GKE}},
		{"claim for default", Object{Kind: "PersistentVolumeClaim", Content: map[string]any{"spec": map[string]any{"storageClassName": "default"}}}, "default", nil},
	} {
		var got []platform.Distribution
		for _, f := range m.Findings(c.o, nil) {
			if f.Key == c.key {
				got = f.Owners
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: owners %v, want %v", c.name, got, c.want)
		}
	}
	// the toleration's finding points at its key, under the Deployment's Pod template
	for _, f := range m.Findings(deploy(map[string]any{"key": "nvidia.com/gpu", "operator": "Equal", "value": "present", "effect": "NoSchedule"}), nil) {
		if f.Key == "nvidia.com/gpu" && f.Pointer != "/spec/template/spec/tolerations/0/key" {
			t.Errorf("pointer %q, want /spec/template/spec/tolerations/0/key", f.Pointer)
		}
	}
}

// TestKubernetesKeysUnowned checks Kubernetes' own keys, and names every platform uses, belong to no platform
func TestKubernetesKeysUnowned(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for table, names := range map[string][]string{
		"keys": {
			"kubernetes.io/hostname", "kubernetes.io/os", "topology.kubernetes.io/zone", "topology.kubernetes.io/region",
			"node.kubernetes.io/instance-type", "node-role.kubernetes.io/control-plane", "app.kubernetes.io/name",
			"service.beta.kubernetes.io/load-balancer-source-ranges", "nginx.ingress.kubernetes.io/rewrite-target",
			"kubernetes.io/ingress.class", "nvidia.com/gpu", "cert-manager.io/cluster-issuer", "argocd.argoproj.io/sync-wave",
			"volume.kubernetes.io/storage-provisioner", "pv.kubernetes.io/bound-by-controller", "kubernetes.io/pvc-protection",
			"service.kubernetes.io/topology-mode", "service.kubernetes.io/headless", "service.kubernetes.io/service-proxy-name", "service.kubernetes.io/load-balancer-cleanup",
		},
		"values": {"default", "standard", "nginx", "istio", "csi.trident.netapp.io", "rook-ceph.rbd.csi.ceph.com", "standard-ssd", "premium", "secrets-store.csi.k8s.io"},
		"groups": {"apps", "cert-manager.io", "gateway.networking.k8s.io", "argoproj.io", "monitoring.coreos.com", "secrets-store.csi.x-k8s.io"},
	} {
		for _, n := range names {
			if owners := m.tableOwners(table, n); len(owners) > 0 {
				t.Errorf("%s %s belongs to %v, it should belong to no platform", table, n, owners)
			}
		}
	}
}

// TestKeyDefaultsNameCatalogKeys checks every key a platform's keyDefaults names is one of its catalog rows, so a misspelled key never sits there unread
func TestKeyDefaultsNameCatalogKeys(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	s := readSnapshot(t)
	n := 0
	for _, pl := range m.Platforms {
		for k := range pl.Translate.KeyDefaults {
			n++
			if !slices.ContainsFunc(s.Keys, func(r CatalogRow) bool {
				return r.Name == k && slices.Contains(m.CatalogOwners(r), pl.Distribution)
			}) {
				t.Errorf("%s: keyDefaults names %s, which isnt one of its catalog keys", pl.Distribution, k)
			}
		}
	}
	if n < 9 {
		t.Errorf("%d keyDefaults, want the 9 the catalog notes found", n)
	}
	if got := m.For(platform.AKS).KeyDefault("service.beta.kubernetes.io/port_443_health-probe_request-path"); !strings.Contains(got, "/healthz") {
		t.Errorf("a filled-in template reads %q", got)
	}
}

// TestKeysFresh checks the tables under keys/ are what the generator makes from the snapshot, so no one edits them by hand
func TestKeysFresh(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	owned, _ := BuildKeys(readSnapshot(t).Keys, &m.Locations)
	for d, o := range owned {
		if !reflect.DeepEqual(*o, m.Owned[d]) {
			t.Errorf("keys/%s.yaml is stale or edited by hand, run go run ./scripts/catalogkeys <keys.json>", d)
		}
	}
}

// TestMisfitsNameCatalogKeys checks Misfits gives a reason for a catalog key no marker names
func TestMisfitsNameCatalogKeys(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	o := Object{Ref: "v1 Pod shop/web", Kind: "Pod", Content: map[string]any{
		"metadata": map[string]any{"annotations": map[string]any{"autopilot.gke.io/no-connect": "true"}},
	}}
	mf := m.Misfits([]Object{o}, platform.EKS)
	if len(mf) != 1 || !strings.Contains(strings.Join(mf[0].Reasons, " "), "autopilot.gke.io/no-connect belongs to GKE") {
		t.Errorf("Misfits = %v, want a reason naming autopilot.gke.io/no-connect as GKE's", mf)
	}
	if got := m.Misfits([]Object{o}, platform.GKE); len(got) != 0 {
		t.Errorf("on GKE itself Misfits = %v, want none", got)
	}
}

// TestSampleTolerates checks a catalog taint is sampled as a Pod's toleration of it, where a manifest holds a taint, and a taint without a value as an Exists
func TestSampleTolerates(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		want map[string]any
	}{
		{"nvidia.com/gpu=present:NoSchedule", map[string]any{"key": "nvidia.com/gpu", "operator": "Equal", "value": "present", "effect": "NoSchedule"}},
		{"node-role.eks-local.amazonaws.com/control-plane:NoSchedule", map[string]any{"key": "node-role.eks-local.amazonaws.com/control-plane", "operator": "Exists", "effect": "NoSchedule"}},
	} {
		o, key := m.Sample(CatalogRow{Name: c.name, Platform: "GKE", Kind: "Node taint"})
		if o == nil {
			t.Fatalf("%s: no sample", c.name)
		}
		tols, _ := o.Content["spec"].(map[string]any)["tolerations"].([]any)
		// checking if the sample holds just the toleration, and the key is the taint's
		if len(tols) != 1 || !reflect.DeepEqual(tols[0], c.want) || key != c.want["key"] {
			t.Errorf("%s: sample %v, key %s, want toleration %v", c.name, o.Content, key, c.want)
		}
	}
	// checking if a taint key without an effect is still sampled where a Pod asks for a node
	if o, _ := m.Sample(CatalogRow{Name: "karpenter.sh/disrupted", Platform: "Karpenter", Kind: "Node taint"}); o == nil || o.Content["spec"].(map[string]any)["tolerations"] != nil {
		t.Errorf("karpenter.sh/disrupted sampled as %v", o)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

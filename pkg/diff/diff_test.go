// tests comparing two snapshots, pairing resources, setting aside each cluster's own values, the reasons, volumes, nodes and what both sides read

package diff

import (
	"reflect"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// res builds a snapshot resource with the given manifest and provenance
func res(apiVersion, kind, ns, name, manifest string, src snapshotv1alpha1.Source, manager string) *snapshotv1alpha1.Resource {
	return &snapshotv1alpha1.Resource{ApiVersion: apiVersion, Kind: kind, Namespace: ns, Name: name, ManifestJson: manifest,
		Provenance: &snapshotv1alpha1.Provenance{Source: src, Manager: manager}}
}

// snap builds a snapshot of the named cluster with the given provider id, region and resources
func snap(name, providerID, region string, rs ...*snapshotv1alpha1.Resource) *snapshotv1alpha1.Snapshot {
	return &snapshotv1alpha1.Snapshot{
		Cluster:   &snapshotv1alpha1.Cluster{Name: name, ProviderId: providerID, Classification: &snapshotv1alpha1.Platform{Region: region}},
		Resources: rs,
	}
}

// unmanaged is the provenance source of a resource applied by hand
const unmanaged = snapshotv1alpha1.Source_SOURCE_UNMANAGED

// check that resources pair by key, platform objects are left out, sides come from the provider id, and fields split into real and cluster-only differences
func TestCompare(t *testing.T) {
	// deploy gives back the api Deployment's manifest with the given replicas, image and env value
	deploy := func(replicas, image, env string) string {
		return `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"shop"},"spec":{"replicas":` + replicas +
			`,"template":{"spec":{"containers":[{"name":"sidecar","image":"envoy:1"},{"name":"api","image":"` + image + `","env":[{"name":"QUEUE","value":"` + env + `"}]}]}}}}`
	}
	a := snap("staging", "arn:aws:eks:us-east-1:111111111111:cluster/staging", "",
		res("apps/v1", "Deployment", "shop", "api", deploy("2", "api:1.0", "arn:aws:sqs:us-east-1:111111111111:staging-jobs"), unmanaged, ""),
		res("v1", "ConfigMap", "shop", "same", `{"data":{"a":"1"}}`, unmanaged, ""),
		res("v1", "ConfigMap", "shop", "env", `{"data":{"url":"https://staging.example.com"}}`, unmanaged, ""),
		res("v1", "ConfigMap", "shop", "only-a", `{}`, unmanaged, ""),
		res("v1", "ConfigMap", "kube-system", "aws-auth", `{"data":{"x":"1"}}`, snapshotv1alpha1.Source_SOURCE_PLATFORM, "eks"),
	)
	b := snap("prod", "arn:aws:eks:eu-west-1:222222222222:cluster/prod", "",
		// containers in another order, paired by name, so only the real changes show
		res("apps/v1", "Deployment", "shop", "api",
			`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"shop"},"spec":{"replicas":4,"template":{"spec":{"containers":[`+
				`{"name":"api","image":"api:1.1","env":[{"name":"QUEUE","value":"arn:aws:sqs:eu-west-1:222222222222:prod-jobs"}]},{"name":"sidecar","image":"envoy:1"}]}}}}`,
			snapshotv1alpha1.Source_SOURCE_HELM, "shop/api"),
		res("v1", "ConfigMap", "shop", "same", `{"data":{"a":"1"}}`, unmanaged, ""),
		res("v1", "ConfigMap", "shop", "env", `{"data":{"url":"https://prod.example.com"}}`, unmanaged, ""),
		res("v1", "ConfigMap", "shop", "only-b", `{}`, snapshotv1alpha1.Source_SOURCE_ARGO_CD, "shop"),
		res("v1", "ConfigMap", "kube-system", "aws-auth", `{"data":{"x":"2"}}`, snapshotv1alpha1.Source_SOURCE_PLATFORM, "eks"),
	)
	r, err := Compare(a, b, Options{})
	if err != nil {
		t.Fatal(err)
	}
	// checking if only the ConfigMap that matches counts as identical
	if r.Identical != 1 {
		t.Errorf("identical = %d, want 1", r.Identical)
	}
	// checking if each side's platform object was left out
	if r.A.PlatformObjects != 1 || r.B.PlatformObjects != 1 {
		t.Errorf("platform objects = %d, %d; want them left out", r.A.PlatformObjects, r.B.PlatformObjects)
	}
	// checking if the account and regions were read from the provider ids
	if r.A.Account != "111111111111" || r.A.Region != "us-east-1" || r.B.Region != "eu-west-1" {
		t.Errorf("sides from the provider ID: %+v %+v", r.A, r.B)
	}
	// checking if the ConfigMap only staging has is in A only, applied by hand
	if len(r.OnlyA) != 1 || r.OnlyA[0].Key.Name != "only-a" || r.OnlyA[0].Manager != "applied by hand" {
		t.Errorf("only in A = %+v", r.OnlyA)
	}
	// checking if the ConfigMap only prod has is in B only, managed by Argo CD
	if len(r.OnlyB) != 1 || r.OnlyB[0].Key.Name != "only-b" || r.OnlyB[0].Manager != "Argo CD shop" {
		t.Errorf("only in B = %+v", r.OnlyB)
	}
	// checking if the Deployment and the env ConfigMap are the two changed
	if len(r.Changed) != 2 {
		t.Fatalf("changed = %+v", r.Changed)
	}
	byName := map[string]Change{}
	// indexing the changes by name
	for _, c := range r.Changed {
		byName[c.A.Key.Name] = c
	}

	api := byName["api"]
	var paths []string
	// collecting the paths of the Deployment's real differences
	for _, f := range api.Fields {
		paths = append(paths, f.Path)
	}
	want := []string{"spec.replicas", "spec.template.spec.containers[api].image"}
	// checking if the replicas and the api image are the real differences
	if !reflect.DeepEqual(paths, want) {
		t.Errorf("api fields = %v, want %v", paths, want)
	}
	// the queue ARN differs only in region, account and cluster name, checking if its the one env field
	if len(api.EnvFields) != 1 || api.EnvFields[0].Path != "spec.template.spec.containers[api].env[QUEUE].value" {
		t.Errorf("api env fields = %+v", api.EnvFields)
	}
	// checking if the reason says who manages it on each side
	if len(api.Reasons) != 1 || !strings.Contains(api.Reasons[0], "applied by hand in staging, Helm shop/api in prod") {
		t.Errorf("api reasons = %v", api.Reasons)
	}

	// staging.example.com against prod.example.com, only the cluster names differ, checking if the ConfigMap differs only in those
	if env := byName["env"]; !env.EnvOnly() {
		t.Errorf("env should differ only in cluster values: %+v", env.Fields)
	}
	// checking if Same sees the differences
	if r.Same() {
		t.Error("Same() with differences")
	}
	// checking if one resource differs for real and one only in the clusters' own values
	if d, e := r.Counts(); d != 1 || e != 1 {
		t.Errorf("counts = %d, %d; want 1, 1", d, e)
	}
}

// check that --map-namespace pairs namespaces with different names and leaves no differences, and without the map no namespace pairs
func TestNamespaceMap(t *testing.T) {
	a := snap("a", "", "",
		res("v1", "Namespace", "", "shop-staging", `{"metadata":{"name":"shop-staging"}}`, unmanaged, ""),
		res("v1", "ConfigMap", "shop-staging", "cfg", `{"metadata":{"name":"cfg","namespace":"shop-staging"},"data":{"host":"db.shop-staging.svc"}}`, unmanaged, ""),
	)
	b := snap("b", "", "",
		res("v1", "Namespace", "", "shop", `{"metadata":{"name":"shop"}}`, unmanaged, ""),
		res("v1", "ConfigMap", "shop", "cfg", `{"metadata":{"name":"cfg","namespace":"shop"},"data":{"host":"db.shop.svc"}}`, unmanaged, ""),
	)
	r, err := Compare(a, b, Options{NamespaceMap: map[string]string{"shop-staging": "shop"}})
	if err != nil {
		t.Fatal(err)
	}
	// checking if every resource paired
	if len(r.OnlyA)+len(r.OnlyB) != 0 {
		t.Fatalf("namespaces not paired: %+v %+v", r.OnlyA, r.OnlyB)
	}
	// checking if the mapped namespaces leave no differences
	if !r.Same() {
		t.Errorf("mapped namespaces should leave no differences: %+v", r.Changed)
	}

	// without the map, no resource pairs
	r = mustCompare(t, a, b, Options{})
	// checking if each side has its two resources to itself
	if len(r.OnlyA) != 2 || len(r.OnlyB) != 2 {
		t.Errorf("without the map: only A %d, only B %d; want 2, 2", len(r.OnlyA), len(r.OnlyB))
	}
}

// check that --map-value sets apart a value each cluster has its own of, like a registry host, so it differs only in the clusters' own values, and without it its a difference
func TestValueMap(t *testing.T) {
	a := snap("a", "", "",
		res("apps/v1", "Deployment", "shop", "web", `{"metadata":{"name":"web","namespace":"shop"},"spec":{"template":{"spec":{"containers":[{"name":"web","image":"harbor-a.acme.com/shop/web:1.4"}]}}}}`, unmanaged, ""),
	)
	b := snap("b", "", "",
		res("apps/v1", "Deployment", "shop", "web", `{"metadata":{"name":"web","namespace":"shop"},"spec":{"template":{"spec":{"containers":[{"name":"web","image":"harbor-b.acme.com/shop/web:1.4"}]}}}}`, unmanaged, ""),
	)
	// checking if the registry hosts differ without the map
	if r := mustCompare(t, a, b, Options{}); r.Same() {
		t.Errorf("without the map, the registry hosts should differ")
	}
	r := mustCompare(t, a, b, Options{ValueMap: map[string]string{"harbor-a.acme.com": "harbor-b.acme.com"}})
	// checking if the mapped registry hosts leave no differences
	if !r.Same() {
		t.Errorf("mapped registry hosts should leave no differences: %+v", r.Changed)
	}
	// checking if the Deployment differs only in the clusters' own values
	if d, e := r.Counts(); d != 0 || e != 1 {
		t.Errorf("counts = %d, %d; want 0, 1", d, e)
	}
}

// check that a Helm chart version difference is given as the reason, and the same chart points at the values or a change after install
func TestHelmChartReason(t *testing.T) {
	helm := snapshotv1alpha1.Source_SOURCE_HELM
	// mk builds a cluster named for the chart version, with the podinfo release at that version and the given replicas
	mk := func(version, replicas string) *snapshotv1alpha1.Snapshot {
		s := snap("c"+version, "", "", res("apps/v1", "Deployment", "web", "podinfo", `{"spec":{"replicas":`+replicas+`}}`, helm, "web/podinfo"))
		s.Inventory = &snapshotv1alpha1.Inventory{HelmReleases: []*snapshotv1alpha1.HelmRelease{{Namespace: "web", Name: "podinfo", Chart: "podinfo", ChartVersion: version}}}
		return s
	}
	r := mustCompare(t, mk("6.9.0", "1"), mk("6.8.0", "3"), Options{})
	// checking if the reason names both chart versions
	if len(r.Changed) != 1 || len(r.Changed[0].Reasons) != 1 || !strings.Contains(r.Changed[0].Reasons[0], "Helm chart podinfo 6.9.0 in c6.9.0, podinfo 6.8.0 in c6.8.0") {
		t.Errorf("reasons = %+v", r.Changed)
	}
	r = mustCompare(t, mk("6.9.0", "1"), mk("6.9.0", "3"), Options{LabelA: "x", LabelB: "y"})
	// checking if the same chart points at the values or a change after install, and the label given is used
	if len(r.Changed) != 1 || !strings.Contains(r.Changed[0].Reasons[0], "same Helm chart") || r.A.Label != "x" {
		t.Errorf("same chart: %+v", r)
	}
}

// check that a cluster's own values are replaced only as separate words, between non-alphanumeric boundaries, and short values are left alone
func TestSubstitutionBoundaries(t *testing.T) {
	sub := substitutions(Side{Cluster: "prod", Region: "us-east-1"}, map[string]string{"shop-staging": "shop"}, nil, false)
	// checking each string against what it should become
	for in, want := range map[string]string{
		"prod":                 "\x00\x01\x01\x01\x00",
		"production":           "production", // a longer word, not the name on its own
		"db.shop.svc":          "db.\x00\x01\x01\x01\x01\x00.svc",
		"shop-shop":            "\x00\x01\x01\x01\x01\x00-\x00\x01\x01\x01\x01\x00",
		"prod.us-east-1.x.com": "\x00\x01\x01\x01\x00.\x00\x01\x01\x00.x.com",
	} {
		// checking if apply replaces only the separate words
		if got := sub.apply(in); got != want {
			t.Errorf("apply(%q) = %q, want %q", in, got, want)
		}
	}
	// checking if a value too short to tell apart from other words, a cluster named a, is left alone
	if got := substitutions(Side{Cluster: "a"}, nil, nil, true).apply("a-b"); got != "a-b" {
		t.Errorf("short cluster name substituted: %q", got)
	}
}

// check that bound volumes differing by the default storage class show with the reason and the workloads mounting them, and HPA-scaled replicas are left out
func TestVolumesAndHPA(t *testing.T) {
	pvc := `{"apiVersion":"v1","kind":"PersistentVolumeClaim","metadata":{"name":"data","namespace":"shop"},"spec":{"resources":{"requests":{"storage":"1Gi"}}}}`
	deploy := `{"spec":{"template":{"spec":{"volumes":[{"name":"d","persistentVolumeClaim":{"claimName":"data"}}]}}}}`
	// mk builds a cluster with the claim, a db Deployment using it, a web Deployment whose replicas are set by hand or by an autoscaler, and the volume of the given class
	mk := func(name, class string, hpa bool) *snapshotv1alpha1.Snapshot {
		web := res("apps/v1", "Deployment", "shop", "web", `{"spec":{"replicas":3}}`, unmanaged, "")
		// checking if this side has an autoscaler, if so its replicas are left out with the finding normalize records
		if hpa {
			web = res("apps/v1", "Deployment", "shop", "web", `{"spec":{}}`, unmanaged, "")
			web.Findings = []*snapshotv1alpha1.Finding{{Code: "REPLICAS_FROM_HPA"}}
		}
		s := snap(name, "", "",
			res("v1", "PersistentVolumeClaim", "shop", "data", pvc, unmanaged, ""),
			res("apps/v1", "Deployment", "shop", "db", deploy, unmanaged, ""),
			web)
		s.Inventory = &snapshotv1alpha1.Inventory{Volumes: []*snapshotv1alpha1.Volume{{Namespace: "shop", Claim: "data", StorageClass: class, Capacity: "1Gi"}}}
		return s
	}
	r, err := Compare(mk("staging", "gp3", true), mk("prod", "io2", false), Options{})
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Change{}
	// indexing the changes by name
	for _, c := range r.Changed {
		byName[c.A.Key.Name] = c
	}
	data := byName["data"]
	// checking if the volume's storage class is the one difference
	if len(data.Fields) != 1 || data.Fields[0].Path != "(volume) storageClass" || data.Fields[0].A != "gp3" {
		t.Errorf("volume fields = %+v", data.Fields)
	}
	// checking if the reasons name each cluster's default class and the workload mounting the claim
	if strings.Join(data.Reasons, "; ") != "the claim names no storage class, so each cluster's default applied: gp3 in staging, io2 in prod; mounted by Deployment db" {
		t.Errorf("volume reasons = %q", data.Reasons)
	}
	web := byName["web"]
	// checking if the reason says the autoscaler is on staging only
	if len(web.Reasons) != 1 || web.Reasons[0] != "a HorizontalPodAutoscaler scales it in staging only, so its replicas are left out there" {
		t.Errorf("hpa reasons = %q", web.Reasons)
	}
	// both scaled by an HPA, the replicas are left out on both sides, so the two match
	r = mustCompare(t, mk("staging", "gp3", true), mk("prod", "gp3", true), Options{})
	// checking if the two match
	if !r.Same() {
		t.Errorf("same classes, HPA on both sides: %+v", r.Changed)
	}
}

// check that two namespaces --map-namespace pairs with the same one fail with both named
func TestNamespaceCollision(t *testing.T) {
	a := snap("a", "", "", res("v1", "ConfigMap", "shop", "cfg", `{}`, unmanaged, ""))
	b := snap("b", "", "",
		res("v1", "ConfigMap", "shop", "cfg", `{}`, unmanaged, ""),
		res("v1", "ConfigMap", "shop-prod", "cfg", `{}`, unmanaged, ""))
	_, err := Compare(a, b, Options{NamespaceMap: map[string]string{"shop": "shop-prod"}})
	// checking if the error names both namespaces
	if err == nil || !strings.Contains(err.Error(), "both namespace shop and namespace shop-prod") {
		t.Errorf("err = %v", err)
	}
}

// check that node shape differences are listed but dont count against Same, and a side without nodes is named as unknown
func TestNodes(t *testing.T) {
	a := snap("a", "", "")
	b := snap("b", "", "")
	a.Inventory = &snapshotv1alpha1.Inventory{Nodes: &snapshotv1alpha1.NodeSummary{Count: 3, InstanceTypes: map[string]int32{"m5.large": 3}, Cpu: "6", Memory: "24Gi", Pods: 87}}
	b.Inventory = &snapshotv1alpha1.Inventory{Nodes: &snapshotv1alpha1.NodeSummary{Count: 4, InstanceTypes: map[string]int32{"m5.large": 2, "m5.xlarge": 2}, Cpu: "12", Memory: "48Gi", Pods: 116}}
	r := mustCompare(t, a, b, Options{})
	got := map[string]string{}
	// collecting each node difference as a before and after
	for _, n := range r.Nodes {
		got[n.What] = n.A + " -> " + n.B
	}
	want := map[string]string{
		"nodes":              "3 -> 4",
		"instance types":     "m5.large x3 -> m5.large x2, m5.xlarge x2",
		"allocatable CPU":    "6 -> 12",
		"allocatable memory": "24.0Gi -> 48.0Gi",
		"allocatable pods":   "87 -> 116",
	}
	// checking if the node differences are the expected ones
	if !reflect.DeepEqual(got, want) {
		t.Errorf("nodes = %v, want %v", got, want)
	}
	// checking if they dont count against Same
	if !r.Same() {
		t.Error("node differences count as differences")
	}
	r = mustCompare(t, a, snap("c", "", ""), Options{})
	// checking if the side with no nodes is named as unknown
	if len(r.NodesUnknown) != 1 || r.NodesUnknown[0] != "c" {
		t.Errorf("nodes unknown = %v", r.NodesUnknown)
	}
}

// check that a side that read only some namespaces, or couldnt list a type, limits both, so no resource shows as in one side only for not having been read
func TestCompareOnlyWhatBothRead(t *testing.T) {
	full := snap("prod", "", "",
		res("v1", "ConfigMap", "stage", "a", `{}`, unmanaged, ""),
		res("v1", "ConfigMap", "prod", "b", `{}`, unmanaged, ""),
		res("rbac.authorization.k8s.io/v1", "RoleBinding", "stage", "rb", `{}`, unmanaged, ""),
		res("rbac.authorization.k8s.io/v1", "ClusterRole", "", "cr", `{}`, unmanaged, ""),
		res("v1", "Namespace", "", "stage", `{}`, unmanaged, ""))
	limited := snap("prod", "", "",
		res("v1", "ConfigMap", "stage", "a", `{}`, unmanaged, ""),
		res("v1", "Namespace", "", "stage", `{}`, unmanaged, ""))
	limited.Scope = &snapshotv1alpha1.ReadScope{Mode: "readable-namespaces", Namespaces: []string{"stage"}, Unreadable: []string{"prod"},
		Unread: []*snapshotv1alpha1.Unread{{Namespace: "stage", Group: "rbac.authorization.k8s.io", Kind: "RoleBinding"}}}
	r, err := Compare(full, limited, Options{LabelA: "then", LabelB: "now"})
	if err != nil {
		t.Fatal(err)
	}
	// checking if the two resources both read match and the rest was left out
	if !r.Same() || r.Identical != 2 {
		t.Errorf("only in A %v, only in B %v, identical %d; want the two read in both, the same", r.OnlyA, r.OnlyB, r.Identical)
	}
	notes := strings.Join(r.Limited, "\n")
	// checking each note the comparison should make
	for _, want := range []string{"now read only namespaces stage (the ones its credentials can read); not readable there: prod",
		"compared namespaces stage only, and no cluster-scoped resources", "left out where a side could not list them: RoleBinding (1)"} {
		// checking if the notes have this one
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q:\n%s", want, notes)
		}
	}
	// -n alike on both sides needs no note, checking if none is made
	a, b := snap("x", "", ""), snap("y", "", "")
	a.Scope = &snapshotv1alpha1.ReadScope{Mode: "namespaces", Namespaces: []string{"shop"}}
	b.Scope = &snapshotv1alpha1.ReadScope{Mode: "namespaces", Namespaces: []string{"shop"}}
	if r := mustCompare(t, a, b, Options{}); len(r.Limited) != 0 {
		t.Errorf("-n on both sides: %v", r.Limited)
	}
}

// check that a namespace the capture's settings excluded, an Unread entry of every kind, leaves its resources and Namespace object out of both sides
func TestCompareExcludedNamespace(t *testing.T) {
	full := snap("prod", "", "",
		res("v1", "ConfigMap", "shop", "a", `{}`, unmanaged, ""),
		res("v1", "Secret", "vault", "db", `{}`, unmanaged, ""),
		res("v1", "Namespace", "", "vault", `{}`, unmanaged, ""))
	excluded := snap("prod", "", "", res("v1", "ConfigMap", "shop", "a", `{}`, unmanaged, ""))
	excluded.Scope = &snapshotv1alpha1.ReadScope{Mode: "cluster", Unread: []*snapshotv1alpha1.Unread{{Namespace: "vault", Kind: snapshot.UnreadAllKinds}}}
	r := mustCompare(t, full, excluded, Options{})
	// checking if only the resource both read is compared
	if !r.Same() || r.Identical != 1 {
		t.Errorf("only in A %v, only in B %v, identical %d; want the excluded namespace left out", r.OnlyA, r.OnlyB, r.Identical)
	}
}

// check that an object being deleted on one side, kept in its snapshot for the cleanup suggestions, isnt a difference, like before snapshots kept it
func TestCompareSkipsDeleting(t *testing.T) {
	stuck := res("v1", "Service", "shop", "web", `{}`, unmanaged, "")
	stuck.Findings = []*snapshotv1alpha1.Finding{{Code: "BEING_DELETED"}}
	a := snap("prod", "", "", res("v1", "ConfigMap", "shop", "a", `{}`, unmanaged, ""), stuck)
	b := snap("prod", "", "", res("v1", "ConfigMap", "shop", "a", `{}`, unmanaged, ""))
	r := mustCompare(t, a, b, Options{})
	// checking if only the live object is compared
	if !r.Same() || r.Identical != 1 {
		t.Errorf("only in A %v, only in B %v, identical %d; want the deleting Service left out", r.OnlyA, r.OnlyB, r.Identical)
	}
}

// mustCompare runs Compare, failing the test on an error
func mustCompare(t *testing.T, a, b *snapshotv1alpha1.Snapshot, opts Options) Result {
	t.Helper()
	r, err := Compare(a, b, opts)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// check that comparing a full read with one limited by -n says what was left out, instead of dropping it silently
func TestCompareFullAgainstNamespaces(t *testing.T) {
	// cm builds an unmanaged ConfigMap in ns with the given name
	cm := func(ns, name string) *snapshotv1alpha1.Resource {
		return res("v1", "ConfigMap", ns, name, `{"data":{"a":"1"}}`, unmanaged, "")
	}
	crd := res("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", "widgets.example.com", `{"spec":{}}`, unmanaged, "")
	full := snap("prod", "", "", cm("shop", "app"), cm("other", "app"), crd)
	full.Scope = &snapshotv1alpha1.ReadScope{Mode: "cluster"}
	limited := snap("prod2", "", "", cm("shop", "app"))
	limited.Scope = &snapshotv1alpha1.ReadScope{Mode: "namespaces", Namespaces: []string{"shop"}}
	// comparing in both orders
	for _, order := range [][2]*snapshotv1alpha1.Snapshot{{full, limited}, {limited, full}} {
		r := mustCompare(t, order[0], order[1], Options{})
		notes := strings.Join(r.Limited, "\n")
		// checking if the notes say what was compared and how much was left out
		if !strings.Contains(notes, "compared namespaces shop only") || !strings.Contains(notes, "2 resources outside them were left out") {
			t.Errorf("%s against %s: notes %q", order[0].Cluster.Name, order[1].Cluster.Name, notes)
		}
	}
}

// check that an object naming another platform's features than its side's counts as a difference, so a migration that looks identical but wouldnt work isnt called the same
func TestWontWorkOnItsSide(t *testing.T) {
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	lb := `{"apiVersion":"v1","kind":"Service","metadata":{"name":"web-lb","namespace":"shop"},"spec":{"type":"LoadBalancer","loadBalancerClass":"eks.amazonaws.com/nlb"}}`
	a := snap("eks-prod", "", "us-east-2", res("v1", "Service", "shop", "web-lb", lb, unmanaged, ""))
	b := snap("gke-prod", "", "us-central1", res("v1", "Service", "shop", "web-lb", lb, unmanaged, ""))
	a.Cluster.Classification.Distribution, a.Cluster.Classification.Confidence = "eks", "high"
	b.Cluster.Classification.Distribution, b.Cluster.Classification.Confidence = "gke", "high"
	r, err := Compare(a, b, Options{Capability: m})
	if err != nil {
		t.Fatal(err)
	}
	// checking if the Service matches on both sides but wont work on the GKE one
	if r.Identical != 1 || len(r.WontWork) != 1 || r.WontWork[0].Side != "gke-prod" || r.Same() {
		t.Fatalf("identical %d, wont work %+v, same %v", r.Identical, r.WontWork, r.Same())
	}
	// checking if the reason names the EKS class
	if !strings.Contains(strings.Join(r.WontWork[0].Reasons, " "), "eks.amazonaws.com/nlb belongs to EKS") {
		t.Errorf("reasons %v", r.WontWork[0].Reasons)
	}
	// without a confident platform the check is skipped, checking if the two match then
	b.Cluster.Classification.Confidence = "low"
	if r, _ := Compare(a, b, Options{Capability: m}); len(r.WontWork) != 0 || !r.Same() {
		t.Errorf("checked a guessed platform: %+v", r.WontWork)
	}
}

// check that a translation's stamp, on the object or its Pod template, is no difference, and the manifest it was read from is left as it was
func TestTranslationMarkIsNoDifference(t *testing.T) {
	a := map[string]any{"metadata": map[string]any{"name": "web"}, "spec": map[string]any{"template": map[string]any{"metadata": map[string]any{"labels": map[string]any{"app": "web"}}}}}
	b := map[string]any{
		"metadata": map[string]any{"name": "web", "annotations": map[string]any{"setdrift.io/translation": "te2g"}},
		"spec":     map[string]any{"template": map[string]any{"metadata": map[string]any{"labels": map[string]any{"app": "web"}, "annotations": map[string]any{"setdrift.io/translation": "te2g"}}}},
	}
	// checking if the stamp makes no difference
	if f := Fields(WithoutTranslationMark(a), WithoutTranslationMark(b)); len(f) != 0 {
		t.Errorf("%+v", f)
	}
	// checking if the manifest still has its annotations
	if b["metadata"].(map[string]any)["annotations"] == nil {
		t.Error("the manifest itself was changed")
	}
	// another annotation beside it still counts, checking if its the one difference
	b["metadata"].(map[string]any)["annotations"].(map[string]any)["team"] = "orders"
	if f := Fields(WithoutTranslationMark(a), WithoutTranslationMark(b)); len(f) != 1 || f[0].Path != "metadata.annotations" {
		t.Errorf("%+v", f)
	}
}

// cloudSnap builds a snapshot of the named cluster on a cloud whose profile read its project or subscription and region from the nodes, as on GKE and AKS
func cloudSnap(name, provider, account, region string, rs ...*snapshotv1alpha1.Resource) *snapshotv1alpha1.Snapshot {
	s := snap(name, "", "", rs...)
	s.Inventory = &snapshotv1alpha1.Inventory{Profile: &snapshotv1alpha1.Profile{Cloud: &snapshotv1alpha1.ProfileCloud{Provider: provider, Account: account, Region: region}}}
	return s
}

// check that two clusters in different GCP projects, and two in different Azure subscriptions, diff clean: the values that name each one's project or subscription are set apart like the AWS account
func TestCompareProjectsAndSubscriptions(t *testing.T) {
	cases := []struct {
		name, provider string
		a, b           [2]string
		manifest       func(account, region string) string
	}{
		{"gcp", "gcp", [2]string{"acme-staging", "us-central1"}, [2]string{"acme-prod", "us-east1"}, func(account, region string) string {
			return `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"shop"},"spec":{"template":{"spec":{"containers":[{"name":"api","image":"` + region + `-docker.pkg.dev/` + account + `/shop/api:1.0",` +
				`"env":[{"name":"TOPIC","value":"projects/` + account + `/topics/jobs"},{"name":"SA","value":"api@` + account + `.iam.gserviceaccount.com"}]}]}}}}`
		}},
		{"azure", "azure", [2]string{"00000000-0000-0000-0000-000000000001", "eastus2"}, [2]string{"00000000-0000-0000-0000-000000000002", "westus2"}, func(account, region string) string {
			return `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"shop"},"spec":{"template":{"spec":{"containers":[{"name":"api","image":"acme.azurecr.io/shop/api:1.0",` +
				`"env":[{"name":"VAULT","value":"/subscriptions/` + account + `/resourceGroups/acme/providers/Microsoft.KeyVault/vaults/acme-` + region + `"}]}]}}}}`
		}},
	}
	for _, c := range cases {
		a := cloudSnap("staging", c.provider, c.a[0], c.a[1], res("apps/v1", "Deployment", "shop", "api", c.manifest(c.a[0], c.a[1]), unmanaged, ""))
		b := cloudSnap("prod", c.provider, c.b[0], c.b[1], res("apps/v1", "Deployment", "shop", "api", c.manifest(c.b[0], c.b[1]), unmanaged, ""))
		r, err := Compare(a, b, Options{})
		if err != nil {
			t.Fatal(err)
		}
		// checking if each side's project or subscription was read, worded by its cloud
		want := map[string]string{"gcp": "project", "azure": "subscription"}[c.provider]
		if r.A.Account != c.a[0] || r.B.Account != c.b[0] || r.A.AccountKind != want {
			t.Errorf("%s: sides %+v %+v", c.name, r.A, r.B)
		}
		// checking if the only differences are the clusters' own values, set apart, none real
		for _, ch := range r.Changed {
			if len(ch.Fields) > 0 {
				t.Errorf("%s: real differences %+v", c.name, ch.Fields)
			}
		}
	}
}

// check that identical manifests compare without a difference, changed ones still give their fields, and a manifest that doesnt parse is an error even when both sides have it
func TestCompareManifestBytes(t *testing.T) {
	same := `{"kind":"ConfigMap","data":{"log.level":"info"}}`
	a := snap("staging", "", "", res("v1", "ConfigMap", "shop", "settings", same, unmanaged, ""), res("v1", "ConfigMap", "shop", "flags", `{"data":{"a":"1"}}`, unmanaged, ""))
	b := snap("prod", "", "", res("v1", "ConfigMap", "shop", "settings", same, unmanaged, ""), res("v1", "ConfigMap", "shop", "flags", `{"data":{"a":"2"}}`, unmanaged, ""))
	r, err := Compare(a, b, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Identical != 1 || len(r.Changed) != 1 || len(r.Changed[0].Fields) != 1 || r.Changed[0].Fields[0].Path != "data.a" {
		t.Fatalf("got %d identical and changes %+v, want settings identical and flags differing in data.a", r.Identical, r.Changed)
	}
	bad := `{"kind":`
	a = snap("staging", "", "", res("v1", "ConfigMap", "shop", "settings", bad, unmanaged, ""))
	b = snap("prod", "", "", res("v1", "ConfigMap", "shop", "settings", bad, unmanaged, ""))
	if _, err := Compare(a, b, Options{}); err == nil || !strings.Contains(err.Error(), "ConfigMap shop/settings") {
		t.Fatalf("got %v, want the manifest that doesnt parse named", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

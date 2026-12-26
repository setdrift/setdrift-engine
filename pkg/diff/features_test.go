// tests pairing the features of clusters on two clouds, matched pairs, counted gaps, gaps the snapshots cant confirm and the cases left out

package diff

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/profile"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// featureSnap builds a snapshot of a cluster on a platform known with confidence, with the profile's components, by role and name
func featureSnap(name, dist string, comps ...string) *snapshotv1alpha1.Snapshot {
	s := snap(name, "", "region-1")
	s.Cluster.Classification.Distribution, s.Cluster.Classification.Confidence = dist, "high"
	p := &snapshotv1alpha1.Profile{}
	for _, c := range comps {
		role, n, _ := strings.Cut(c, ":")
		p.Components = append(p.Components, &snapshotv1alpha1.ProfileComponent{Role: role, Name: n})
	}
	s.Inventory = &snapshotv1alpha1.Inventory{Profile: p}
	return s
}

// featureMap loads the capability map with its feature table
func featureMap(t *testing.T) *capability.Map {
	t.Helper()
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// check that GKE's managed Prometheus and Azure's are a pair, shown nowhere, while the components line keeps what isnt a feature
func TestFeaturesPair(t *testing.T) {
	m := featureMap(t)
	a := featureSnap("gke-prod", "gke", "observability:gke-managed-prometheus", "dns:kube-dns")
	b := featureSnap("aks-prod", "aks", "observability:azure-managed-prometheus", "dns:coredns")
	r, err := Compare(a, b, Options{Capability: m})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.NoCounterpart) != 0 || len(r.CounterpartUnknown) != 0 || !r.Same() {
		t.Fatalf("a matched pair differs: no counterpart %+v, unknown %+v", r.NoCounterpart, r.CounterpartUnknown)
	}
	i := slices.IndexFunc(r.Profile, func(c NodeChange) bool { return c.What == "components" })
	if i < 0 || r.Profile[i].A != "dns: kube-dns" || r.Profile[i].B != "dns: coredns" {
		t.Errorf("components %+v, want only the DNS servers", r.Profile)
	}
}

// check that a mesh without its counterpart on the other cloud counts, with the target's equivalent and gaps, in either direction
func TestFeatureNoCounterpart(t *testing.T) {
	m := featureMap(t)
	a := featureSnap("aks-prod", "aks", "service-mesh:istio")
	b := featureSnap("gke-prod", "gke")
	r, err := Compare(a, b, Options{Capability: m})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.NoCounterpart) != 1 || r.Same() {
		t.Fatalf("no counterpart %+v, same %v, want Istio counted", r.NoCounterpart, r.Same())
	}
	g := r.NoCounterpart[0]
	if g.Side != "aks-prod" || g.Other != "gke-prod" || g.Platform != "gke" || g.Feature != "istio" ||
		!strings.Contains(g.Equivalent, "Cloud Service Mesh") || !slices.Equal(g.Counterparts, []string{"gke-cloud-service-mesh", "istio"}) {
		t.Errorf("gap %+v", g)
	}
	// the gaps without kinds are said, the IstioOperator one only with an IstioOperator
	if len(g.Lost) != 0 {
		t.Errorf("lost %q, want none without an IstioOperator", g.Lost)
	}
	// the other way round, GKE's Cloud Service Mesh on an EKS cluster without Istio says what to run instead
	r, _ = Compare(featureSnap("eks-prod", "eks"), featureSnap("gke-prod", "gke", "service-mesh:gke-cloud-service-mesh"), Options{Capability: m})
	if len(r.NoCounterpart) != 1 || r.NoCounterpart[0].Side != "gke-prod" || !strings.Contains(r.NoCounterpart[0].Instead, "Run Istio yourself") {
		t.Errorf("no counterpart %+v", r.NoCounterpart)
	}
	// the AKS Istio add-on without a mesh on GKE counts, and pairs with Cloud Service Mesh or Istio run yourself
	r, _ = Compare(featureSnap("aks-prod", "aks", "service-mesh:aks-istio-addon"), featureSnap("gke-prod", "gke"), Options{Capability: m})
	if len(r.NoCounterpart) != 1 || r.NoCounterpart[0].Feature != "aks-istio-addon" || !slices.Equal(r.NoCounterpart[0].Counterparts, []string{"gke-cloud-service-mesh", "istio"}) {
		t.Errorf("add-on: no counterpart %+v", r.NoCounterpart)
	}
	for _, other := range []string{"service-mesh:gke-cloud-service-mesh", "service-mesh:istio"} {
		r, _ = Compare(featureSnap("aks-prod", "aks", "service-mesh:aks-istio-addon"), featureSnap("gke-prod", "gke", other), Options{Capability: m})
		if len(r.NoCounterpart)+len(r.CounterpartUnknown) != 0 {
			t.Errorf("add-on and %s differ: %+v %+v", other, r.NoCounterpart, r.CounterpartUnknown)
		}
	}
	// application routing and GKE Gateway are a pair either way
	for _, c := range [][2]*snapshotv1alpha1.Snapshot{
		{featureSnap("aks-prod", "aks", "ingress:aks-app-routing"), featureSnap("gke-prod", "gke", "ingress:gke-gateway")},
		{featureSnap("gke-prod", "gke", "ingress:gke-gateway"), featureSnap("aks-prod", "aks", "ingress:aks-app-routing")},
	} {
		r, _ = Compare(c[0], c[1], Options{Capability: m})
		if len(r.NoCounterpart)+len(r.CounterpartUnknown) != 0 {
			t.Errorf("application routing and GKE Gateway differ: %+v %+v", r.NoCounterpart, r.CounterpartUnknown)
		}
	}
	// the managed mesh with Istio on the other side is a pair
	r, _ = Compare(featureSnap("gke-prod", "gke", "service-mesh:gke-cloud-service-mesh"), featureSnap("aks-prod", "aks", "service-mesh:istio"), Options{Capability: m})
	if len(r.NoCounterpart)+len(r.CounterpartUnknown) != 0 {
		t.Errorf("Cloud Service Mesh and Istio differ: %+v %+v", r.NoCounterpart, r.CounterpartUnknown)
	}
}

// check that a gap the snapshots cant confirm is shown and not counted, a counterpart outside the cluster, one shown only by optional objects, or a side read in part
func TestFeatureCounterpartUnknown(t *testing.T) {
	m := featureMap(t)
	for _, c := range []struct {
		name string
		a, b *snapshotv1alpha1.Snapshot
		why  string
	}{
		{"outside the cluster", featureSnap("gke-prod", "gke", "observability:gke-managed-prometheus"), featureSnap("eks-prod", "eks"), "doesn't always show"},
		{"optional objects", featureSnap("aks-prod", "aks", "ingress:aks-app-routing"), featureSnap("gke-prod", "gke"), "doesn't always show"},
		// GKE Gateway shows only through its policies, so AKS without application routing or Application Gateway for Containers isnt counted
		{"policies only", featureSnap("gke-prod", "gke", "ingress:gke-gateway"), featureSnap("aks-prod", "aks"), "doesn't always show"},
	} {
		r, err := Compare(c.a, c.b, Options{Capability: m})
		if err != nil {
			t.Fatal(err)
		}
		if len(r.NoCounterpart) != 0 || len(r.CounterpartUnknown) != 1 || !strings.Contains(r.CounterpartUnknown[0].Why, c.why) || !r.Same() {
			t.Errorf("%s: no counterpart %+v, unknown %+v", c.name, r.NoCounterpart, r.CounterpartUnknown)
		}
	}
	// a side read in only some namespaces may hold the counterpart in another
	a, b := featureSnap("aks-prod", "aks", "service-mesh:istio"), featureSnap("gke-prod", "gke")
	a.Scope = &snapshotv1alpha1.ReadScope{Mode: "namespaces", Namespaces: []string{"shop"}}
	b.Scope = &snapshotv1alpha1.ReadScope{Mode: "namespaces", Namespaces: []string{"shop"}}
	r, _ := Compare(a, b, Options{Capability: m})
	if len(r.NoCounterpart) != 0 || len(r.CounterpartUnknown) != 1 || !strings.Contains(r.CounterpartUnknown[0].Why, "only some") {
		t.Errorf("read in part: no counterpart %+v, unknown %+v, limited %q", r.NoCounterpart, r.CounterpartUnknown, r.Limited)
	}
}

// check that the AWS Load Balancer Controller against GKE names GKE's L4 load balancing among its counterparts, which isnt always seen, so the gap is shown and not counted
func TestFeatureL4Counterpart(t *testing.T) {
	m := featureMap(t)
	r, err := Compare(featureSnap("eks-prod", "eks", "load-balancer:aws-load-balancer-controller"), featureSnap("gke-prod", "gke"), Options{Capability: m})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.NoCounterpart) != 0 || len(r.CounterpartUnknown) != 1 || !r.Same() {
		t.Fatalf("no counterpart %+v, unknown %+v", r.NoCounterpart, r.CounterpartUnknown)
	}
	g := r.CounterpartUnknown[0]
	if !slices.Equal(g.Counterparts, []string{"gke-l4-load-balancing", "gke-ingress", "gke-gateway"}) || !strings.HasSuffix(g.Equivalent, "and GKE's own L4 load balancers for LoadBalancer Services") {
		t.Errorf("counterparts %v, equivalent %q", g.Counterparts, g.Equivalent)
	}
}

// profiledSnap builds a snapshot of a cluster on a platform known with confidence, its profile built from objects of the given apiVersion and kind, each named shop in namespace shop
func profiledSnap(name, dist string, kinds ...string) *snapshotv1alpha1.Snapshot {
	s := featureSnap(name, dist)
	var objs []*resource.Object
	for _, k := range kinds {
		apiVersion, kind, _ := strings.Cut(k, " ")
		objs = append(objs, resource.New(&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": apiVersion, "kind": kind, "metadata": map[string]any{"name": "shop", "namespace": "shop"},
		}}))
	}
	// invoking profile.Build and profile.AddLoadBalancers, as the pipeline does, theyre defined in pkg/profile
	s.Inventory.Profile = profile.AddLoadBalancers(profile.Build(objs), s.Cluster, profile.LoadBalancerServices(objs))
	return s
}

// check that a plain LoadBalancer Service, no class and no annotations, pairs across each two clouds with no note, on EKS with the AWS cloud provider, the AWS Load Balancer Controller or Auto Mode
// Auto Mode and the controller's webhook set a class when a Service is created, so one still naming no class is the AWS cloud provider's on any EKS cluster
func TestPlainLoadBalancerPairs(t *testing.T) {
	m := featureMap(t)
	plain := map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": map[string]any{"name": "web", "namespace": "shop"}, "spec": map[string]any{"type": "LoadBalancer"}}
	lbc := map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "aws-load-balancer-controller", "namespace": "kube-system"},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "controller", "image": "public.ecr.aws/eks/aws-load-balancer-controller:v2.13.0"}}}}}}
	nodeClass := map[string]any{"apiVersion": "eks.amazonaws.com/v1", "kind": "NodeClass", "metadata": map[string]any{"name": "default"}}
	// built takes a name, a platform and objects and gives back a snapshot with the profile the pipeline makes of them
	built := func(name, dist string, objs ...map[string]any) *snapshotv1alpha1.Snapshot {
		s := featureSnap(name, dist)
		var ros []*resource.Object
		for _, o := range objs {
			ros = append(ros, resource.New(&unstructured.Unstructured{Object: o}))
		}
		s.Inventory.Profile = profile.AddLoadBalancers(profile.Build(ros), s.Cluster, profile.LoadBalancerServices(ros))
		return s
	}
	eks := map[string]func() *snapshotv1alpha1.Snapshot{
		"standard EKS":                          func() *snapshotv1alpha1.Snapshot { return built("eks-prod", "eks", plain) },
		"EKS with the Load Balancer Controller": func() *snapshotv1alpha1.Snapshot { return built("eks-prod", "eks", plain, lbc) },
		"EKS Auto Mode":                         func() *snapshotv1alpha1.Snapshot { return built("eks-prod", "eks", plain, nodeClass) },
	}
	for name, e := range eks {
		for _, other := range []string{"aks", "gke"} {
			for _, swap := range []bool{false, true} {
				a, b := e(), built(other+"-prod", other, plain)
				if swap {
					a, b = b, a
				}
				r, err := Compare(a, b, Options{Capability: m})
				if err != nil {
					t.Fatal(err)
				}
				// going through the notes for a load balancing one, Auto Mode's node provisioning has its own
				for _, g := range append(slices.Clone(r.NoCounterpart), r.CounterpartUnknown...) {
					if f := m.Feature(g.Feature); f != nil && f.Category == "load-balancing" {
						t.Errorf("%s against %s (swapped %v): note on %s, counterparts %v", name, other, swap, g.Feature, g.Counterparts)
					}
				}
			}
		}
	}
	// checking that AKS against GKE pairs too, each serving a Service naming no class
	r, err := Compare(built("aks-prod", "aks", plain), built("gke-prod", "gke", plain), Options{Capability: m})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.NoCounterpart)+len(r.CounterpartUnknown) != 0 {
		t.Errorf("AKS against GKE: no counterpart %+v, unknown %+v", r.NoCounterpart, r.CounterpartUnknown)
	}
}

// check that the DNS zones and container registries made from the cluster pair across each two clouds, ACK's on EKS, Azure Service Operator's on AKS and Config Connector's on GKE, shown nowhere
func TestDNSAndRegistryFeaturesPair(t *testing.T) {
	m := featureMap(t)
	sides := map[string][]string{
		"eks": {"route53.services.k8s.aws/v1alpha1 HostedZone", "route53.services.k8s.aws/v1alpha1 RecordSet", "ecr.services.k8s.aws/v1alpha1 Repository"},
		"aks": {"network.azure.com/v1api20180501 DnsZone", "network.azure.com/v1api20180501 DnsZonesARecord", "containerregistry.azure.com/v1api20230701 Registry"},
		"gke": {"dns.cnrm.cloud.google.com/v1beta1 DNSManagedZone", "dns.cnrm.cloud.google.com/v1beta1 DNSRecordSet", "artifactregistry.cnrm.cloud.google.com/v1beta1 ArtifactRegistryRepository"},
	}
	for _, pair := range [][2]string{{"eks", "aks"}, {"eks", "gke"}, {"aks", "gke"}, {"gke", "eks"}} {
		a := profiledSnap(pair[0]+"-prod", pair[0], sides[pair[0]]...)
		b := profiledSnap(pair[1]+"-prod", pair[1], sides[pair[1]]...)
		r, err := Compare(a, b, Options{Capability: m})
		if err != nil {
			t.Fatal(err)
		}
		if len(r.NoCounterpart)+len(r.CounterpartUnknown) != 0 {
			t.Errorf("%s against %s: no counterpart %+v, unknown %+v", pair[0], pair[1], r.NoCounterpart, r.CounterpartUnknown)
		}
		if slices.ContainsFunc(r.Profile, func(c NodeChange) bool { return c.What == "components" }) {
			t.Errorf("%s against %s: components %+v, want the paired features left out", pair[0], pair[1], r.Profile)
		}
	}
	// a registry on one side only, against a cluster with the other cloud's DNS zone and no registry, is shown and not counted, a snapshot doesn't always show the counterpart
	r, err := Compare(profiledSnap("eks-prod", "eks", sides["eks"]...), profiledSnap("aks-prod", "aks", "network.azure.com/v1api20180501 DnsZone"), Options{Capability: m})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.NoCounterpart) != 0 || len(r.CounterpartUnknown) != 1 || r.CounterpartUnknown[0].Feature != "ack-ecr" ||
		!slices.Equal(r.CounterpartUnknown[0].Counterparts, []string{"aso-container-registry"}) {
		t.Errorf("no counterpart %+v, unknown %+v, want only ack-ecr shown", r.NoCounterpart, r.CounterpartUnknown)
	}
	// AKS's application routing add-on's ExternalDNS pairs with ExternalDNS run on EKS
	r, _ = Compare(profiledSnap("aks-prod", "aks", "approuting.kubernetes.azure.com/v1alpha1 ExternalDNS"), featureSnap("eks-prod", "eks", "dns-records:external-dns"), Options{Capability: m})
	if len(r.NoCounterpart)+len(r.CounterpartUnknown) != 0 {
		t.Errorf("app routing DNS against ExternalDNS: no counterpart %+v, unknown %+v", r.NoCounterpart, r.CounterpartUnknown)
	}
}

// check that a snapshot from a release before features were recorded, against a later one of the same cluster, shows no component that release never listed as a difference, like ACK's controllers read from kinds
func TestOldSnapshotNewComponents(t *testing.T) {
	old := featureSnap("eks-prod", "eks", "dns-records:external-dns")
	old.Producer = &snapshotv1alpha1.Producer{Version: "v0.6.1"}
	current := profiledSnap("eks-prod", "eks", "route53.services.k8s.aws/v1alpha1 HostedZone", "ecr.services.k8s.aws/v1alpha1 Repository")
	current.Inventory.Profile.Components = append(current.Inventory.Profile.Components, &snapshotv1alpha1.ProfileComponent{Role: "dns-records", Name: "external-dns"})
	for name, sides := range map[string][2]*snapshotv1alpha1.Snapshot{"old then current": {old, current}, "current then old": {current, old}} {
		r, err := Compare(sides[0], sides[1], Options{Capability: featureMap(t)})
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(r.Profile, func(c NodeChange) bool { return c.What == "components" }) {
			t.Errorf("%s: components %+v, want none", name, r.Profile)
		}
	}
	// the EKS capability for Argo CD, which v0.6.1 never listed, isnt a difference against a v0.6.1 snapshot either
	argo := featureSnap("eks-prod", "eks", "dns-records:external-dns", "gitops:eks-argo-cd-capability")
	if r, _ := Compare(old, argo, Options{Capability: featureMap(t)}); slices.ContainsFunc(r.Profile, func(c NodeChange) bool { return c.What == "components" }) {
		t.Errorf("Argo CD capability: components %+v, want none", r.Profile)
	}
	// two current snapshots still show one that runs ACK's controllers and one that doesn't
	none := featureSnap("eks-prod", "eks", "dns-records:external-dns")
	r, _ := Compare(none, current, Options{Capability: featureMap(t)})
	if !slices.ContainsFunc(r.Profile, func(c NodeChange) bool {
		return c.What == "components" && c.B == "dns-records: ack-route53, dns-records: external-dns, registry: ack-ecr"
	}) {
		t.Errorf("components %+v, want ACK's controllers on one side", r.Profile)
	}
}

// check that features arent paired on one cloud, with a guessed platform, or for a snapshot from a release before features were recorded, and the components line keeps them then
func TestFeaturesLeftOut(t *testing.T) {
	m := featureMap(t)
	guessed := featureSnap("gke-prod", "gke")
	guessed.Cluster.Classification.Confidence = "low"
	old := featureSnap("gke-prod", "gke")
	old.Producer = &snapshotv1alpha1.Producer{Version: "v0.6.1"}
	for name, b := range map[string]*snapshotv1alpha1.Snapshot{"one cloud": featureSnap("aks-dr", "aks"), "guessed": guessed, "old": old} {
		r, err := Compare(featureSnap("aks-prod", "aks", "service-mesh:istio"), b, Options{Capability: m})
		if err != nil {
			t.Fatal(err)
		}
		if len(r.NoCounterpart)+len(r.CounterpartUnknown) != 0 {
			t.Errorf("%s: paired %+v %+v", name, r.NoCounterpart, r.CounterpartUnknown)
		}
		if !slices.ContainsFunc(r.Profile, func(c NodeChange) bool { return c.What == "components" && c.A == "service-mesh: istio" }) {
			t.Errorf("%s: components %+v, want Istio kept", name, r.Profile)
		}
	}
	// a later release, its pre-releases and builds, a build past featuresSince's tag, and a build with no semantic version record them
	for _, v := range []string{"v0.7.0", "v0.6.2", "0.6.2", "v0.7.0-rc.1", "v0.7.0-3-gabc1234-dirty", "v0.6.2+build.5", "v1.0.0",
		"v0.6.1-57-g1234abc", "v0.6.1-1-gabc1234", "v0.6.1-12-gabc1234-dirty", "0.6.1-192-geacee69", "dev", ""} {
		if !recordsFeatures(&snapshotv1alpha1.Snapshot{Producer: &snapshotv1alpha1.Producer{Version: v}}) {
			t.Errorf("version %q doesn't record features", v)
		}
	}
	// featuresSince with a pre-release, build metadata or only -dirty, a build at its tag or past an earlier one, and before, record none
	for _, v := range []string{"v0.6.1", "v0.6.1-rc.1", "v0.6.1-rc.2-3-gabc1234", "v0.6.1+meta", "v0.6.1-12-gabc1234+meta", "v0.6.1-dirty", "v0.6.1-0-gabc1234",
		"v0.6.1-12-gxyz", "v0.6.0-5-gdef5678", "v0.5.9", "v0.1.0-rc.2"} {
		if recordsFeatures(&snapshotv1alpha1.Snapshot{Producer: &snapshotv1alpha1.Producer{Version: v}}) {
			t.Errorf("version %q records features", v)
		}
	}
}

// check that the profile's workload identities pair as identity features, IRSA with AKS's Workload ID webhook, and GKE's annotation counts against an EKS cluster showing neither IRSA nor Pod Identity
func TestIdentityFeaturesPair(t *testing.T) {
	m := featureMap(t)
	a := featureSnap("eks-prod", "eks")
	a.Inventory.Profile.WorkloadIdentity = []string{"IRSA"}
	b := featureSnap("aks-prod", "aks", "identity:azure-workload-identity")
	r, err := Compare(a, b, Options{Capability: m})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.NoCounterpart) != 0 || len(r.CounterpartUnknown) != 0 {
		t.Errorf("IRSA and Workload ID: no counterpart %+v, unknown %+v, want a pair", r.NoCounterpart, r.CounterpartUnknown)
	}
	g := featureSnap("gke-prod", "gke")
	g.Inventory.Profile.WorkloadIdentity = []string{"GKE Workload Identity"}
	r, err = Compare(g, featureSnap("eks-prod", "eks"), Options{Capability: m})
	if err != nil {
		t.Fatal(err)
	}
	// EKS Pod Identity isn't always seen, so the gap is shown and not counted
	if len(r.CounterpartUnknown) != 1 || r.CounterpartUnknown[0].Feature != "gke-metadata-server" || !slices.Equal(r.CounterpartUnknown[0].Counterparts, []string{"eks-irsa", "eks-pod-identity-agent"}) {
		t.Errorf("GKE Workload Identity against EKS: unknown %+v, no counterpart %+v", r.CounterpartUnknown, r.NoCounterpart)
	}
}

// check that an identity kept on the other cloud, IRSA on an AKS cluster after keep-source, is the same feature on both sides and no difference
func TestKeptIdentityPairs(t *testing.T) {
	m := featureMap(t)
	a := featureSnap("eks-prod", "eks")
	a.Inventory.Profile.WorkloadIdentity = []string{"IRSA"}
	b := featureSnap("aks-prod", "aks")
	b.Inventory.Profile.WorkloadIdentity = []string{"IRSA"}
	r, err := Compare(a, b, Options{Capability: m})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.NoCounterpart) != 0 || len(r.CounterpartUnknown) != 0 {
		t.Errorf("IRSA kept on AKS: no counterpart %+v, unknown %+v, want no difference", r.NoCounterpart, r.CounterpartUnknown)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

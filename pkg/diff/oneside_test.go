// tests pairing a class named on one side only with the class the other side's object gets, from snapshot fixtures of an EKS, a GKE and an AKS cluster as their exports save them

package diff

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// fixture reads one of the snapshots in testdata/oneside, by its cluster's name
// eks-prod names gp3, alb and service.k8s.aws/nlb, gke-dr and aks-dr name no class, each with the StorageClasses its cloud comes with
func fixture(t *testing.T, name string) *snapshotv1alpha1.Snapshot {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "oneside", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := snapshot.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// edit takes a snapshot, a kind and a name, and changes that resource's manifest with fn, or drops the resource when fn gives back nil
func edit(t *testing.T, s *snapshotv1alpha1.Snapshot, kind, name string, fn func(m map[string]any) map[string]any) {
	t.Helper()
	i := slices.IndexFunc(s.Resources, func(r *snapshotv1alpha1.Resource) bool { return r.GetKind() == kind && r.GetName() == name })
	if i < 0 {
		t.Fatalf("no %s %s", kind, name)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(s.Resources[i].GetManifestJson()), &m); err != nil {
		t.Fatal(err)
	}
	if m = fn(m); m == nil {
		s.Resources = slices.Delete(s.Resources, i, i+1)
		return
	}
	b, _ := json.Marshal(m)
	s.Resources[i].ManifestJson = string(b)
}

// markDefault sets or clears a StorageClass's or IngressClass's default annotation
func markDefault(key string, on bool) func(map[string]any) map[string]any {
	return func(m map[string]any) map[string]any {
		meta := m["metadata"].(map[string]any)
		ann, _ := meta["annotations"].(map[string]any)
		if ann == nil {
			ann = map[string]any{}
		}
		if on {
			ann[key] = "true"
		} else {
			delete(ann, key)
		}
		meta["annotations"] = ann
		return m
	}
}

// drop removes a resource
func drop(map[string]any) map[string]any { return nil }

// check that a class named on EKS and left out on GKE pairs, a claim by its bound volume's class, an Ingress as gce and a Service by GKE's L4 load balancing, either way round
func TestOneSidedClassesPaired(t *testing.T) {
	m := featureMap(t)
	eks, gke := fixture(t, "eks-prod"), fixture(t, "gke-dr")
	r := mustCompare(t, eks, gke, Options{Capability: m})
	// allEnv tells if every resource in both differs only in each cluster's own values, eks-prod's own gp3 and alb classes are only in it
	allEnv := func(r Result) bool {
		return !slices.ContainsFunc(r.Changed, func(c Change) bool { return !c.EnvOnly() })
	}
	if len(r.Changed) != 3 || !allEnv(r) {
		t.Fatalf("changed %+v", r.Changed)
	}
	for _, tc := range []struct{ kind, name, want string }{
		{"PersistentVolumeClaim", "data", StoragePaired + ", both general-ssd: gp3 in eks-prod, standard-rwo (none named, its bound volume's class) in gke-dr"},
		{"Ingress", "web", IngressClassPaired + ", counterparts: alb (the AWS Load Balancer Controller) in eks-prod, none named (GKE Ingress by default) in gke-dr"},
		{"Service", "web", LoadBalancerClassPaired + ", counterparts: service.k8s.aws/nlb (the AWS Load Balancer Controller) in eks-prod, none named (GKE's L4 load balancing for Services by default) in gke-dr"},
	} {
		if c := changeOf(t, r, tc.kind, tc.name); !c.EnvOnly() || !slices.Contains(c.Reasons, tc.want) {
			t.Errorf("%s: fields %+v, reasons %q, want %q", tc.kind, c.Fields, c.Reasons, tc.want)
		}
	}
	// the other way round
	r = mustCompare(t, gke, eks, Options{Capability: m})
	c := changeOf(t, r, "PersistentVolumeClaim", "data")
	if !allEnv(r) || !slices.Contains(c.Reasons, StoragePaired+", both general-ssd: standard-rwo (none named, its bound volume's class) in gke-dr, gp3 in eks-prod") {
		t.Errorf("reversed: changed %+v, claim reasons %q", r.Changed, c.Reasons)
	}
}

// check that a claim naming no class, with no bound volume, goes by the cluster's marked default, else the cloud's, and counts when the default is another tier or the cluster marks none
func TestOneSidedStorageDefault(t *testing.T) {
	m := featureMap(t)
	eks := fixture(t, "eks-prod")
	for _, tc := range []struct {
		name   string
		change func(s *snapshotv1alpha1.Snapshot)
		paired bool
		want   string
	}{
		{"marked default", func(*snapshotv1alpha1.Snapshot) {}, true,
			StoragePaired + ", both general-ssd: gp3 in eks-prod, standard-rwo (none named, the cluster's default class) in gke-dr"},
		{"default changed to premium-rwo", func(s *snapshotv1alpha1.Snapshot) {
			edit(t, s, "StorageClass", "standard-rwo", markDefault(defaultStorageClass, false))
			edit(t, s, "StorageClass", "premium-rwo", markDefault(defaultStorageClass, true))
		}, false, "storage tier differs: gp3 is general-ssd in eks-prod, premium-rwo (none named, the cluster's default class) is premium-ssd in gke-dr"},
		{"default by the beta annotation", func(s *snapshotv1alpha1.Snapshot) {
			edit(t, s, "StorageClass", "standard-rwo", markDefault(defaultStorageClass, false))
			edit(t, s, "StorageClass", "premium-rwo", markDefault(defaultStorageClassBeta, true))
		}, false, "storage tier differs: gp3 is general-ssd in eks-prod, premium-rwo (none named, the cluster's default class) is premium-ssd in gke-dr"},
		{"no default", func(s *snapshotv1alpha1.Snapshot) {
			edit(t, s, "StorageClass", "standard-rwo", markDefault(defaultStorageClass, false))
		}, false, "storage class gp3 named in eks-prod only, and no class is marked default in gke-dr"},
		{"two defaults", func(s *snapshotv1alpha1.Snapshot) {
			edit(t, s, "StorageClass", "premium-rwo", markDefault(defaultStorageClass, true))
		}, false, "storage class gp3 named in eks-prod only, and several classes are marked default in gke-dr"},
		{"no classes in the snapshot", func(s *snapshotv1alpha1.Snapshot) {
			for _, n := range []string{"standard-rwo", "premium-rwo", "standard"} {
				edit(t, s, "StorageClass", n, drop)
			}
		}, true, StoragePaired + ", both general-ssd: gp3 in eks-prod, standard-rwo (none named, GKE's default class) in gke-dr"},
	} {
		gke := fixture(t, "gke-dr")
		gke.Inventory.Volumes = nil
		tc.change(gke)
		r := mustCompare(t, eks, gke, Options{Capability: m})
		c := changeOf(t, r, "PersistentVolumeClaim", "data")
		if c.EnvOnly() != tc.paired || !slices.Contains(c.Reasons, tc.want) {
			t.Errorf("%s: fields %+v, reasons %q, want %q", tc.name, c.Fields, c.Reasons, tc.want)
		}
	}
	// EKS marks no class default, so a GKE claim's class against an EKS claim naming none counts, read from the cluster's classes or from EKS's
	gke := fixture(t, "gke-dr")
	edit(t, gke, "PersistentVolumeClaim", "data", func(m map[string]any) map[string]any {
		m["spec"].(map[string]any)["storageClassName"] = "standard-rwo"
		return m
	})
	e := fixture(t, "eks-prod")
	e.Inventory.Volumes = nil
	edit(t, e, "PersistentVolumeClaim", "data", func(m map[string]any) map[string]any {
		delete(m["spec"].(map[string]any), "storageClassName")
		return m
	})
	c := changeOf(t, mustCompare(t, gke, e, Options{Capability: m}), "PersistentVolumeClaim", "data")
	if c.EnvOnly() || !slices.Contains(c.Reasons, "storage class standard-rwo named in gke-dr only, and no class is marked default in eks-prod") {
		t.Errorf("eks: fields %+v, reasons %q", c.Fields, c.Reasons)
	}
	edit(t, e, "StorageClass", "gp2", drop)
	edit(t, e, "StorageClass", "gp3", drop)
	c = changeOf(t, mustCompare(t, gke, e, Options{Capability: m}), "PersistentVolumeClaim", "data")
	if c.EnvOnly() || !slices.Contains(c.Reasons, "storage class standard-rwo named in gke-dr only, and EKS marks no class default") {
		t.Errorf("eks without classes: fields %+v, reasons %q", c.Fields, c.Reasons)
	}
	// a StatefulSet's claim template naming no class goes by the cluster's default too
	r := mustCompare(t, identitySnap("eks-prod", "eks", statefulSet("gp3")), identitySnap("gke-dr", "gke", statefulSet("")), Options{Capability: m})
	if c := changeOf(t, r, "StatefulSet", "db"); !c.EnvOnly() || !hasReason(c, StoragePaired+", both general-ssd: gp3 in eks-prod, standard-rwo (none named, GKE's default class) in gke-dr") {
		t.Errorf("template: fields %+v, reasons %q", c.Fields, c.Reasons)
	}
}

// check that an Ingress naming no class still counts its exposure, by the class its taken as, and counts when the cluster's default IngressClass isnt a counterpart
func TestOneSidedIngress(t *testing.T) {
	m := featureMap(t)
	// the AWS controller's Ingress without a scheme is internal, GKE's naming none is public, as gce
	eks := fixture(t, "eks-prod")
	edit(t, eks, "Ingress", "web", func(m map[string]any) map[string]any {
		delete(m["metadata"].(map[string]any), "annotations")
		return m
	})
	r := mustCompare(t, eks, fixture(t, "gke-dr"), Options{Capability: m})
	c := changeOf(t, r, "Ingress", "web")
	want := "load balancer exposure differs: internal in eks-prod (no scheme set, the AWS Load Balancer Controller's default (its --default-load-balancer-scheme flag isn't in an export, taken as internal)), external in gke-dr (no class, which GKE's own controller serves)"
	if c.EnvOnly() || len(c.Fields) != 1 || c.Fields[0].Path != "(load balancer) exposure" || !slices.Contains(c.Reasons, want) {
		t.Errorf("exposure: fields %+v, reasons %q, want %q", c.Fields, c.Reasons, want)
	}
	// a GKE cluster marking a self-managed IngressClass default, which no row serves, counts the class
	gke := fixture(t, "gke-dr")
	gke.Resources = append(gke.Resources, res("networking.k8s.io/v1", "IngressClass", "", "nginx",
		`{"apiVersion":"networking.k8s.io/v1","kind":"IngressClass","metadata":{"annotations":{"ingressclass.kubernetes.io/is-default-class":"true"},"name":"nginx"},"spec":{"controller":"k8s.io/ingress-nginx"}}`, unmanaged, ""))
	c = changeOf(t, mustCompare(t, fixture(t, "eks-prod"), gke, Options{Capability: m}), "Ingress", "web")
	if c.EnvOnly() || hasReason(c, IngressClassPaired) || !slices.ContainsFunc(c.Fields, func(f Field) bool { return f.Path == "spec.ingressClassName" }) {
		t.Errorf("default nginx: fields %+v, reasons %q", c.Fields, c.Reasons)
	}
	// an EKS cluster marking alb default pairs with a GKE Ingress naming gce, by the annotation
	e := fixture(t, "eks-prod")
	edit(t, e, "IngressClass", "alb", markDefault(defaultIngressClass, true))
	edit(t, e, "Ingress", "web", func(m map[string]any) map[string]any {
		delete(m["spec"].(map[string]any), "ingressClassName")
		return m
	})
	g := fixture(t, "gke-dr")
	edit(t, g, "Ingress", "web", func(m map[string]any) map[string]any {
		m["metadata"].(map[string]any)["annotations"] = map[string]any{"kubernetes.io/ingress.class": "gce"}
		return m
	})
	c = changeOf(t, mustCompare(t, e, g, Options{Capability: m}), "Ingress", "web")
	want = IngressClassPaired + ", counterparts: none named (the cluster's default IngressClass alb, the AWS Load Balancer Controller) in eks-prod, gce (GKE Ingress) in gke-dr"
	if !c.EnvOnly() || !slices.Contains(c.Reasons, want) {
		t.Errorf("default alb: fields %+v, reasons %q, want %q", c.Fields, c.Reasons, want)
	}
}

// check that an AKS Ingress naming no class, which no row serves, still counts, and nothing pairs when a platform isnt known with confidence
func TestOneSidedNotPaired(t *testing.T) {
	m := featureMap(t)
	r := mustCompare(t, fixture(t, "eks-prod"), fixture(t, "aks-dr"), Options{Capability: m})
	if c := changeOf(t, r, "Ingress", "web"); c.EnvOnly() || hasReason(c, IngressClassPaired) {
		t.Errorf("aks Ingress: fields %+v, reasons %q", c.Fields, c.Reasons)
	}
	// the claim pairs, AKS marks managed-csi default and the claim has no bound volume
	if c := changeOf(t, r, "PersistentVolumeClaim", "data"); !c.EnvOnly() || !slices.Contains(c.Reasons, StoragePaired+", both general-ssd: gp3 in eks-prod, managed-csi (none named, the cluster's default class) in aks-dr") {
		t.Errorf("aks claim: fields %+v, reasons %q", c.Fields, c.Reasons)
	}
	// a GKE side whose platform is a low-confidence guess pairs nothing
	gke := fixture(t, "gke-dr")
	gke.Cluster.Classification.Confidence = "low"
	r = mustCompare(t, fixture(t, "eks-prod"), gke, Options{Capability: m})
	for _, k := range [][2]string{{"PersistentVolumeClaim", "data"}, {"Ingress", "web"}, {"Service", "web"}} {
		if c := changeOf(t, r, k[0], k[1]); c.EnvOnly() || len(c.Reasons) != 0 {
			t.Errorf("low confidence %s: fields %+v, reasons %q", k[0], c.Fields, c.Reasons)
		}
	}
}

// check that an AKS Service naming no class pairs with a counterpart's class by the Azure Standard Load Balancer, either way round, and that its exposure still counts by AKS's internal annotation
func TestOneSidedAKSService(t *testing.T) {
	m := featureMap(t)
	eks, aks := fixture(t, "eks-prod"), fixture(t, "aks-dr")
	const byDefault = "none named (AKS's Azure Standard Load Balancer for Services by default) in aks-dr"
	c := changeOf(t, mustCompare(t, eks, aks, Options{Capability: m}), "Service", "web")
	want := LoadBalancerClassPaired + ", counterparts: service.k8s.aws/nlb (the AWS Load Balancer Controller) in eks-prod, " + byDefault
	if !c.EnvOnly() || !slices.Contains(c.Reasons, want) {
		t.Errorf("eks to aks: fields %+v, reasons %q, want %q", c.Fields, c.Reasons, want)
	}
	c = changeOf(t, mustCompare(t, aks, eks, Options{Capability: m}), "Service", "web")
	want = LoadBalancerClassPaired + ", counterparts: " + byDefault + ", service.k8s.aws/nlb (the AWS Load Balancer Controller) in eks-prod"
	if !c.EnvOnly() || !slices.Contains(c.Reasons, want) {
		t.Errorf("aks to eks: fields %+v, reasons %q, want %q", c.Fields, c.Reasons, want)
	}
	// an internal NLB against an AKS Service without the internal annotation, public by AKS's default, counts
	e := fixture(t, "eks-prod")
	edit(t, e, "Service", "web", func(m map[string]any) map[string]any {
		m["metadata"].(map[string]any)["annotations"].(map[string]any)["service.beta.kubernetes.io/aws-load-balancer-scheme"] = "internal"
		return m
	})
	c = changeOf(t, mustCompare(t, e, aks, Options{Capability: m}), "Service", "web")
	want = "load balancer exposure differs: internal in eks-prod (service.beta.kubernetes.io/aws-load-balancer-scheme: internal), external in aks-dr (AKS's default)"
	if c.EnvOnly() || !slices.Contains(c.Reasons, want) {
		t.Errorf("exposure: fields %+v, reasons %q, want %q", c.Fields, c.Reasons, want)
	}
	// aks-dr's api Service is internal by azure-load-balancer-internal, it pairs with GKE's internal class and counts against its external one
	for _, tc := range []struct {
		class, internal string
		paired          bool
		want            string
	}{
		{"networking.gke.io/l4-regional-internal", "true", true,
			LoadBalancerClassPaired + ", counterparts: none named (AKS's Azure Standard Load Balancer for Services by default) in aks-dr, networking.gke.io/l4-regional-internal (GKE's L4 load balancing for Services) in gke-dr"},
		{"networking.gke.io/l4-regional-external", "true", false,
			"load balancer exposure differs: internal in aks-dr (service.beta.kubernetes.io/azure-load-balancer-internal: true), external in gke-dr (the default of GKE's class networking.gke.io/l4-regional-external)"},
		// a value AKS doesnt know cant be read, so it counts rather than being guessed public
		{"networking.gke.io/l4-regional-internal", "yes", false,
			"load balancer exposure differs: unknown in aks-dr (service.beta.kubernetes.io/azure-load-balancer-internal: yes), internal in gke-dr (the default of GKE's class networking.gke.io/l4-regional-internal)"},
	} {
		a := fixture(t, "aks-dr")
		edit(t, a, "Service", "api", func(m map[string]any) map[string]any {
			m["metadata"].(map[string]any)["annotations"].(map[string]any)["service.beta.kubernetes.io/azure-load-balancer-internal"] = tc.internal
			return m
		})
		g := fixture(t, "gke-dr")
		g.Resources = append(g.Resources, res("v1", "Service", "shop", "api",
			`{"apiVersion":"v1","kind":"Service","metadata":{"name":"api","namespace":"shop"},"spec":{"loadBalancerClass":"`+tc.class+`","ports":[{"port":8080}],"selector":{"app":"api"},"type":"LoadBalancer"}}`, unmanaged, ""))
		c := changeOf(t, mustCompare(t, a, g, Options{Capability: m}), "Service", "api")
		if c.EnvOnly() != tc.paired || !slices.ContainsFunc(c.Reasons, func(r string) bool { return strings.HasPrefix(r, tc.want) }) {
			t.Errorf("%s, internal %s: fields %+v, reasons %q, want %q", tc.class, tc.internal, c.Fields, c.Reasons, tc.want)
		}
	}
}

// exposureDiffers tells if a change counts the load balancer's exposure as differing, by its field or its reason
func exposureDiffers(c Change) bool {
	return slices.ContainsFunc(c.Fields, func(f Field) bool { return f.Path == "(load balancer) exposure" }) || slices.ContainsFunc(c.Reasons, func(r string) bool { return strings.HasPrefix(r, "load balancer exposure differs") })
}

// check that a load balancer whose exposure can't be read on either side is an exposure difference when the sides read it from different keys, unknown against unknown can hide a change
// and isn't one when both carry the same class and the same exposure keys and values
func TestUnknownExposureBothSides(t *testing.T) {
	m := featureMap(t)
	cases := []struct {
		name    string
		aks     string
		gke     string
		differs bool
	}{
		{"different keys", `{"service.beta.kubernetes.io/azure-load-balancer-internal":"yes"}`, `{"networking.gke.io/load-balancer-type":"Regional"}`, true},
		{"same keys and values", `{"service.beta.kubernetes.io/azure-load-balancer-internal":"yes","networking.gke.io/load-balancer-type":"Regional"}`, `{"service.beta.kubernetes.io/azure-load-balancer-internal":"yes","networking.gke.io/load-balancer-type":"Regional"}`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := fixture(t, "aks-dr")
			edit(t, a, "Service", "api", func(m map[string]any) map[string]any {
				var ann map[string]any
				if err := json.Unmarshal([]byte(c.aks), &ann); err != nil {
					t.Fatal(err)
				}
				m["metadata"].(map[string]any)["annotations"] = ann
				return m
			})
			g := fixture(t, "gke-dr")
			g.Resources = append(g.Resources, res("v1", "Service", "shop", "api",
				`{"apiVersion":"v1","kind":"Service","metadata":{"name":"api","namespace":"shop","annotations":`+c.gke+`},"spec":{"ports":[{"port":8080}],"selector":{"app":"api"},"type":"LoadBalancer"}}`, unmanaged, ""))
			r := mustCompare(t, a, g, Options{Capability: m})
			i := slices.IndexFunc(r.Changed, func(x Change) bool { return x.A.Key.Kind == "Service" && x.A.Key.Name == "api" })
			if got := i >= 0 && exposureDiffers(r.Changed[i]); got != c.differs {
				t.Errorf("exposure differs %t, want %t: %+v", got, c.differs, r.Changed)
			}
		})
	}
}

// check that an EKS Service of the Load Balancer Controller's class with the legacy internal key True, against an AKS one with Azure's internal key True, is an exposure difference
// both read unknown, True matches neither key as written, but the controller and AKS may build them differently
func TestUnknownExposureEKSAgainstAKS(t *testing.T) {
	m := featureMap(t)
	eks := identitySnap("eks-prod", "eks", service(`{"service.beta.kubernetes.io/aws-load-balancer-internal":"True"}`, "service.k8s.aws/nlb"))
	aks := identitySnap("aks-dr", "aks", service(`{"service.beta.kubernetes.io/azure-load-balancer-internal":"True"}`, ""))
	c := changeOf(t, mustCompare(t, eks, aks, Options{Capability: m}), "Service", "web")
	if !exposureDiffers(c) {
		t.Errorf("fields %+v, reasons %q, want an exposure difference", c.Fields, c.Reasons)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

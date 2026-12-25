// tests pairing the workload identity of clusters on two clouds, bound on both sides, on one side only, by EKS Pod Identity, and Azure's pod label

package diff

import (
	"slices"
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the identity annotation each cloud's test ServiceAccount carries
const (
	irsa  = `{"eks.amazonaws.com/role-arn":"arn:aws:iam::111122223333:role/orders"}`
	gkeWI = `{"iam.gke.io/gcp-service-account":"orders@example-project.iam.gserviceaccount.com"}`
	azWI  = `{"azure.workload.identity/client-id":"00000000-0000-0000-0000-000000000001"}`
)

// account gives back shop/orders as a ServiceAccount resource, with the annotations given, none when empty
func account(annotations string) *snapshotv1alpha1.Resource {
	m := `{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"labels":{"app":"orders"},"name":"orders","namespace":"shop"}}`
	// checking if it has annotations, if so theyre set
	if annotations != "" {
		m = `{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"annotations":` + annotations + `,"labels":{"app":"orders"},"name":"orders","namespace":"shop"}}`
	}
	return res("v1", "ServiceAccount", "shop", "orders", m, unmanaged, "")
}

// identitySnap builds a snapshot of a cluster on a platform known with confidence, with the given resources
func identitySnap(name, dist string, rs ...*snapshotv1alpha1.Resource) *snapshotv1alpha1.Snapshot {
	s := featureSnap(name, dist)
	s.Resources = rs
	return s
}

// changeOf gives back the change on a resource of the kind and name, failing when theres none
func changeOf(t *testing.T, r Result, kind, name string) Change {
	t.Helper()
	i := slices.IndexFunc(r.Changed, func(c Change) bool { return c.A.Key.Kind == kind && c.A.Key.Name == name })
	if i < 0 {
		t.Fatalf("no change on %s %s: %+v", kind, name, r.Changed)
	}
	return r.Changed[i]
}

// check that a ServiceAccount bound on both sides, each the way its own cloud names an identity, is paired, for every pair of clouds and either way round
func TestIdentityBoundOnBothSides(t *testing.T) {
	m := featureMap(t)
	sides := map[string]string{"eks": irsa, "gke": gkeWI, "aks": azWI}
	for _, pair := range [][2]string{{"eks", "gke"}, {"gke", "eks"}, {"eks", "aks"}, {"aks", "gke"}} {
		a := identitySnap(pair[0]+"-prod", pair[0], account(sides[pair[0]]))
		b := identitySnap(pair[1]+"-prod", pair[1], account(sides[pair[1]]))
		r := mustCompare(t, a, b, Options{Capability: m})
		c := changeOf(t, r, "ServiceAccount", "orders")
		if !c.EnvOnly() || len(c.EnvFields) != 2 || !r.Same() {
			t.Errorf("%s vs %s: fields %+v, env %+v, want both annotations set apart", pair[0], pair[1], c.Fields, c.EnvFields)
		}
		if !slices.ContainsFunc(c.Reasons, func(s string) bool { return strings.HasPrefix(s, IdentityPaired+": ") }) {
			t.Errorf("%s vs %s: reasons %q", pair[0], pair[1], c.Reasons)
		}
	}
}

// check that a ServiceAccount bound on one side only stays a difference, with the side that binds it said
func TestIdentityBoundOnOneSide(t *testing.T) {
	m := featureMap(t)
	a := identitySnap("eks-prod", "eks", account(irsa))
	b := identitySnap("gke-prod", "gke", account(`{"team":"shop"}`))
	r := mustCompare(t, a, b, Options{Capability: m})
	c := changeOf(t, r, "ServiceAccount", "orders")
	if c.EnvOnly() || r.Same() || !slices.ContainsFunc(c.Fields, func(f Field) bool { return f.Path == `metadata.annotations["eks.amazonaws.com/role-arn"]` }) {
		t.Fatalf("fields %+v, want the IRSA annotation counted", c.Fields)
	}
	want := "identity bound in eks-prod only (IRSA), gke-prod binds none, though its snapshot didn't read Google Cloud (--cloud), so a role GKE grants it directly can't be seen"
	if !slices.Contains(c.Reasons, want) {
		t.Errorf("reasons %q, want %q", c.Reasons, want)
	}
	// with the GKE side's cloud read and no direct grant, the reason doesnt hedge
	b.Inventory.Gcp = &snapshotv1alpha1.GcpInventory{}
	c = changeOf(t, mustCompare(t, a, b, Options{Capability: m}), "ServiceAccount", "orders")
	if !slices.Contains(c.Reasons, "identity bound in eks-prod only (IRSA), gke-prod binds none") {
		t.Errorf("reasons %q", c.Reasons)
	}
	// a whole annotations map on one side only, the Azure identity and its tenant, counts too
	a = identitySnap("aks-prod", "aks", account(`{"azure.workload.identity/client-id":"x","azure.workload.identity/tenant-id":"y"}`))
	b = identitySnap("eks-prod", "eks", account(""))
	r = mustCompare(t, a, b, Options{Capability: m})
	c = changeOf(t, r, "ServiceAccount", "orders")
	if c.EnvOnly() || r.Same() || !slices.ContainsFunc(c.Reasons, func(s string) bool {
		return strings.HasPrefix(s, "identity bound in aks-prod only (Azure Workload Identity), eks-prod binds none, though")
	}) {
		t.Errorf("fields %+v, reasons %q", c.Fields, c.Reasons)
	}
}

// check that an EKS Pod Identity association binds a ServiceAccount with no annotation, so it pairs with the other side's, when the snapshot read AWS
func TestIdentityPodIdentity(t *testing.T) {
	m := featureMap(t)
	a := identitySnap("eks-prod", "eks", account(""))
	a.Inventory.Aws = &snapshotv1alpha1.AwsInventory{PodIdentityAssociations: []*snapshotv1alpha1.PodIdentityAssociation{{Namespace: "shop", ServiceAccount: "orders", RoleArn: "arn:aws:iam::111122223333:role/orders"}}}
	b := identitySnap("gke-prod", "gke", account(gkeWI))
	r := mustCompare(t, a, b, Options{Capability: m})
	c := changeOf(t, r, "ServiceAccount", "orders")
	want := IdentityPaired + ": EKS Pod Identity in eks-prod, GKE Workload Identity in gke-prod"
	if !c.EnvOnly() || !r.Same() || !slices.Contains(c.Reasons, want) {
		t.Fatalf("fields %+v, reasons %q, want %q", c.Fields, c.Reasons, want)
	}
	// without the association the GKE binding counts, and the reason says the EKS one can't be seen
	a.Inventory.Aws = nil
	c = changeOf(t, mustCompare(t, a, b, Options{Capability: m}), "ServiceAccount", "orders")
	if c.EnvOnly() || !slices.Contains(c.Reasons, "identity bound in gke-prod only (GKE Workload Identity), eks-prod binds none, though its snapshot didn't read AWS (--cloud), so an EKS Pod Identity association can't be seen") {
		t.Errorf("fields %+v, reasons %q", c.Fields, c.Reasons)
	}
}

// check that Azure's pod label on a workload pairs when the ServiceAccount it runs as is bound on both sides, and counts when it isnt
func TestIdentityPodLabel(t *testing.T) {
	m := featureMap(t)
	// deploy gives back the orders Deployment, running as sa, with the pod label when azure is set
	deploy := func(sa string, azure bool) *snapshotv1alpha1.Resource {
		labels := `{"app":"orders"}`
		if azure {
			labels = `{"app":"orders","azure.workload.identity/use":"true"}`
		}
		return res("apps/v1", "Deployment", "shop", "orders", `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"orders","namespace":"shop"},"spec":{"template":{"metadata":{"labels":`+labels+
			`},"spec":{"serviceAccountName":"`+sa+`","containers":[{"name":"orders","image":"orders:1"}]}}}}`, unmanaged, "")
	}
	a := identitySnap("aks-prod", "aks", account(azWI), deploy("orders", true))
	b := identitySnap("eks-prod", "eks", account(irsa), deploy("orders", false))
	r := mustCompare(t, a, b, Options{Capability: m})
	c := changeOf(t, r, "Deployment", "orders")
	want := IdentityPaired + " for ServiceAccount orders: Azure Workload Identity in aks-prod, IRSA in eks-prod"
	if !c.EnvOnly() || !r.Same() || !slices.Contains(c.Reasons, want) {
		t.Fatalf("fields %+v, reasons %q, want %q", c.Fields, c.Reasons, want)
	}
	// the EKS side's ServiceAccount unbound, the label and the AKS annotation both count
	b = identitySnap("eks-prod", "eks", account(`{"team":"shop"}`), deploy("orders", false))
	b.Inventory.Aws = &snapshotv1alpha1.AwsInventory{}
	r = mustCompare(t, a, b, Options{Capability: m})
	c = changeOf(t, r, "Deployment", "orders")
	if c.EnvOnly() || r.Same() || !slices.Contains(c.Reasons, "identity bound in aks-prod only for ServiceAccount orders (Azure Workload Identity), eks-prod binds none") {
		t.Errorf("fields %+v, reasons %q", c.Fields, c.Reasons)
	}
	// running as the default ServiceAccount, which neither side binds, the label is a difference like any other
	a = identitySnap("aks-prod", "aks", deploy("", true))
	b = identitySnap("eks-prod", "eks", deploy("", false))
	c = changeOf(t, mustCompare(t, a, b, Options{Capability: m}), "Deployment", "orders")
	if c.EnvOnly() || len(c.Reasons) != 0 {
		t.Errorf("fields %+v, reasons %q", c.Fields, c.Reasons)
	}
}

// check that nothing pairs on one cloud, without the capability map, or through a translation, so the identity annotations stay differences
func TestIdentityNotPaired(t *testing.T) {
	m := featureMap(t)
	other := `{"eks.amazonaws.com/role-arn":"arn:aws:iam::111122223333:role/payments"}`
	r := mustCompare(t, identitySnap("east", "eks", account(irsa)), identitySnap("west", "eks", account(other)), Options{Capability: m})
	if c := changeOf(t, r, "ServiceAccount", "orders"); c.EnvOnly() || len(c.Reasons) != 0 {
		t.Errorf("one cloud: fields %+v, reasons %q", c.Fields, c.Reasons)
	}
	r = mustCompare(t, identitySnap("eks-prod", "eks", account(irsa)), identitySnap("gke-prod", "gke", account(gkeWI)), Options{})
	if c := changeOf(t, r, "ServiceAccount", "orders"); c.EnvOnly() {
		t.Errorf("no map: fields %+v", c.Fields)
	}
	// through a translation, its decisions sort the identity, so nothing pairs here
	r = mustCompare(t, identitySnap("eks-prod", "eks", account(irsa)), identitySnap("gke-prod", "gke", account(gkeWI)), Options{Capability: m, Translated: true})
	if c := changeOf(t, r, "ServiceAccount", "orders"); c.EnvOnly() || len(c.Reasons) != 0 {
		t.Errorf("translated: fields %+v, reasons %q", c.Fields, c.Reasons)
	}
}

// check that a ServiceAccount an EKS Pod Identity association binds, the same on the other side with no binding, counts, with a field of its own since the manifests match
func TestIdentityHeldBinding(t *testing.T) {
	m := featureMap(t)
	assoc := &snapshotv1alpha1.AwsInventory{PodIdentityAssociations: []*snapshotv1alpha1.PodIdentityAssociation{{Namespace: "shop", ServiceAccount: "orders", RoleArn: "arn:aws:iam::111122223333:role/orders"}}}
	a := identitySnap("eks-prod", "eks", account(""))
	a.Inventory.Aws = assoc
	b := identitySnap("aks-prod", "aks", account(""))
	r := mustCompare(t, a, b, Options{Capability: m})
	c := changeOf(t, r, "ServiceAccount", "orders")
	if r.Same() || len(c.Fields) != 1 || c.Fields[0].Path != "(identity) binding" || c.Fields[0].A != EKSPodIdentity || c.Fields[0].B != nil ||
		!slices.Contains(c.Reasons, "identity bound in eks-prod only (EKS Pod Identity), aks-prod binds none") {
		t.Fatalf("fields %+v, reasons %q", c.Fields, c.Reasons)
	}
	// the other way round, on the second side, and against GKE whose snapshot didnt read Google Cloud, which the reason says
	r = mustCompare(t, identitySnap("gke-prod", "gke", account("")), a, Options{Capability: m})
	c = changeOf(t, r, "ServiceAccount", "orders")
	if len(c.Fields) != 1 || c.Fields[0].A != nil || c.Fields[0].B != EKSPodIdentity ||
		!slices.Contains(c.Reasons, "identity bound in eks-prod only (EKS Pod Identity), gke-prod binds none, though its snapshot didn't read Google Cloud (--cloud), so a role GKE grants it directly can't be seen") {
		t.Errorf("fields %+v, reasons %q", c.Fields, c.Reasons)
	}
	// without AWS read, the association cant be seen, so the two match
	a.Inventory.Aws = nil
	if r := mustCompare(t, a, b, Options{Capability: m}); r.Identical != 1 || len(r.Changed) != 0 {
		t.Errorf("identical %d, changed %+v", r.Identical, r.Changed)
	}
	// on one cloud nothing is said, both name it the same way
	a.Inventory.Aws = assoc
	if r := mustCompare(t, a, identitySnap("eks-dr", "eks", account("")), Options{Capability: m}); r.Identical != 1 {
		t.Errorf("one cloud: changed %+v", r.Changed)
	}
}

// check that the annotations tuning an IRSA identity pair only when the role-arn annotation does, and count with a Pod Identity association instead
func TestIdentityTuningAnnotations(t *testing.T) {
	m := featureMap(t)
	tuned := `{"eks.amazonaws.com/role-arn":"arn:aws:iam::111122223333:role/orders","eks.amazonaws.com/sts-regional-endpoints":"true","eks.amazonaws.com/token-expiration":"86400","eks.amazonaws.com/audience":"sts.amazonaws.com"}`
	r := mustCompare(t, identitySnap("eks-prod", "eks", account(tuned)), identitySnap("gke-prod", "gke", account(gkeWI)), Options{Capability: m})
	if c := changeOf(t, r, "ServiceAccount", "orders"); !c.EnvOnly() || len(c.EnvFields) != 5 || !r.Same() {
		t.Errorf("fields %+v, env %+v, want all four EKS annotations and GKE's set apart", c.Fields, c.EnvFields)
	}
	// bound by Pod Identity, the token expiration means nothing, so it counts
	a := identitySnap("eks-prod", "eks", account(`{"eks.amazonaws.com/token-expiration":"86400"}`))
	a.Inventory.Aws = &snapshotv1alpha1.AwsInventory{PodIdentityAssociations: []*snapshotv1alpha1.PodIdentityAssociation{{Namespace: "shop", ServiceAccount: "orders", RoleArn: "arn:aws:iam::111122223333:role/orders"}}}
	r = mustCompare(t, a, identitySnap("gke-prod", "gke", account(gkeWI)), Options{Capability: m})
	c := changeOf(t, r, "ServiceAccount", "orders")
	if r.Same() || !slices.ContainsFunc(c.Fields, func(f Field) bool { return f.Path == `metadata.annotations["eks.amazonaws.com/token-expiration"]` }) ||
		!slices.ContainsFunc(c.EnvFields, func(f Field) bool { return f.Path == `metadata.annotations["iam.gke.io/gcp-service-account"]` }) {
		t.Errorf("fields %+v, env %+v", c.Fields, c.EnvFields)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests how a decision remembers the object it was made on, so a choice carries over until the source changes it, and the translation id

package translate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that a choice carries over while its object is as it was decided on
// check that once the source changes it, translate waits for the user to choose again, with the earlier choice shown
func TestDecisionBasis(t *testing.T) {
	// bucket builds an ACK Bucket with the given versioning status
	bucket := func(versioning string) *unstructured.Unstructured {
		return u(t, `
apiVersion: s3.services.k8s.aws/v1alpha1
kind: Bucket
metadata: {name: orders, namespace: shop}
spec: {name: orders, versioning: {status: `+versioning+`}}`)
	}
	// src holds the one Bucket as the source's cloud resource
	src := func(v string) Source { return Source{Held: []*unstructured.Unstructured{bucket(v)}} }
	// invoking Translate from EKS to GKE with no earlier decisions, its defined in translate.go
	r, _ := Translate(nil, platform.EKS, platform.GKE, load(t), nil, src("Enabled"))
	ds := r.Decisions
	// checking if the decision has no basis
	if ds[0].Basis == "" {
		t.Fatal("no basis")
	}
	// choosing keep-source for the Bucket
	ds[0].Choose = KeepSource
	// unchanged, the choice carries over
	r, _ = Translate(nil, platform.EKS, platform.GKE, load(t), ds, src("Enabled"))
	// checking if the decision is still taken with the same choice
	if len(r.Undecided()) != 0 || r.Decisions[0].Choose != KeepSource {
		t.Fatalf("unchanged %+v", r.Decisions)
	}
	// changed at the source, translate waits, with the earlier choice in previous
	r, _ = Translate(nil, platform.EKS, platform.GKE, load(t), ds, src("Suspended"))
	// invoking Undecided for the decisions left to make, its defined in translate.go
	und := r.Undecided()
	// checking if the one decision is waiting with the earlier choice in previous and a new basis
	if len(und) != 1 || !und[0].Waiting() || und[0].Previous != KeepSource || und[0].Basis == ds[0].Basis {
		t.Fatalf("changed %+v", r.Decisions)
	}
	// written and read back, still waiting, and choosing again ends it
	// writing the decisions file and reading it back
	dir := t.TempDir()
	// invoking WriteDecisions to write the file, its defined in write.go
	if err := WriteDecisions(dir, r.Decisions, nil); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, DecisionsFile))
	// checking if the file holds the previous choice and the basis
	if !strings.Contains(string(b), "previous: keep-source") || !strings.Contains(string(b), "basis: ") {
		t.Errorf("file:\n%s", b)
	}
	// invoking ReadDecisions to read the file back, its defined in write.go
	back, err := ReadDecisions(dir)
	if err != nil {
		t.Fatal(err)
	}
	// translating again with the decisions read back
	r, _ = Translate(nil, platform.EKS, platform.GKE, load(t), back, src("Suspended"))
	// checking if the decision is still waiting
	if len(r.Undecided()) != 1 {
		t.Errorf("still waiting %+v", r.Decisions)
	}
	// choosing again, leave-out this time
	back[0].Choose = LeaveOut
	r, _ = Translate(nil, platform.EKS, platform.GKE, load(t), back, src("Suspended"))
	// checking if the new choice is taken and previous is cleared
	if len(r.Undecided()) != 0 || r.Decisions[0].Choose != LeaveOut || r.Decisions[0].Previous != "" {
		t.Errorf("chosen again %+v", r.Decisions)
	}
}

// check that a default the user never touched is taken again when its object changes, and a note says so
// check that a waiting decision gives verify no explanation
func TestDefaultBasisAndExplainer(t *testing.T) {
	// sa builds the orders ServiceAccount with the given AWS role annotation
	sa := func(role string) *unstructured.Unstructured {
		return u(t, "apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: orders, namespace: shop, annotations: {eks.amazonaws.com/role-arn: \""+role+"\"}}")
	}
	// translating with one role, then again with another role and the first run's decisions
	r, _ := Translate([]*unstructured.Unstructured{sa("arn:aws:iam::111122223333:role/a")}, platform.EKS, platform.GKE, load(t), nil, Source{})
	r2, _ := Translate([]*unstructured.Unstructured{sa("arn:aws:iam::111122223333:role/b")}, platform.EKS, platform.GKE, load(t), r.Decisions, Source{})
	// checking if the default is taken again and the note says the object changed
	if len(r2.Undecided()) != 0 || !strings.Contains(strings.Join(r2.Notes, " "), "ServiceAccount shop/orders has changed on the source since it was last translated. The default still applies, to keep ServiceAccount shop/orders using the source cloud (keep-source), so check that still fits") {
		t.Errorf("default %+v %v", r2.Decisions, r2.Notes)
	}
	// a decision waiting for the user to choose again
	waiting := []Decision{{Feature: "identity/shop/orders", Previous: LeaveOut, Default: KeepSource}}
	// invoking Explainer and checking if it explains the waiting decision, its defined in write.go
	if got := Explainer(waiting)(sa("x")); got != "" {
		t.Errorf("a waiting decision explained %q", got)
	}
}

// check that a NetworkPolicy added since an accept-unenforced choice makes it a new question
func TestNetworkPolicyBasis(t *testing.T) {
	// np builds an empty-selector NetworkPolicy of the given name in shop
	np := func(name string) *unstructured.Unstructured {
		return u(t, "apiVersion: networking.k8s.io/v1\nkind: NetworkPolicy\nmetadata: {name: "+name+", namespace: shop}\nspec: {podSelector: {}}")
	}
	one := []*unstructured.Unstructured{np("a")}
	// translating one policy from GKE to EKS, where the source enforced them with Calico
	r, _ := Translate(one, platform.GKE, platform.EKS, load(t), nil, Source{NetworkPolicy: "Calico"})
	// choosing accept-unenforced for it
	r.Decisions[0].Choose = AcceptUnenforced
	// translating again with a second policy added
	r, _ = Translate(append(one, np("b")), platform.GKE, platform.EKS, load(t), r.Decisions, Source{NetworkPolicy: "Calico"})
	// invoking NetworkPolicyChoice and checking if the question is open again with require in force, its defined in translate.go
	if len(r.Undecided()) != 1 || NetworkPolicyChoice(r.Decisions) != Require {
		t.Errorf("%+v", r.Decisions)
	}
}

// check that the translation id is the same for the same translation, written twice, and new for a changed one
func TestTranslationID(t *testing.T) {
	// svc builds a LoadBalancer Service, internal or internet-facing
	svc := func(internal bool) []*unstructured.Unstructured {
		scheme := "internet-facing"
		// checking if its internal, if so the scheme says so
		if internal {
			scheme = "internal"
		}
		return []*unstructured.Unstructured{u(t, "apiVersion: v1\nkind: Service\nmetadata: {name: web, namespace: shop, annotations: {service.beta.kubernetes.io/aws-load-balancer-scheme: "+scheme+"}}\nspec: {type: LoadBalancer, loadBalancerClass: eks.amazonaws.com/nlb}")}
	}
	// id translates the objects from EKS to GKE, writes the result and gives back its id
	id := func(objs []*unstructured.Unstructured) string {
		r, _ := Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{})
		// invoking Write to write the translation, its defined in write.go
		if err := Write(t.TempDir(), r, []string{"set"}, "test", RestoreInfo{}); err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	a, b, c := id(svc(true)), id(svc(true)), id(svc(false))
	// checking if the id has 8 characters, repeats for the same input and changes for the other
	if len(a) != 8 || a != b || a == c {
		t.Errorf("ids %q %q %q", a, b, c)
	}
}

// check that --unmatched's values answer only the decisions they mean something for: leave-out answers identity-trace's none, and neither answers zone-redundancy
func TestDecisionUnmatched(t *testing.T) {
	for _, c := range []struct {
		d    Decision
		v    string
		want string
	}{
		{Decision{Feature: "object/Bucket/shop/acme-orders", Options: []string{KeepSource, LeaveOut}}, KeepSource, KeepSource},
		{Decision{Feature: "object/Bucket/shop/acme-orders", Options: []string{KeepSource, LeaveOut}}, LeaveOut, LeaveOut},
		{Decision{Feature: "identity-trace/shop/orders", Options: []string{NoIdentity}}, LeaveOut, NoIdentity},
		{Decision{Feature: "identity-trace/shop/orders", Options: []string{NoIdentity}}, KeepSource, ""},
		{Decision{Feature: "zone-redundancy/standard", Options: []string{MultiAZ, SingleZone}}, LeaveOut, ""},
		{Decision{Feature: "zone-redundancy/standard", Options: []string{MultiAZ, SingleZone}}, KeepSource, ""},
		{Decision{Feature: "storage/standard", Options: []string{LeaveOut}}, KeepSource, ""},
	} {
		// invoking Unmatched, its defined in translate.go
		if got := c.d.Unmatched(c.v); got != c.want {
			t.Errorf("%s with %s: got %q, want %q", c.d.Feature, c.v, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

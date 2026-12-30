// tests that a secret store whose ServiceAccount has another cloud's identity than the store reads, or none, on the target is a decision, never written silently

package translate

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// akvObjects are an AKS Key Vault class, a Deployment mounting it and its ServiceAccount with an Azure workload identity
func akvObjects(t *testing.T) []*unstructured.Unstructured {
	return []*unstructured.Unstructured{u(t, `
apiVersion: secrets-store.csi.x-k8s.io/v1
kind: SecretProviderClass
metadata: {name: kv, namespace: shop}
spec:
  provider: azure
  parameters:
    keyvaultName: acme
    clientID: "11111111-1111-1111-1111-111111111111"
    tenantId: "00000000-0000-0000-0000-000000000000"
    objects: |
      array:
        - |
          objectName: orders-db`), u(t, `
apiVersion: v1
kind: ServiceAccount
metadata:
  name: orders
  namespace: shop
  annotations: {azure.workload.identity/client-id: "11111111-1111-1111-1111-111111111111"}`), u(t, `
apiVersion: apps/v1
kind: Deployment
metadata: {name: orders, namespace: shop}
spec:
  selector: {matchLabels: {app: orders}}
  template:
    metadata: {labels: {app: orders}}
    spec:
      serviceAccountName: orders
      containers: [{name: app, image: acme/orders}]
      volumes:
      - name: secrets
        csi: {driver: secrets-store.csi.k8s.io, readOnly: true, volumeAttributes: {secretProviderClass: kv}}`)}
}

// decisionOf gives back the decision of a feature, nil when theres none
func decisionOf(r *Result, f string) *Decision {
	if i := slices.IndexFunc(r.Decisions, func(d Decision) bool { return d.Feature == f }); i >= 0 {
		return &r.Decisions[i]
	}
	return nil
}

// check that a Key Vault class moved to AWS's provider, mounted by Pods that keep their Azure identity, waits for a decision, and each choice does what it says
func TestSecretClassIdentityMismatch(t *testing.T) {
	objs := akvObjects(t)
	const f = "secret-identity/SecretProviderClass/shop/kv"
	r, err := Translate(objs, platform.AKS, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	d := decisionOf(r, f)
	if d == nil || d.Default != "" || !slices.Equal(d.Options, []string{KeepSource, Equivalent, LeaveOut}) || !strings.Contains(d.What, "shop/orders with Azure identity") {
		t.Fatalf("decision %+v", d)
	}
	if !slices.ContainsFunc(r.Undecided(), func(u Decision) bool { return u.Feature == f }) {
		t.Errorf("not undecided: %+v", r.Undecided())
	}
	// keep-source leaves the class on Azure's provider
	r, _ = Translate(objs, platform.AKS, platform.EKS, load(t), []Decision{{Feature: f, Choose: KeepSource}}, Source{})
	if p := patchFor(r, "SecretProviderClass", "kv"); p != nil && opAt(p, "/spec/provider") != nil {
		t.Errorf("keep-source moved the class: %+v", p)
	}
	// equivalent writes AWS's provider
	r, _ = Translate(objs, platform.AKS, platform.EKS, load(t), []Decision{{Feature: f, Choose: Equivalent}}, Source{})
	if p := patchFor(r, "SecretProviderClass", "kv"); p == nil || opAt(p, "/spec/provider") == nil || opAt(p, "/spec/provider").Value != "aws" {
		t.Errorf("equivalent didn't move the class: %+v", p)
	}
	// leave-out takes it out
	r, _ = Translate(objs, platform.AKS, platform.EKS, load(t), []Decision{{Feature: f, Choose: LeaveOut}}, Source{})
	if p := patchFor(r, "SecretProviderClass", "kv"); p == nil || !p.Delete {
		t.Errorf("leave-out kept the class: %+v", p)
	}
	// with no identity on the ServiceAccount keep-source isn't offered, the class's source identity isn't the ServiceAccount's to keep
	r, _ = Translate(objs, platform.AKS, platform.EKS, load(t), []Decision{{Feature: "identity/shop/orders", Choose: LeaveOut}}, Source{})
	if d := decisionOf(r, f); d == nil || !slices.Equal(d.Options, []string{Equivalent, LeaveOut}) || !strings.Contains(d.What, "shop/orders with no cloud identity") {
		t.Errorf("decision without an identity %+v", d)
	}
}

// check that a ServiceAccount the target profile gives an AWS role mounts the moved class with no decision
func TestSecretClassIdentityMapped(t *testing.T) {
	prof := &targetprofile.Profile{Map: targetprofile.Map{Identities: map[string]string{"shop/orders": "arn:aws:iam::111111111111:role/orders"}}}
	r, err := Translate(akvObjects(t), platform.AKS, platform.EKS, load(t), nil, Source{Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "secret-identity/SecretProviderClass/shop/kv"); d != nil {
		t.Errorf("decision %+v, want none", d)
	}
	if p := patchFor(r, "SecretProviderClass", "kv"); p == nil || opAt(p, "/spec/provider") == nil {
		t.Errorf("class not moved: %+v", p)
	}
}

// check that an External Secrets AWS store moved to GKE's secret manager, whose ServiceAccount keeps its AWS role, is a decision, and kept on AWS isn't
func TestSecretStoreIdentityMismatch(t *testing.T) {
	objs := []*unstructured.Unstructured{u(t, `
apiVersion: external-secrets.io/v1
kind: SecretStore
metadata: {name: aws, namespace: shop}
spec:
  provider:
    aws:
      service: SecretsManager
      region: us-east-1
      auth: {jwt: {serviceAccountRef: {name: orders}}}`), u(t, `
apiVersion: v1
kind: ServiceAccount
metadata:
  name: orders
  namespace: shop
  annotations: {eks.amazonaws.com/role-arn: "arn:aws:iam::111111111111:role/orders"}`)}
	const f = "secret-identity/SecretStore/shop/aws"
	r, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, f); d != nil {
		t.Errorf("both kept on AWS, decision %+v", d)
	}
	r, _ = Translate(objs, platform.EKS, platform.GKE, load(t), []Decision{{Feature: "secret-store/shop/aws", Choose: Equivalent}}, Source{})
	d := decisionOf(r, f)
	if d == nil || d.Default != "" || !slices.Equal(d.Options, []string{AsIs, LeaveOut}) {
		t.Fatalf("decision %+v", d)
	}
	r, _ = Translate(objs, platform.EKS, platform.GKE, load(t), []Decision{{Feature: "secret-store/shop/aws", Choose: Equivalent}, {Feature: f, Choose: LeaveOut}}, Source{})
	if p := patchFor(r, "SecretStore", "aws"); p == nil || !p.Delete {
		t.Errorf("leave-out kept the store: %+v", p)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

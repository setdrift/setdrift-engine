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

// check that a ClusterSecretStore naming no namespace for its ServiceAccount is always asked, it reads as the ServiceAccount of that name wherever it's used
func TestClusterStoreNoNamespaceAsked(t *testing.T) {
	objs := []*unstructured.Unstructured{u(t, `
apiVersion: external-secrets.io/v1
kind: ClusterSecretStore
metadata: {name: aws}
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
	r, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	d := decisionOf(r, "secret-identity/ClusterSecretStore/aws")
	if d == nil || d.Default != "" || !strings.Contains(d.What, "shop/orders") {
		t.Fatalf("decision %+v", d)
	}
}

// check that a store of a provider SetDrift doesn't know, Vault's AWS IAM auth, is asked when its ServiceAccount loses the identity it had on the source, and not when it keeps it
func TestVaultStoreIdentityAsked(t *testing.T) {
	objs := []*unstructured.Unstructured{u(t, `
apiVersion: external-secrets.io/v1
kind: SecretStore
metadata: {name: vault, namespace: shop}
spec:
  provider:
    vault:
      server: https://vault.acme.example
      auth:
        iam:
          region: us-east-1
          vaultRole: orders
          jwt: {serviceAccountRef: {name: orders}}`), u(t, `
apiVersion: v1
kind: ServiceAccount
metadata:
  name: orders
  namespace: shop
  annotations: {eks.amazonaws.com/role-arn: "arn:aws:iam::111111111111:role/orders"}`)}
	const f = "secret-identity/SecretStore/shop/vault"
	r, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, f); d != nil {
		t.Errorf("identity kept, decision %+v", d)
	}
	r, _ = Translate(objs, platform.EKS, platform.GKE, load(t), []Decision{{Feature: "identity/shop/orders", Choose: LeaveOut}}, Source{})
	if d := decisionOf(r, f); d == nil || d.Default != "" || !slices.Equal(d.Options, []string{AsIs, LeaveOut}) {
		t.Errorf("decision %+v", d)
	}
}

// check that a store naming no ServiceAccount and no credentials, which runs as the External Secrets controller's identity, is asked
func TestAmbientStoreAsked(t *testing.T) {
	objs := []*unstructured.Unstructured{u(t, `
apiVersion: external-secrets.io/v1
kind: SecretStore
metadata: {name: aws, namespace: shop}
spec:
  provider:
    aws: {service: SecretsManager, region: us-east-1}`), u(t, `
apiVersion: external-secrets.io/v1
kind: SecretStore
metadata: {name: keys, namespace: shop}
spec:
  provider:
    aws:
      service: SecretsManager
      region: us-east-1
      auth: {secretRef: {accessKeyIDSecretRef: {name: aws, key: id}, secretAccessKeySecretRef: {name: aws, key: secret}}}`)}
	r, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "secret-identity/SecretStore/shop/aws"); d == nil || !strings.Contains(d.What, "controller") {
		t.Errorf("decision %+v", d)
	}
	if d := decisionOf(r, "secret-identity/SecretStore/shop/keys"); d != nil {
		t.Errorf("static keys, decision %+v", d)
	}
}

// check that a namespaced store reads as the ServiceAccount in its own namespace, whatever namespace its ref names
func TestNamespacedStoreOwnNamespace(t *testing.T) {
	objs := []*unstructured.Unstructured{u(t, `
apiVersion: external-secrets.io/v1
kind: SecretStore
metadata: {name: aws, namespace: shop}
spec:
  provider:
    aws:
      service: SecretsManager
      region: us-east-1
      auth: {jwt: {serviceAccountRef: {name: orders, namespace: other}}}`), u(t, `
apiVersion: v1
kind: ServiceAccount
metadata:
  name: orders
  namespace: shop
  annotations: {eks.amazonaws.com/role-arn: "arn:aws:iam::111111111111:role/orders"}`)}
	r, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "secret-identity/SecretStore/shop/aws"); d != nil {
		t.Errorf("decision %+v, want none", d)
	}
}

// check that keep-source isn't offered when one mounter has the target cloud's identity, it can't read the source's provider
func TestSecretClassKeepNeedsEveryMounter(t *testing.T) {
	objs := append(akvObjects(t), u(t, `
apiVersion: v1
kind: ServiceAccount
metadata:
  name: billing
  namespace: shop
  annotations: {azure.workload.identity/client-id: "22222222-2222-2222-2222-222222222222"}`), u(t, `
apiVersion: apps/v1
kind: Deployment
metadata: {name: billing, namespace: shop}
spec:
  selector: {matchLabels: {app: billing}}
  template:
    metadata: {labels: {app: billing}}
    spec:
      serviceAccountName: billing
      containers: [{name: app, image: acme/billing}]
      volumes:
      - name: secrets
        csi: {driver: secrets-store.csi.k8s.io, readOnly: true, volumeAttributes: {secretProviderClass: kv}}`))
	prof := &targetprofile.Profile{Map: targetprofile.Map{Identities: map[string]string{"shop/orders": "arn:aws:iam::111111111111:role/orders"}}}
	r, err := Translate(objs, platform.AKS, platform.EKS, load(t), nil, Source{Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "secret-identity/SecretProviderClass/shop/kv"); d == nil || !slices.Equal(d.Options, []string{Equivalent, LeaveOut}) {
		t.Errorf("decision %+v", d)
	}
}

// check that a cloud generator naming no ServiceAccount, which runs as the External Secrets controller's identity, is asked, alone or in a ClusterGenerator, and a Password generator isn't
func TestAmbientGeneratorAsked(t *testing.T) {
	objs := []*unstructured.Unstructured{u(t, `
apiVersion: generators.external-secrets.io/v1alpha1
kind: ECRAuthorizationToken
metadata: {name: ecr, namespace: shop}
spec: {region: us-east-1}`), u(t, `
apiVersion: generators.external-secrets.io/v1alpha1
kind: ClusterGenerator
metadata: {name: sts}
spec:
  kind: STSSessionToken
  generator:
    stsSessionTokenSpec: {region: us-east-1}`), u(t, `
apiVersion: generators.external-secrets.io/v1alpha1
kind: Password
metadata: {name: pw, namespace: shop}
spec: {length: 32}`), u(t, `
apiVersion: generators.external-secrets.io/v1alpha1
kind: ECRAuthorizationToken
metadata: {name: keys, namespace: shop}
spec:
  region: us-east-1
  auth: {secretRef: {accessKeyIDSecretRef: {name: aws, key: id}, secretAccessKeySecretRef: {name: aws, key: secret}}}`)}
	r, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"secret-identity/ECRAuthorizationToken/shop/ecr", "secret-identity/ClusterGenerator/sts"} {
		// a generator of a cloud the map names says it calls that cloud
		if d := decisionOf(r, f); d == nil || d.Default != "" || !strings.Contains(d.What, "controller") || !strings.Contains(d.What, "calls AWS on GKE") {
			t.Errorf("%s: decision %+v", f, d)
		}
	}
	for _, f := range []string{"secret-identity/Password/shop/pw", "secret-identity/ECRAuthorizationToken/shop/keys"} {
		if d := decisionOf(r, f); d != nil {
			t.Errorf("%s: decision %+v, want none", f, d)
		}
	}
}

// check that a generator kind the map doesn't list as running with no cloud identity, one a later release adds or Vault's, naming no credential is asked about, with no default
// and that Vault's AWS IAM auth with no jwt and no secretRef, which signs as the controller pod's own identity, is asked about on a store too, its TLS client certificate's Secrets no credential, a fake store and a Vault token aren't
func TestUnlistedGeneratorAsked(t *testing.T) {
	objs := []*unstructured.Unstructured{u(t, `
apiVersion: generators.external-secrets.io/v1alpha1
kind: ClusterGenerator
metadata: {name: later}
spec:
  kind: AcmeCloudToken
  generator:
    acmeCloudTokenSpec: {region: east}`), u(t, `
apiVersion: generators.external-secrets.io/v1alpha1
kind: VaultDynamicSecret
metadata: {name: db, namespace: shop}
spec:
  path: database/creds/shop
  provider:
    server: https://vault.acme.example
    auth: {iam: {region: us-east-1, role: shop}}`), u(t, `
apiVersion: external-secrets.io/v1
kind: SecretStore
metadata: {name: vault, namespace: shop}
spec:
  provider:
    vault:
      server: https://vault.acme.example
      auth: {iam: {region: us-east-1, role: shop}}`), u(t, `
apiVersion: external-secrets.io/v1
kind: SecretStore
metadata: {name: vault-tls, namespace: shop}
spec:
  provider:
    vault:
      server: https://vault.acme.example
      auth: {iam: {region: us-east-1, role: shop}}
      tls: {certSecretRef: {name: vault-client, key: tls.crt}, keySecretRef: {name: vault-client, key: tls.key}}
      caProvider: {type: Secret, name: vault-ca, key: ca.crt}`), u(t, `
apiVersion: external-secrets.io/v1
kind: SecretStore
metadata: {name: token, namespace: shop}
spec:
  provider:
    vault:
      server: https://vault.acme.example
      auth: {tokenSecretRef: {name: vault, key: token}}`), u(t, `
apiVersion: external-secrets.io/v1
kind: SecretStore
metadata: {name: fake, namespace: shop}
spec:
  provider:
    fake: {data: [{key: shop, value: acme}]}`), u(t, `
apiVersion: generators.external-secrets.io/v1alpha1
kind: UUID
metadata: {name: id, namespace: shop}
spec: {}`)}
	r, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"secret-identity/ClusterGenerator/later", "secret-identity/VaultDynamicSecret/shop/db", "secret-identity/SecretStore/shop/vault", "secret-identity/SecretStore/shop/vault-tls"} {
		if d := decisionOf(r, f); d == nil || d.Default != "" || !strings.Contains(d.What, "controller's cloud identity") {
			t.Errorf("%s: decision %+v", f, d)
		}
	}
	for _, f := range []string{"secret-identity/SecretStore/shop/token", "secret-identity/SecretStore/shop/fake", "secret-identity/UUID/shop/id"} {
		if d := decisionOf(r, f); d != nil {
			t.Errorf("%s: decision %+v, want none", f, d)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

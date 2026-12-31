// tests the contract: a snapshot the collector's own pipeline makes passes, each deviation gives its rule, and no report holds a value

package contract

import (
	"context"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/types/known/timestamppb"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/pipeline"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

var now = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

const (
	testID          = "0193f2a0-7b1c-7e5d-9a44-1c2d3e4f5a6b"
	testFingerprint = "3f8a2b1c-9d4e-4f6a-8b7c-0d1e2f3a4b5c"
)

// fakeKey has an AWS access key ID's shape and is no one's, put together here so no file holds it whole, AWS's documented example isnt a credential
var fakeKey = "AKIA" + "SHOPDEMO7KEY2345"

// clean gives back a small acme/shop snapshot that keeps the contract, after mut changed it
func clean(mut func(*snapshotv1alpha1.Snapshot)) *snapshotv1alpha1.Snapshot {
	s := &snapshotv1alpha1.Snapshot{
		Id:         testID,
		CapturedAt: timestamppb.New(now),
		Cluster:    &snapshotv1alpha1.Cluster{Name: "acme"},
		Producer:   &snapshotv1alpha1.Producer{Name: "setdrift-agent", Version: "v0.5.0-test"},
		Resources: []*snapshotv1alpha1.Resource{
			{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "web",
				ManifestJson: `{"apiVersion":"v1","data":{"color":"teal"},"kind":"ConfigMap","metadata":{"name":"web","namespace":"shop"}}`},
			{ApiVersion: "argoproj.io/v1alpha1", Kind: "Application", Namespace: "argocd", Name: "shop",
				ManifestJson: `{"apiVersion":"argoproj.io/v1alpha1","kind":"Application","metadata":{"name":"shop","namespace":"argocd"},"operation":{"sync":{}},"spec":{}}`},
		},
	}
	if mut != nil {
		mut(s)
	}
	return s
}

// body seals and compresses a snapshot the way the collector does
func body(t *testing.T, s *snapshotv1alpha1.Snapshot) []byte {
	t.Helper()
	raw, err := snapshot.Seal(s, snapshot.Chain{Fingerprint: testFingerprint, Sequence: 1})
	if err != nil {
		t.Fatal(err)
	}
	z, err := snapshot.Compress(raw)
	if err != nil {
		t.Fatal(err)
	}
	return z
}

// setManifest replaces the first resource's manifest
func setManifest(m string) func(*snapshotv1alpha1.Snapshot) {
	return func(s *snapshotv1alpha1.Snapshot) { s.Resources[0].ManifestJson = m }
}

// check that a clean snapshot passes
func TestCheckClean(t *testing.T) {
	if _, v := Check(context.Background(), body(t, clean(nil)), now); v != nil {
		t.Fatalf("a clean snapshot broke the contract: %v", v)
	}
}

// check that each deviation gives its rule, and that the place never holds the planted value
func TestCheckDeviations(t *testing.T) {
	big := strings.Repeat("a", MaxManifest)
	cases := []struct {
		name string
		mut  func(*snapshotv1alpha1.Snapshot)
		rule string
	}{
		{"unknown protobuf field", func(s *snapshotv1alpha1.Snapshot) {
			s.ProtoReflect().SetUnknown(protowire.AppendString(protowire.AppendTag(nil, 99, protowire.BytesType), "extra"))
		}, "extra-field"},
		{"unknown field in a nested message", func(s *snapshotv1alpha1.Snapshot) {
			s.Resources[0].ProtoReflect().SetUnknown(protowire.AppendVarint(protowire.AppendTag(nil, 77, protowire.VarintType), 1))
		}, "extra-field"},
		{"extra metadata key", setManifest(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"web","namespace":"shop","uid":"1"}}`), "extra-field"},
		{"managedFields left in", setManifest(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"web","namespace":"shop","managedFields":[]}}`), "not-redacted"},
		{"last-applied left in", setManifest(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"web","namespace":"shop","annotations":{"kubectl.kubernetes.io/last-applied-configuration":"{}"}}}`), "not-redacted"},
		{"extra top-level key on a built-in kind", setManifest(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"web","namespace":"shop"},"payload":"x"}`), "extra-field"},
		{"stringData", setManifest(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"web","namespace":"shop"},"stringData":{}}`), "extra-field"},
		{"odd top-level key on a custom resource", func(s *snapshotv1alpha1.Snapshot) {
			s.Resources[1].ManifestJson = `{"apiVersion":"argoproj.io/v1alpha1","kind":"Application","metadata":{"name":"shop","namespace":"argocd"},"a key with spaces":1}`
		}, "extra-field"},
		{"planted credential as a metadata key", setManifest(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"web","namespace":"shop","` + fakeKey + `":"x"}}`), "extra-field"},
		{"planted credential as a top-level key", setManifest(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"web","namespace":"shop"},"` + fakeKey + `":"x"}`), "extra-field"},
		{"planted credential in an odd key on a custom resource", func(s *snapshotv1alpha1.Snapshot) {
			s.Resources[1].ManifestJson = `{"apiVersion":"argoproj.io/v1alpha1","kind":"Application","metadata":{"name":"shop","namespace":"argocd"},"token ` + fakeKey + `":1}`
		}, "extra-field"},
		{"oversized object", setManifest(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"web","namespace":"shop"},"data":{"blob":"` + big + `"}}`), "object-too-large"},
		{"another object's manifest", setManifest(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"api","namespace":"shop"}}`), "identity-mismatch"},
		{"not JSON", setManifest(`[1,2]`), "bad-manifest"},
		{"two JSON values", setManifest(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"web","namespace":"shop"}} {}`), "bad-manifest"},
		{"a Secret", func(s *snapshotv1alpha1.Snapshot) {
			s.Resources[0] = &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "Secret", Namespace: "shop", Name: "db",
				ManifestJson: `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db","namespace":"shop"}}`}
		}, "denied-kind"},
		{"planted credential in a ConfigMap", setManifest(`{"apiVersion":"v1","data":{"notes":"key ` + fakeKey + ` here"},"kind":"ConfigMap","metadata":{"name":"web","namespace":"shop"}}`), "credential:aws-key"},
		{"planted credential in a key", setManifest(`{"apiVersion":"v1","data":{"` + fakeKey + `":"x"},"kind":"ConfigMap","metadata":{"name":"web","namespace":"shop"}}`), "credential:aws-key"},
		{"planted credential, base64", setManifest(`{"apiVersion":"v1","binaryData":{"k":"` + base64.StdEncoding.EncodeToString([]byte("padding padding "+fakeKey+" padding")) + `"},"kind":"ConfigMap","metadata":{"name":"web","namespace":"shop"}}`), "credential:aws-key"},
		{"planted credential in a finding", func(s *snapshotv1alpha1.Snapshot) {
			s.Findings = []*snapshotv1alpha1.Finding{{Code: "X", Message: "saw " + fakeKey}}
		}, "credential:aws-key"},
		{"planted credential in provenance evidence", func(s *snapshotv1alpha1.Snapshot) {
			s.Resources[0].Provenance = &snapshotv1alpha1.Provenance{Evidence: map[string]string{"note": fakeKey}}
		}, "credential:aws-key"},
		{"long envelope string", func(s *snapshotv1alpha1.Snapshot) { s.Cluster.Name = strings.Repeat("a", MaxString+1) }, "string-too-long"},
		{"another producer", func(s *snapshotv1alpha1.Snapshot) { s.Producer.Name = "setdrift-cli" }, "wrong-schema"},
		{"bad id", func(s *snapshotv1alpha1.Snapshot) { s.Id = "not-a-uuid" }, "bad-id"},
		{"old capture", func(s *snapshotv1alpha1.Snapshot) { s.CapturedAt = timestamppb.New(now.Add(-48 * time.Hour)) }, "bad-time"},
		{"no capture time", func(s *snapshotv1alpha1.Snapshot) { s.CapturedAt = nil }, "bad-time"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, v := Check(context.Background(), body(t, clean(c.mut)), now)
			if v == nil {
				t.Fatal("passed the contract")
			}
			if v.Rule != c.rule {
				t.Fatalf("rule %q (%s), want %q", v.Rule, v.Where, c.rule)
			}
			if strings.Contains(v.Error(), fakeKey) {
				t.Fatal("the violation holds the planted value")
			}
		})
	}
}

// backendConfig gives back a GKE BackendConfig in shop with secret and key as its IAP client secret and its one Cloud CDN signing key
func backendConfig(secret, key string) *snapshotv1alpha1.Resource {
	return &snapshotv1alpha1.Resource{ApiVersion: "cloud.google.com/v1", Kind: "BackendConfig", Namespace: "shop", Name: "web",
		ManifestJson: `{"apiVersion":"cloud.google.com/v1","kind":"BackendConfig","metadata":{"name":"web","namespace":"shop"},"spec":{` +
			`"iap":{"enabled":true,"oauthclientCredentials":{"clientID":"acme-client","clientSecret":"` + secret + `"}},` +
			`"cdn":{"enabled":true,"signedUrlKeys":[{"keyName":"k0","keyValue":"` + redactedPlaceholder + `"},{"keyName":"k1","keyValue":"` + key + `"}]}}}`}
}

// check that a BackendConfig's IAP client secret and CDN signing keys pass only redacted, since the API defines them to hold the secret in plain text
func TestCheckBackendConfigSecrets(t *testing.T) {
	// fake values made here, short and plain, which no credential pattern would take for one
	plain := strings.Repeat("ab", 4)
	for _, c := range []struct {
		name, secret, key, where string
	}{
		{"redacted", redactedPlaceholder, redactedPlaceholder, ""},
		{"empty", "", "", ""},
		{"client secret left in", plain, redactedPlaceholder, "spec.iap.oauthclientCredentials.clientSecret"},
		{"signing key left in", redactedPlaceholder, plain, "spec.cdn.signedUrlKeys[1].keyValue"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, v := Check(context.Background(), body(t, clean(func(s *snapshotv1alpha1.Snapshot) {
				s.Resources = append(s.Resources, backendConfig(c.secret, c.key))
			})), now)
			switch {
			case c.where == "" && v != nil:
				t.Fatalf("broke the contract: %v", v)
			case c.where != "" && (v == nil || v.Rule != "not-redacted" || !strings.HasSuffix(v.Where, ": "+c.where)):
				t.Fatalf("got %v, want not-redacted at %s", v, c.where)
			case v != nil && strings.Contains(v.Error(), plain):
				t.Fatal("the violation holds the planted value")
			}
		})
	}
}

// check the envelope rules Seal would otherwise put right, and bodies that arent snapshots
func TestCheckBodies(t *testing.T) {
	raw := func(mut func(*snapshotv1alpha1.Snapshot)) []byte {
		s := clean(nil)
		s.SchemaVersion, s.ClusterFingerprint = schemaVersion, testFingerprint
		mut(s)
		b, _ := snapshot.Marshal(s)
		z, _ := snapshot.Compress(b)
		return z
	}
	empty, _ := snapshot.Compress(nil)
	junk, _ := snapshot.Compress([]byte("not a protobuf \xff\xff\xff"))
	for name, c := range map[string]struct {
		body []byte
		rule string
	}{
		"not zstd":         {[]byte("plain"), "not-a-snapshot"},
		"empty":            {empty, "not-a-snapshot"},
		"junk":             {junk, "not-a-snapshot"},
		"old schema":       {raw(func(s *snapshotv1alpha1.Snapshot) { s.SchemaVersion = "setdrift.snapshot.v1alpha1" }), "wrong-schema"},
		"no fingerprint":   {raw(func(s *snapshotv1alpha1.Snapshot) { s.ClusterFingerprint = "" }), "bad-fingerprint"},
		"too large packed": {make([]byte, MaxCompressed+1), "body-too-large"},
	} {
		if _, v := Check(context.Background(), c.body, now); v == nil || v.Rule != c.rule {
			t.Errorf("%s: got %v, want %s", name, v, c.rule)
		}
	}
}

// check that a body that decompresses past the limit is refused, a small file cant expand into all the memory there is
func TestCheckDecompressedLimit(t *testing.T) {
	z, err := snapshot.Compress(make([]byte, MaxDecompressed+1))
	if err != nil {
		t.Fatal(err)
	}
	if _, v := Check(context.Background(), z, now); v == nil || v.Rule != "body-too-large" {
		t.Fatalf("got %v", v)
	}
}

// check that a body that decompresses to the limit exactly is read whole and judged as a snapshot, not refused for its size
func TestCheckDecompressedAtLimit(t *testing.T) {
	z, err := snapshot.Compress(make([]byte, MaxDecompressed))
	if err != nil {
		t.Fatal(err)
	}
	if _, v := Check(context.Background(), z, now); v == nil || v.Rule != "not-a-snapshot" {
		t.Fatalf("got %v", v)
	}
}

// builtins are objects of built-in kinds with the top-level fields only those kinds have, and what the collector's pipeline must take out
const builtins = `apiVersion: v1
kind: Namespace
metadata: {name: shop}
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: web
  namespace: shop
  uid: 6a1c2a0e-0b1a-4c57-9d0b-5a1f0e6b7c8d
  resourceVersion: "12"
  generation: 3
  creationTimestamp: "2026-12-01T00:00:00Z"
  annotations:
    kubectl.kubernetes.io/last-applied-configuration: '{"apiVersion":"v1","kind":"ConfigMap"}'
    acme.example/team: shop
  managedFields:
    - manager: kubectl
      operation: Update
      apiVersion: v1
      time: "2026-12-01T00:00:00Z"
data: {color: teal}
binaryData: {logo: aGVsbG8=}
immutable: false
---
apiVersion: v1
kind: ServiceAccount
metadata: {name: web, namespace: shop}
imagePullSecrets: [{name: registry}]
automountServiceAccountToken: false
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: web, namespace: shop, finalizers: [acme.example/hold]}
spec:
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      containers:
        - name: web
          image: registry.example.com/acme/web:1.4.2
          env:
            - name: DATABASE_URL
              value: postgres://shop:$(DB_PASSWORD)@db.shop.svc:5432/shop
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: shop-reader}
rules: [{apiGroups: [""], resources: [configmaps], verbs: [get]}]
aggregationRule: {clusterRoleSelectors: [{matchLabels: {acme: "true"}}]}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: shop-reader, namespace: shop}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: shop-reader}
subjects: [{kind: ServiceAccount, name: web, namespace: shop}]
---
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata: {name: fast}
provisioner: ebs.csi.aws.com
parameters: {type: gp3}
reclaimPolicy: Delete
allowVolumeExpansion: true
volumeBindingMode: WaitForFirstConsumer
mountOptions: [noatime]
---
apiVersion: scheduling.k8s.io/v1
kind: PriorityClass
metadata: {name: shop-critical}
value: 1000
globalDefault: false
description: the shop's checkout path
preemptionPolicy: PreemptLowerPriority
---
apiVersion: node.k8s.io/v1
kind: RuntimeClass
metadata: {name: sandboxed}
handler: runsc
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata: {name: shop-policy}
webhooks: []
---
apiVersion: acme.example/v1
kind: Checkout
metadata: {name: main, namespace: shop}
spec: {currency: USD}
settings: {retries: 3}
`

// check that what the collector's own pipeline makes of built-in kinds keeps the contract, so the contract never locks down a healthy collector
// the ConfigMap carries the server's metadata, managedFields and the last-applied annotation, which the pipeline takes out
func TestPipelineOutputPasses(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "shop.yaml"), []byte(builtins), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := pipeline.New(collect.FileSource{Dir: dir}).Run(context.Background(), snapshot.Meta{ID: testID, CapturedAt: now,
		Cluster: &snapshotv1alpha1.Cluster{Name: "acme"}, Producer: &snapshotv1alpha1.Producer{Name: "setdrift-agent", Version: "v0.5.0-test"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.GetResources()) < 10 {
		t.Fatalf("the pipeline kept %d objects", len(s.GetResources()))
	}
	if _, v := Check(context.Background(), body(t, s), now); v != nil {
		t.Fatalf("the pipeline's snapshot broke the contract: %v", v)
	}
}

// check that the contract shares nothing with the collector: not its detector, its readers or a Kubernetes client
func TestImportsNothingOfTheCollector(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Skipf("go list: %v", err)
	}
	for _, dep := range strings.Fields(string(out)) {
		for _, banned := range []string{"setdrift-engine/pkg/redact", "setdrift-engine/pkg/collect", "setdrift-engine/internal/agent", "k8s.io/"} {
			if strings.Contains(dep, banned) {
				t.Errorf("the contract imports %s", dep)
			}
		}
	}
}

// check that the troubleshooting page's list of lockdown rules names every credential rule and nothing else, so a shape added or renamed here cant leave the page behind
func TestRulesDocumented(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "agent", "troubleshooting.md"))
	if err != nil {
		t.Fatal(err)
	}
	var line string
	for l := range strings.Lines(string(b)) {
		if strings.HasPrefix(l, "| `credential:<kind>` |") {
			line = l
		}
	}
	if line == "" {
		t.Fatal("the page has no credential:<kind> row")
	}
	listed := map[string]bool{}
	for i, part := range strings.Split(line, "`") {
		if i%2 == 1 && part != "credential:<kind>" {
			listed[part] = true
		}
	}
	rules := Describe()["credentialRules"].([]string)
	for _, r := range rules {
		if !listed[r] {
			t.Errorf("the page doesnt list %s", r)
		}
		delete(listed, r)
	}
	for r := range listed {
		t.Errorf("the page lists %s, which isnt a rule", r)
	}
}

// check that Describe names every rule, its what a customer compares between versions
func TestDescribe(t *testing.T) {
	d := Describe()
	if d["contractVersion"] != ContractVersion || len(d["credentialRules"].([]string)) != len(formats)+2 {
		t.Fatalf("%v", d)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

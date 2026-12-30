// tests the redactor and the gatekeeper's contract agree on the fields an API defines to hold a secret in plain text:
// what the redactor gives back passes the contract, and what it was given doesn't

package redactparity_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that a GKE BackendConfig with its IAP client secret and a Cloud CDN signing key inline passes the contract once redacted, and not before
func TestBackendConfigSecretsParity(t *testing.T) {
	// fake values made here, short and plain, which neither side's credential patterns would take for one
	secret, key := strings.Repeat("cd", 4), strings.Repeat("ef", 8)
	manifest := `{"apiVersion":"cloud.google.com/v1","kind":"BackendConfig","metadata":{"name":"web","namespace":"shop"},"spec":{` +
		`"iap":{"enabled":true,"oauthclientCredentials":{"clientID":"acme-client","clientSecret":"` + secret + `"}},` +
		`"cdn":{"enabled":true,"signedUrlKeys":[{"keyName":"k0","keyValue":"` + key + `"}]}}}`
	check := func(m string) *contract.Violation {
		now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
		s := &snapshotv1alpha1.Snapshot{Id: "0193f2a0-7b1c-7e5d-9a44-1c2d3e4f5a6b", CapturedAt: timestamppb.New(now),
			Cluster: &snapshotv1alpha1.Cluster{Name: "acme"}, Producer: &snapshotv1alpha1.Producer{Name: "setdrift-agent", Version: "v0.5.0-test"},
			Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "cloud.google.com/v1", Kind: "BackendConfig", Namespace: "shop", Name: "web", ManifestJson: m}}}
		raw, err := snapshot.Seal(s, snapshot.Chain{Fingerprint: "3f8a2b1c-9d4e-4f6a-8b7c-0d1e2f3a4b5c", Sequence: 1})
		if err != nil {
			t.Fatal(err)
		}
		z, err := snapshot.Compress(raw)
		if err != nil {
			t.Fatal(err)
		}
		_, v := contract.Check(context.Background(), z, now)
		return v
	}
	if v := check(manifest); v == nil || v.Rule != "not-redacted" {
		t.Fatalf("the contract took the BackendConfig with its secrets in: %v", v)
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(manifest), &obj); err != nil {
		t.Fatal(err)
	}
	o := resource.New(&unstructured.Unstructured{Object: obj})
	redact.Object(o)
	out, err := json.Marshal(o.Object)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), secret) || strings.Contains(string(out), key) {
		t.Fatalf("a secret survived the redactor: %s", out)
	}
	if !strings.Contains(string(out), `"keyName":"k0"`) || !strings.Contains(string(out), `"clientID":"acme-client"`) {
		t.Fatalf("the redactor took more than the secrets: %s", out)
	}
	if v := check(string(out)); v != nil {
		t.Fatalf("the redacted BackendConfig broke the contract: %v", v)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

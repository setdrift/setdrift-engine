// tests the identity equivalents translate writes, a template per identity and the README's list of what didnt come over

package translate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/identity"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that an EKS identity's S3 read becomes a GKE role template, and its unmapped action is listed with why
func TestIdentityEquivalents(t *testing.T) {
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	src := Source{Identities: []identity.Report{{ServiceAccount: "shop/orders", Cloud: identity.AWS, Identity: "arn:aws:iam::111122223333:role/orders-prod",
		Statements: []identity.Statement{{Effect: "Allow", Actions: []string{"s3:GetObject", "sqs:SendMessage"}, Resources: []string{"arn:aws:s3:::acme-orders/*"}, From: "orders"}}}}}
	r, err := Translate(nil, platform.EKS, platform.GKE, m, nil, src)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Equivalents) != 1 || len(r.Equivalents[0].Grants) != 1 {
		t.Fatalf("equivalents: %+v", r.Equivalents)
	}
	dir := t.TempDir()
	if err := Write(dir, r, nil, "test", RestoreInfo{}); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, filepath.FromSlash(r.Dir))
	tpl, err := os.ReadFile(filepath.Join(out, "identities", "shop-orders.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(tpl), `"storage.objects.get"`) || !strings.Contains(string(tpl), "<the target's resource for acme-orders>") {
		t.Errorf("template:\n%s", tpl)
	}
	readme, err := os.ReadFile(filepath.Join(out, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Identity equivalents", "- **shop/orders** (arn:aws:iam::111122223333:role/orders-prod): read objects in a bucket in identities/shop-orders.json",
		"  - not sqs:SendMessage, no equivalent SetDrift knows, grant it by hand"} {
		if !strings.Contains(string(readme), want) {
			t.Errorf("README lacks %q:\n%s", want, readme)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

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
	// invoking capability.Load for the map built into the binary, its defined in pkg/capability/capability.go
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	// an EKS identity allowed to read objects in a bucket and to send to a queue, which has no GKE equivalent SetDrift knows
	src := Source{Identities: []identity.Report{{ServiceAccount: "shop/orders", Cloud: capability.AWS, Identity: "arn:aws:iam::111122223333:role/orders-prod",
		Statements: []identity.Statement{{Effect: "Allow", Actions: []string{"s3:GetObject", "sqs:SendMessage"}, Resources: []string{"arn:aws:s3:::acme-orders/*"}, From: "orders"}}}}}
	// invoking Translate from EKS to GKE with that identity, its defined in translate.go
	r, err := Translate(nil, platform.EKS, platform.GKE, m, nil, src)
	if err != nil {
		t.Fatal(err)
	}
	// checking if the identity got one equivalent with one grant
	if len(r.Equivalents) != 1 || len(r.Equivalents[0].Grants) != 1 {
		t.Fatalf("equivalents: %+v", r.Equivalents)
	}
	dir := t.TempDir()
	// invoking Write to write the translation, its defined in write.go
	if err := Write(dir, r, nil, "test", RestoreInfo{}); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, filepath.FromSlash(r.Dir))
	// reading the identity's template
	tpl, err := os.ReadFile(filepath.Join(out, "identities", "shop-orders.json"))
	if err != nil {
		t.Fatal(err)
	}
	// checking if the template grants GCP's object read on a placeholder for the bucket
	if !strings.Contains(string(tpl), `"storage.objects.get"`) || !strings.Contains(string(tpl), "<the target's resource for acme-orders>") {
		t.Errorf("template:\n%s", tpl)
	}
	// reading the translation's README
	readme, err := os.ReadFile(filepath.Join(out, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	// checking that the README lists the identity and the action it couldnt map
	for _, want := range []string{"## Identity equivalents", "- **shop/orders** (arn:aws:iam::111122223333:role/orders-prod): read objects in a bucket in identities/shop-orders.json",
		"  - not sqs:SendMessage, no equivalent SetDrift knows, grant it by hand"} {
		// checking if this line is missing
		if !strings.Contains(string(readme), want) {
			t.Errorf("README lacks %q:\n%s", want, readme)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

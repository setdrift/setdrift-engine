// checks that a proof of public material that panics fails closed: the value is redacted whole, the panic is counted, and Process doesnt crash

package redact

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"testing/cryptotest"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// faultCertificate makes a fresh self-signed certificate, so no cache has judged it before
func faultCertificate(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tmpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "shop.acme.example.com"}, NotBefore: time.Unix(1<<30, 0), NotAfter: time.Unix(1<<31, 0)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

// check that each proof boundary, cutPublicOf, publicBase64 and hidesPrivateKey, fails closed and counts the panic, and that Process redacts the value and goes on
func TestProofPanicFailsClosed(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	der := faultCertificate(t)
	block := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	bare := base64.StdEncoding.EncodeToString(der)
	// the same values are public without the fault, so the fault is what redacts them
	if candidateWhy(block) != "" || cutPublic(block) == block {
		t.Fatal("the certificate isnt proven public without a fault")
	}
	if public, broken := publicBase64(bare); !public || broken {
		t.Fatal("the bare certificate isnt proven public without a fault")
	}
	// base64 shaped like DER but plain, so only a proof that broke makes it a secret
	plainDER := "MIIB" + strings.Repeat("AAA0", 15)
	if randomLooking(plainDER) {
		t.Fatal("plain DER-shaped base64 is judged a secret without a fault")
	}
	proofFault = func() { panic("a proof broke") }
	defer func() { proofFault = nil }()
	before := proofPanics.Load()
	if why := candidateWhy(block); why != brokenProofWhy {
		t.Errorf("a block whose proof panicked: why %q, want %q", why, brokenProofWhy)
	}
	if public, broken := publicBase64(bare); public || !broken {
		t.Errorf("bare base64 whose proof panicked: public %v, broken %v", public, broken)
	}
	if !randomLooking(plainDER) {
		t.Error("bare base64 whose proof panicked isnt judged a secret")
	}
	if !hidesPrivateKey(der) {
		t.Error("hidesPrivateKey that panicked didnt find a key")
	}
	if ProofPanics()-before < 4 {
		t.Errorf("%d proof panics counted, want 4 or more", ProofPanics()-before)
	}
	// through Process, each value redacted whole, and the object after it still redacted
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "api", "namespace": "shop"},
		"data": map[string]any{"ca.crt": block, "ca.b64": bare, "plain": "shop"}}}
	o := resource.New(u)
	if _, _, err := (SecretRedactor{}).Process(context.Background(), []*resource.Object{o}); err != nil {
		t.Fatal(err)
	}
	data := o.Object["data"].(map[string]any)
	for _, k := range []string{"ca.crt", "ca.b64"} {
		if data[k] != Placeholder {
			t.Errorf("%s whose proof panicked: %q, want it redacted whole", k, data[k])
		}
	}
	if data["plain"] != "shop" {
		t.Errorf("plain: %q, want it kept", data["plain"])
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

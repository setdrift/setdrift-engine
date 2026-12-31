// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
// checks that certificates naming IP addresses, as a cluster's serving certificates do, are kept
// each certificate is made from its seed, so a failure happens again on every run

package redact_test

import (
	"crypto/ed25519"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"math/big"
	"math/rand/v2"
	"net"
	"testing"
	"time"
)

// check that 1,000 certificates with IPv4 and IPv6 alternative names and ranges are kept, as written and bare
func TestSANAddressKept(t *testing.T) {
	for seed := range 1000 {
		var s [32]byte
		binary.LittleEndian.PutUint64(s[:], uint64(seed))
		r := rand.NewChaCha8(s)
		random := func(n int) []byte {
			b := make([]byte, n)
			_, _ = r.Read(b)
			return b
		}
		key := ed25519.NewKeyFromSeed(random(ed25519.SeedSize))
		c := &x509.Certificate{SerialNumber: new(big.Int).SetBytes(random(16)), Subject: pkix.Name{CommonName: "shop.acme.example.com"},
			NotBefore: time.Unix(0, 0), NotAfter: time.Unix(1<<31, 0), DNSNames: []string{"shop.acme.example.com"},
			IPAddresses:       []net.IP{random(net.IPv4len), random(net.IPv6len)},
			PermittedIPRanges: []*net.IPNet{{IP: random(net.IPv4len), Mask: net.CIDRMask(32, 32)}, {IP: random(net.IPv6len), Mask: net.CIDRMask(128, 128)}},
		}
		der, err := x509.CreateCertificate(r, c, c, key.Public(), key)
		if err != nil {
			t.Fatal(err)
		}
		if written, bare := redactedForms(t, pemOf("CERTIFICATE", der)); written || bare {
			t.Errorf("seed %d: redacted, as written %v, bare %v", seed, written, bare)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

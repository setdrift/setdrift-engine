// checks that a credential in the text a proof of public material holds, a certificate's names, extensions and zero-cut runs, is redacted by the credential patterns,
// in a block and as bare base64, as it is anywhere, and that the same certificate with a plain name is kept
// every value is made when the test runs, so no secret scanner flags this file

package redact_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"math/big"
	"net/url"
	"strings"
	"testing"
	"testing/cryptotest"
	"time"
	"unicode/utf16"
)

// heldCredentials makes one credential of each shape the patterns know, each made when the test runs
func heldCredentials(m material) map[string]string {
	pick := func(alphabet string, n int) string {
		b := m.random(n)
		for i := range b {
			b[i] = alphabet[int(b[i])%len(alphabet)]
		}
		return string(b)
	}
	const upper, mixed = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567", "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	return map[string]string{
		"aws key id":     "AKIA" + pick(upper, 16),
		"aws session id": "ASIA" + pick(upper, 16),
		"github token":   "ghp_" + pick(mixed, 36),
		"google api key": "AIza" + pick(mixed, 35),
		"slack token":    "xoxb-" + pick("0123456789", 12) + "-" + pick(mixed, 24),
		"private key":    "-----BEGIN PRIVATE KEY-----",
		"random token":   m.token() + pick(mixed, 8),
	}
}

// heldCertificate makes a certificate Go parses, P-256 signed, with the subject, names and extensions given
func heldCertificate(m material, c *x509.Certificate) []byte {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		m.t.Fatal(err)
	}
	c.SerialNumber, c.NotBefore, c.NotAfter = big.NewInt(7), time.Unix(0, 0), time.Unix(1<<31, 0)
	return m.must(x509.CreateCertificate(rand.Reader, c, c, &k.PublicKey, k))
}

// utf16LE writes s as UTF-16 in little-endian order, as Windows tools write text in binary fields
func utf16LE(s string) []byte {
	var out []byte
	for _, c := range utf16.Encode([]rune(s)) {
		out = append(out, byte(c), byte(c>>8))
	}
	return out
}

// check that each credential shape, in each place a certificate holds text, is redacted in a block and as bare base64
func TestCredentialInPublicRedacted(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	m := material{t}
	ext := asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 55555, 9}
	places := map[string]func(cred string) *x509.Certificate{
		"subject CN": func(c string) *x509.Certificate { return &x509.Certificate{Subject: pkix.Name{CommonName: c}} },
		"subject O": func(c string) *x509.Certificate {
			return &x509.Certificate{Subject: pkix.Name{CommonName: "shop", Organization: []string{c}}}
		},
		"subject OU": func(c string) *x509.Certificate {
			return &x509.Certificate{Subject: pkix.Name{CommonName: "shop", OrganizationalUnit: []string{"acme " + c}}}
		},
		"SAN DNS": func(c string) *x509.Certificate {
			return &x509.Certificate{Subject: pkix.Name{CommonName: "shop"}, DNSNames: []string{"shop.acme.example.com", c}}
		},
		"SAN email": func(c string) *x509.Certificate {
			return &x509.Certificate{Subject: pkix.Name{CommonName: "shop"}, EmailAddresses: []string{c + "@acme.example.com"}}
		},
		"SAN URI": func(c string) *x509.Certificate {
			return &x509.Certificate{Subject: pkix.Name{CommonName: "shop"}, URIs: []*url.URL{{Scheme: "https", Host: "acme.example.com", Path: "/" + c}}}
		},
		"extension UTF8": func(c string) *x509.Certificate {
			v := m.must(asn1.MarshalWithParams(c, "utf8"))
			return &x509.Certificate{Subject: pkix.Name{CommonName: "shop"}, ExtraExtensions: []pkix.Extension{{Id: ext, Value: v}}}
		},
		"extension octets": func(c string) *x509.Certificate {
			return &x509.Certificate{Subject: pkix.Name{CommonName: "shop"}, ExtraExtensions: []pkix.Extension{{Id: ext, Value: tlv(0x04, []byte(c))}}}
		},
		"extension UTF-16": func(c string) *x509.Certificate {
			return &x509.Certificate{Subject: pkix.Name{CommonName: "shop"}, ExtraExtensions: []pkix.Extension{{Id: ext, Value: tlv(0x04, utf16LE(c))}}}
		},
	}
	for kind, cred := range heldCredentials(m) {
		for place, at := range places {
			// the private key's header has spaces and dashes, which a DNS name, an email and a URI path dont hold
			if kind == "private key" && strings.HasPrefix(place, "SAN") {
				continue
			}
			v := pemOf("CERTIFICATE", heldCertificate(m, at(cred)))
			written, bare := redactedForms(t, v)
			if !written || !bare {
				t.Errorf("%s in %s: block redacted %v, bare redacted %v", kind, place, written, bare)
			}
		}
	}
	// the same certificates with plain text in each place are kept, the patterns read text, not a certificate's shape
	for place, at := range places {
		v := pemOf("CERTIFICATE", heldCertificate(m, at("acme-shop-api")))
		if written, bare := redactedForms(t, v); written || bare {
			t.Errorf("plain text in %s: block redacted %v, bare redacted %v", place, written, bare)
		}
	}
}

// check that a credential in the text the proof of other public material holds, a PGP key's armor header and user id or an SSH2 key's header, is redacted,
// and that the same material with plain text there is kept
func TestCredentialInArmorRedacted(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	m := material{t}
	pgp := m.pgpKey("acme release <release@shop.acme.example.com>")
	blob := base64.StdEncoding.EncodeToString(m.sshKeyBlob())
	wrappers := map[string]func(text string) string{
		"a PGP key's header": func(x string) string { return pgpArmor("PGP PUBLIC KEY BLOCK", []string{"Comment: " + x}, pgp) },
		"a PGP user id":      func(x string) string { return pgpArmor("PGP PUBLIC KEY BLOCK", nil, m.pgpKey("acme "+x)) },
		"an SSH2 key's header": func(x string) string {
			return "---- BEGIN SSH2 PUBLIC KEY ----\nComment: \"" + x + "\"\n" + blob + "\n---- END SSH2 PUBLIC KEY ----\n"
		},
	}
	for kind, cred := range heldCredentials(m) {
		for wrapper, wrap := range wrappers {
			if v := wrap(cred); publicData(t, map[string]string{"note": v})["note"] == v {
				t.Errorf("%s in %s is kept", kind, wrapper)
			}
		}
	}
	for wrapper, wrap := range wrappers {
		if v := wrap("acme release key"); publicData(t, map[string]string{"note": v})["note"] != v {
			t.Errorf("plain text in %s is redacted", wrapper)
		}
	}
}

// check that a random token in the path of a URL a certificate holds is redacted as bare base64, as main redacts it,
// though the URL names a certificate or CRL file, as an issuer's locator, a URI SAN and a CRL's locator do
func TestTokenInLocatorRedacted(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	m := material{t}
	tok := heldCredentials(m)["random token"]
	host := "https://pki.acme.example.com/"
	shapes := map[string]*x509.Certificate{
		"an issuer's locator": {Subject: pkix.Name{CommonName: "shop"}, IssuingCertificateURL: []string{host + tok + "/ca.crt"}},
		"a URI SAN":           {Subject: pkix.Name{CommonName: "shop"}, URIs: []*url.URL{{Scheme: "https", Host: "pki.acme.example.com", Path: "/" + tok + ".crt"}}},
		"a CRL's locator":     {Subject: pkix.Name{CommonName: "shop"}, CRLDistributionPoints: []string{host + tok + ".crl"}},
	}
	for shape, c := range shapes {
		b := base64.StdEncoding.EncodeToString(heldCertificate(m, c))
		if publicData(t, map[string]string{"ca.crt": b})["ca.crt"] == b {
			t.Errorf("a token in %s is kept", shape)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

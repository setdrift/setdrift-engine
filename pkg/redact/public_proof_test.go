// checks what a proof of public material leaves out and what it gives the judge: each block or run that isnt proven stays as it is, so its judged whole,
// and each proven one is swapped for the text inside it its structure doesnt prove, never its base64
// every value is made when the test runs, so no secret scanner flags this file

package redact_test

import (
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/binary"
	"strings"
	"testing"
	"testing/cryptotest"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// check that every place public material holds text its structure doesnt prove is given to the judge, and the base64 around it isnt
func TestProofHoldsText(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	m := material{t}
	text := "orders shipped daily to the shop"
	pgp := m.pgpKey("acme release <release@shop.acme.example.com>")
	// a PGP signature with a policy URL, one of the text subpackets, hashed
	sig := m.pgpSignature()
	policy := append([]byte{byte(len(text) + 1), 26}, text...)
	hashed := append(policy, sig[6:12]...)
	withPolicy := append(binary.BigEndian.AppendUint16(append([]byte{}, sig[:4]...), uint16(len(hashed))), hashed...)
	withPolicy = append(withPolicy, sig[12:]...)
	ns := m.sshSignature()
	n := 10 + 4 + len(m.sshKeyBlob())
	ns = append(append(append([]byte{}, ns[:n]...), sshString([]byte(text))...), ns[n+4+4:]...)
	keyID := m.certificateWith(asn1.ObjectIdentifier{2, 5, 29, 14}, m.must(asn1.Marshal([]byte(text))))
	comment := m.certificateWith(asn1.ObjectIdentifier{2, 16, 840, 1, 113730, 1, 13}, m.must(asn1.Marshal(text)))
	trusted := append(m.certificate(), tlv(0x30, tlv(0x30, m.oid(1, 3, 6, 1, 5, 5, 7, 3, 1)), tlv(0x0c, []byte(text)))...)
	values := map[string]string{
		"a PGP key's header":            pgpArmor("PGP PUBLIC KEY BLOCK", []string{"Comment: " + text}, pgp),
		"an SSH2 key's header":          "---- BEGIN SSH2 PUBLIC KEY ----\nComment: \"" + text + "\"\n" + base64.StdEncoding.EncodeToString(m.sshKeyBlob()) + "\n---- END SSH2 PUBLIC KEY ----\n",
		"a PGP user id":                 pgpArmor("PGP PUBLIC KEY BLOCK", nil, m.pgpKey(text)),
		"a PGP signature's policy":      pgpArmor("PGP SIGNATURE", nil, pgpPacket(2, withPolicy)),
		"an SSH signature's space":      pemOf("SSH SIGNATURE", ns),
		"a certificate's name":          pemOf("CERTIFICATE", m.signed(tbsNamed(m, text))),
		"a certificate's key id":        pemOf("CERTIFICATE", keyID),
		"a certificate's comment":       pemOf("CERTIFICATE", comment),
		"a trusted certificate's alias": pemOf("TRUSTED CERTIFICATE", trusted),
	}
	for place, v := range values {
		got := redact.CutPublic(v)
		if !strings.Contains(got, text) {
			t.Errorf("%s: the text isnt given to the judge", place)
		}
		if strings.Contains(got, "BEGIN") {
			t.Errorf("%s: the block isnt proven public", place)
		}
	}
}

// check that each crafted structure is left as it is, so the judge reads it whole, even when it holds nothing the judge would find
func TestProofRejects(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	m := material{t}
	words := []byte("orders shipped daily")
	comment := tlv(0x30, tlv(0x30, m.oid(2, 16, 840, 1, 113730, 1, 13), tlv(0x04, tlv(0x16, words))))
	// a request attribute that isnt requested extensions, though it holds what requested extensions do
	attribute := m.signed(tlv(0x30, m.integer(0), m.name("shop"), m.brainpoolKey(), tlv(0xa0, tlv(0x30, m.oid(1, 2, 840, 113549, 1, 9, 7), tlv(0x31, comment)))))
	// signed data whose content type isnt data
	other := tlv(0x30, m.oid(1, 2, 840, 113549, 1, 7, 2), tlv(0xa0, tlv(0x30, m.integer(1), tlv(0x31), tlv(0x30, m.oid(1, 2, 840, 113549, 1, 7, 3)), tlv(0x31))))
	// a PGP signature with notation data
	sig := m.pgpSignature()
	notation := append(append([]byte{0x80, 0, 0, 0, 0, 4, 0, byte(len(words))}, "note"...), words...)
	hashed := append(append([]byte{byte(len(notation) + 1), 20}, notation...), sig[6:12]...)
	notated := append(binary.BigEndian.AppendUint16(append([]byte{}, sig[:4]...), uint16(len(hashed))), hashed...)
	notated = append(notated, sig[12:]...)
	// X9.42 parameters with the seed that checks them
	gp, gq, gg := m.group()
	seeded := tlv(0x30, m.bigInteger(gp), m.bigInteger(gg), m.bigInteger(gq), tlv(0x30, tlv(0x03, append([]byte{0}, m.random(20)...)), m.integer(5)))
	ek := m.must(x509.MarshalPKIXPublicKey(m.ecKey()))
	values := map[string]string{
		"a request's other attribute":     pemOf("CERTIFICATE REQUEST", attribute),
		"signed data of another type":     pemOf("PKCS7", other),
		"a PGP signature's notation":      pgpArmor("PGP SIGNATURE", nil, pgpPacket(2, notated)),
		"X9.42 parameters with a seed":    pemOf("X9.42 DH PARAMETERS", seeded),
		"an attribute certificate":        pemOf("ATTRIBUTE CERTIFICATE", m.signed(tlv(0x30, m.integer(1)))),
		"a public key under a CRL's name": pemOf("X509 CRL", ek),
		"a public key with a PEM header":  strings.Replace(pemOf("PUBLIC KEY", ek), "-----\n", "-----\nProc-Type: 4,ENCRYPTED\n\n", 1),
	}
	for kind, v := range values {
		if got := redact.CutPublic(v); got != v {
			t.Errorf("%s: left out as public", kind)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

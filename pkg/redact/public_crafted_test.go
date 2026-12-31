// checks that public material is kept only when its structure proves it public, never for its shape: a secret framed in the right ASN.1, OpenPGP or SSH wrapper,
// or carried in the parts of real public material its structure doesnt prove, armor headers, user ids, extensions, aliases and namespaces, is redacted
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
	"encoding/binary"
	"math/big"
	"strings"
	"testing"
	"testing/cryptotest"
	"time"
)

// token makes a token of 32 letters and digits, a capital, a small letter and a digit among them
func (m material) token() string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	b := m.random(32)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	b[0], b[1], b[2] = 'Q', 'z', '7'
	return string(b)
}

// certificateWith makes a certificate Go parses, P-256 signed, with one extension of the id and value
func (m material) certificateWith(id asn1.ObjectIdentifier, value []byte) []byte {
	return m.certificateWithExtension(pkix.Extension{Id: id, Value: value})
}

// certificateWithExtension makes a certificate Go parses, P-256 signed, with the one extension given
func (m material) certificateWithExtension(x pkix.Extension) []byte {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		m.t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "shop"}, NotBefore: time.Unix(0, 0), NotAfter: time.Unix(1<<31, 0),
		ExtraExtensions: []pkix.Extension{x}}
	return m.must(x509.CreateCertificate(rand.Reader, c, c, &k.PublicKey, k))
}

// tbsNamed is what a certificate signs, its subject's common name cn, of a brainpool key
func tbsNamed(m material, cn string) []byte {
	validity := tlv(0x30, tlv(0x17, []byte("260101000000Z")), tlv(0x17, []byte("360101000000Z")))
	return tlv(0x30, tlv(0xa0, m.integer(2)), m.integer(7), tlv(0x30, m.oid(1, 2, 840, 10045, 4, 3, 2)), m.name("acme-root"), validity, m.name(cn), m.brainpoolKey())
}

// pemWith writes b as a block of one type with header lines, then a blank line, as PGP armor and RFC 1421 PEM write them
func pemWith(typ string, headers []string, b []byte) string {
	block := pemOf(typ, b)
	if len(headers) == 0 {
		return block
	}
	begin, body, _ := strings.Cut(block, "\n")
	return begin + "\n" + strings.Join(headers, "\n") + "\n\n" + body
}

// check that a secret in what public material holds that its structure doesnt prove, or framed as public material, is redacted under a plain name, in every wrapper
// probe is the part of the value that must not survive
func TestCraftedPublicRedacted(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	m := material{t}
	secret := m.token()
	raw := m.random(32)
	ek, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sec1, pkcs8 := m.must(x509.MarshalECPrivateKey(ek)), m.must(x509.MarshalPKCS8PrivateKey(ek))
	pgp := m.pgpKey("acme release <release@shop.acme.example.com>")
	sshBlob := base64.StdEncoding.EncodeToString(m.sshKeyBlob())
	ecOID := m.oid(1, 2, 840, 10045, 2, 1)
	// a random secret framed as a public key, its algorithm then the secret as the key, and as a certificate, the secret as what was signed and as its signature
	fakeKey := tlv(0x30, tlv(0x30, ecOID), tlv(0x03, append([]byte{0}, raw...)))
	fakeKeyCurve := tlv(0x30, tlv(0x30, ecOID, m.oid(1, 2, 840, 10045, 3, 1, 7)), tlv(0x03, append([]byte{0, 4}, append(raw, raw...)...)))
	fakeCert := tlv(0x30, tlv(0x30, tlv(0x04, raw)), tlv(0x30, m.oid(1, 2, 840, 10045, 4, 3, 2)), tlv(0x03, append([]byte{0}, raw...)))
	fakeSigned := m.signed(tlv(0x30, tlv(0x04, raw)))
	unknownAlg := tlv(0x30, tlv(0x30, m.oid(1, 3, 6, 1, 4, 1, 55555, 9)), tlv(0x03, append([]byte{0}, raw...)))
	// a certificate of a key framed as public, and one whose signature is random bytes of no length a signature has
	tbs := func(key []byte) []byte {
		validity := tlv(0x30, tlv(0x17, []byte("260101000000Z")), tlv(0x17, []byte("360101000000Z")))
		return tlv(0x30, tlv(0xa0, m.integer(2)), m.integer(7), tlv(0x30, m.oid(1, 2, 840, 10045, 4, 3, 2)), m.name("acme-root"), validity, m.name("shop"), key)
	}
	certOfFakeKey := m.signed(tbs(fakeKey))
	badSignature := tlv(0x30, tbs(m.brainpoolKey()), tlv(0x30, m.oid(1, 2, 840, 10045, 4, 3, 2)), tlv(0x03, append([]byte{0}, raw...)))
	// OpenPGP: a key packet of random bytes, a key packet whose MPI claims more bits than it holds, a user id holding the secret, a notation holding it
	pgpRaw := pgpPacket(6, raw)
	pgpShort := pgpPacket(6, append([]byte{4, 0x66, 0, 0, 0, 1, 0x08, 0}, raw...))
	pgpUID := append(append([]byte{}, pgp...), pgpPacket(13, []byte("password="+secret))...)
	notation := append([]byte{0x80, 0, 0, 0}, binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(nil, 4), uint16(len(secret)))...)
	notation = append(append(notation, "note"...), secret...)
	sig := m.pgpSignature()
	hashed := append(append([]byte{byte(len(notation) + 1), 20}, notation...), sig[6:12]...)
	notated := append(binary.BigEndian.AppendUint16(append([]byte{}, sig[:4]...), uint16(len(hashed))), hashed...)
	notated = append(notated, sig[12:]...)
	// SSH: an OpenSSH private key in an SSH2 block, the secret as an RSA modulus too short for one, and as an SSH signature's namespace
	openssh := append(sshString([]byte("ssh-rsa")), sshString(append([]byte("openssh-key-v1\x00"), sshString([]byte(secret))...))...)
	odd := append([]byte{}, raw...)
	odd[0], odd[31] = odd[0]&0x7f|0x40, odd[31]|1
	shortRSA := append(append(sshString([]byte("ssh-rsa")), sshString([]byte{1, 0, 1})...), sshString(odd)...)
	// a private key written as an RSA modulus, an OpenSSH key's bytes and PEM text, each long enough for one and odd
	modulus := func(b []byte) []byte {
		b = append(append([]byte{}, b...), make([]byte, max(0, 129-len(b)))...)
		b[len(b)-1] |= 1
		return append(append(sshString([]byte("ssh-rsa")), sshString([]byte{1, 0, 1})...), sshString(b)...)
	}
	opensshModulus := modulus(append([]byte("openssh-key-v1\x00"), m.random(120)...))
	pemModulus := modulus([]byte(pemOf("PRIVATE KEY", pkcs8)))
	textModulus := modulus([]byte(strings.Repeat("password="+secret+" ", 4)))
	nsSig := m.sshSignature()
	nsSig = append(append(append([]byte{}, nsSig[:10+4+len(m.sshKeyBlob())]...), sshString([]byte("password="+secret))...), nsSig[10+4+len(m.sshKeyBlob())+4+4:]...)
	// X.509: a certificate whose extension holds a private key as PEM text, as base64, as DER, or the secret as text, and a critical extension of no known kind holding raw bytes
	pemText := m.must(asn1.Marshal(pemOf("PRIVATE KEY", pkcs8)))
	b64Text := m.must(asn1.Marshal(base64.StdEncoding.EncodeToString(pkcs8)))
	secretText := m.must(asn1.Marshal("password=" + secret))
	private := asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 55555, 1}
	withPEM, withB64, withDER, withText, withRaw := m.certificateWith(private, pemText), m.certificateWith(private, b64Text), m.certificateWith(private, sec1),
		m.certificateWith(private, secretText), m.certificateWithExtension(pkix.Extension{Id: private, Critical: true, Value: m.must(asn1.Marshal(raw))})
	// a known extension, Netscape's comment, holding the secret as text, and a certificate whose organization is the secret
	withComment := m.certificateWith(asn1.ObjectIdentifier{2, 16, 840, 1, 113730, 1, 13}, secretText)
	withName := m.signed(tbsNamed(m, "password="+secret))
	// a request with a challenge password, a trusted certificate whose alias is the secret, signed data with content, and DH parameters of no prime
	request := m.signed(tlv(0x30, m.integer(0), m.name("shop"), m.brainpoolKey(),
		tlv(0xa0, tlv(0x30, m.oid(1, 2, 840, 113549, 1, 9, 7), tlv(0x31, tlv(0x0c, []byte(secret)))))))
	trusted := append(m.certificate(), tlv(0x30, tlv(0x30, m.oid(1, 3, 6, 1, 5, 5, 7, 3, 1)), tlv(0x0c, []byte("password="+secret)))...)
	withContent := tlv(0x30, m.oid(1, 2, 840, 113549, 1, 7, 2), tlv(0xa0, tlv(0x30, m.integer(1), tlv(0x31), tlv(0x30, m.oid(1, 2, 840, 113549, 1, 7, 1),
		tlv(0xa0, tlv(0x04, []byte(secret)))), tlv(0x31))))
	// a random odd 1024-bit number is prime about once in 355 draws, so its made a multiple of 3, then checked with math/big
	n := new(big.Int).SetBytes(append(append([]byte{0x80 | raw[0]}, raw[1:]...), m.random(96)...))
	n.Sub(n, new(big.Int).Mod(n, big.NewInt(6))).Add(n, big.NewInt(3))
	if n.BitLen() != 1024 || n.ProbablyPrime(20) {
		t.Fatalf("DH parameters of no prime have a %d-bit prime", n.BitLen())
	}
	notPrime := tlv(0x30, tlv(0x02, append([]byte{0}, n.Bytes()...)), m.integer(2))
	// a challenge password of plain words, a password the judge wouldnt find alone
	wordRequest := m.signed(tlv(0x30, m.integer(0), m.name("shop"), m.brainpoolKey(),
		tlv(0xa0, tlv(0x30, m.oid(1, 2, 840, 113549, 1, 9, 7), tlv(0x31, tlv(0x0c, []byte("orders shipped daily")))))))
	// a private key in a key id, an OCTET STRING of base64 and of PEM text, and a password there
	keyID := func(v []byte) []byte {
		return m.certificateWith(asn1.ObjectIdentifier{2, 5, 29, 14}, m.must(asn1.Marshal(v)))
	}
	idB64, idPEM, idText := keyID([]byte(base64.StdEncoding.EncodeToString(pkcs8))), keyID([]byte(pemOf("PRIVATE KEY", pkcs8))), keyID([]byte("password="+secret))
	idPrefixed := keyID([]byte("\x00v" + base64.StdEncoding.EncodeToString(pkcs8)))
	// an Ed25519 key and a signature that are text
	textKey := tlv(0x30, tlv(0x30, m.oid(1, 3, 101, 112)), tlv(0x03, append([]byte{0}, secret...)))
	b64 := base64.StdEncoding.EncodeToString
	// a real key whose checksum is another key's
	badSum := pgpArmor("PGP PUBLIC KEY BLOCK", nil, pgp)
	badSum = badSum[:strings.LastIndex(badSum, "\n=")+2] + base64.StdEncoding.EncodeToString([]byte{0xde, 0xad, 0x00}) + "\n-----END PGP PUBLIC KEY BLOCK-----\n"
	cases := []struct{ name, value, probe string }{
		{"a PGP key's Comment header", pemWith("PGP PUBLIC KEY BLOCK", []string{"Version: shop", "Comment: " + secret}, pgp), secret},
		{"a PGP key's header with a password", pemWith("PGP PUBLIC KEY BLOCK", []string{"Comment: password: " + secret}, pgp), secret},
		{"a header line inside a PGP key's base64", strings.Replace(pemWith("PGP PUBLIC KEY BLOCK", []string{"Version: shop"}, pgp), "\n-----END", "\ntoken: "+secret+"\n-----END", 1), secret},
		{"an SSH2 key's Comment header", "---- BEGIN SSH2 PUBLIC KEY ----\nComment: \"" + secret + "\"\n" + sshBlob + "\n---- END SSH2 PUBLIC KEY ----\n", secret},
		{"an SSH2 key's own header", "---- BEGIN SSH2 PUBLIC KEY ----\nx-api-key: " + secret + "\n" + sshBlob + "\n---- END SSH2 PUBLIC KEY ----\n", secret},
		{"a certificate's PEM headers", pemWith("CERTIFICATE", []string{"Proc-Type: 4,ENCRYPTED", "Comment: " + secret}, m.certificate()), secret},
		{"raw bytes as a public key with no curve", pemOf("PUBLIC KEY", fakeKey), b64(fakeKey)},
		{"raw bytes as a P-256 point off the curve", pemOf("PUBLIC KEY", fakeKeyCurve), b64(fakeKeyCurve)},
		{"raw bytes as a public key of an unknown algorithm", pemOf("PUBLIC KEY", unknownAlg), b64(unknownAlg)},
		{"raw bytes as a certificate", pemOf("CERTIFICATE", fakeCert), b64(fakeCert)},
		{"raw bytes as bare base64 of a certificate", "value: " + b64(fakeCert), b64(fakeCert)},
		{"raw bytes as what a certificate signs", pemOf("CERTIFICATE", fakeSigned), b64(fakeSigned)},
		{"a certificate of a framed key", pemOf("CERTIFICATE", certOfFakeKey), b64(certOfFakeKey)},
		{"a certificate of a signature no algorithm makes", pemOf("CERTIFICATE", badSignature), b64(badSignature)},
		{"raw bytes as a PGP key packet", pemOf("PGP PUBLIC KEY BLOCK", pgpRaw), b64(pgpRaw)},
		{"a PGP key whose MPI is short", pemOf("PGP PUBLIC KEY BLOCK", pgpShort), b64(pgpShort)},
		{"a PGP user id", pgpArmor("PGP PUBLIC KEY BLOCK", nil, pgpUID), secret},
		{"a PGP signature's notation", pgpArmor("PGP SIGNATURE", nil, pgpPacket(2, notated)), b64(pgpPacket(2, notated))[:40]},
		{"a PGP key whose checksum doesnt match", badSum, badSum[strings.Index(badSum, "\n\n")+2:][:40]},
		{"an OpenSSH private key in an SSH2 block", "---- BEGIN SSH2 PUBLIC KEY ----\n" + b64(openssh) + "\n---- END SSH2 PUBLIC KEY ----\n", b64(openssh)},
		{"raw bytes as an RSA modulus", "ssh-rsa " + b64(shortRSA) + " deploy@shop\n", b64(shortRSA)},
		{"raw bytes as a bare RSA key", b64(shortRSA), b64(shortRSA)},
		{"an SSH signature's namespace", pemOf("SSH SIGNATURE", nsSig), secret},
		{"PEM private key text in a certificate's extension", pemOf("CERTIFICATE", withPEM), b64(withPEM)[:60]},
		{"base64 private key text in a certificate's extension", pemOf("CERTIFICATE", withB64), b64(withB64)[:60]},
		{"a SEC1 key in a certificate's extension", pemOf("CERTIFICATE", withDER), b64(withDER)[:60]},
		{"a password in a certificate's extension", pemOf("CERTIFICATE", withText), b64(withText)[:60]},
		{"a password in a bare certificate's extension", "ca: " + b64(withText), b64(withText)[:60]},
		{"a password in a certificate's comment", pemOf("CERTIFICATE", withComment), secret},
		{"a password in a certificate's name", pemOf("CERTIFICATE", withName), secret},
		{"raw bytes in a critical extension of no known kind", pemOf("CERTIFICATE", withRaw), b64(withRaw)[:60]},
		{"a request's challenge password", pemOf("CERTIFICATE REQUEST", request), b64(request)[:60]},
		{"a trusted certificate's alias", pemOf("TRUSTED CERTIFICATE", trusted), b64(trusted)[:60]},
		{"signed data with content", pemOf("PKCS7", withContent), b64(withContent)},
		{"raw bytes as DH parameters", pemOf("DH PARAMETERS", notPrime), b64(notPrime)[:60]},
		{"a challenge password of plain words", pemOf("CERTIFICATE REQUEST", wordRequest), b64(wordRequest)[:60]},
		{"base64 private key text in a key id", pemOf("CERTIFICATE", idB64), b64(idB64)[:60]},
		{"PEM private key text in a key id", pemOf("CERTIFICATE", idPEM), b64(idPEM)[:60]},
		{"base64 private key text after a byte and a letter in a key id", pemOf("CERTIFICATE", idPrefixed), b64(idPrefixed)[:60]},
		{"a password in a key id", pemOf("CERTIFICATE", idText), secret},
		{"an OpenSSH key as an RSA modulus", "ssh-rsa " + b64(opensshModulus) + " deploy@shop\n", b64(opensshModulus)[:60]},
		{"PEM private key text as an RSA modulus", "ssh-rsa " + b64(pemModulus) + " deploy@shop\n", b64(pemModulus)[:60]},
		{"a password as an RSA modulus", b64(textModulus), b64(textModulus)[:60]},
		{"a secret as an Ed25519 key", pemOf("PUBLIC KEY", textKey), b64(textKey)},
		{"a secret beside an SSH key, no space", sshBlob + secret, secret},
	}
	for _, c := range cases {
		for how, wrap := range wrappers {
			w := wrap(c.value)
			for _, name := range plainNames {
				got := publicData(t, map[string]string{name: w})[name].(string)
				if got == w || strings.Contains(got, c.probe) {
					t.Errorf("%s, %s: kept under %s", c.name, how, name)
				}
			}
		}
	}
}

// check that the same material without the secret is kept, so the cases above fail for the secret, not for the wrapper
func TestCraftedPublicControls(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	m := material{t}
	pgp := m.pgpKey("acme release <release@shop.acme.example.com>")
	controls := map[string]string{
		"a PGP key with plain headers": pgpArmor("PGP PUBLIC KEY BLOCK", []string{"Version: shop", "Comment: acme release key"}, pgp),
		"an SSH2 key with a comment":   "---- BEGIN SSH2 PUBLIC KEY ----\nComment: \"deploy@shop\"\n" + base64.StdEncoding.EncodeToString(m.sshKeyBlob()) + "\n---- END SSH2 PUBLIC KEY ----\n",
		"an SSH signature":             pemOf("SSH SIGNATURE", m.sshSignature()),
		"a certificate with a URL":     pemOf("CERTIFICATE", m.certificateWith(asn1.ObjectIdentifier{2, 5, 29, 31}, m.must(asn1.Marshal("http://crl.shop.acme.example.com/root.crl")))),
		// an extension of no known kind, not critical, is walked like any other, so a hash in one, as Chunghwa's hashed root is, is kept as a key id in a known one is
		"a certificate with a hash in an extension of no known kind": pemOf("CERTIFICATE", m.certificateWith(asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 55555, 1}, m.must(asn1.Marshal(m.random(32))))),
	}
	for kind, v := range controls {
		for _, name := range plainNames {
			if got := publicData(t, map[string]string{name: v})[name]; got != v {
				t.Errorf("%s: redacted under %s", kind, name)
			}
		}
	}
}

// check that a private key with random parts, brainpool SEC1 and encrypted PKCS#8, is redacted under every public block name and bare in many draws,
// since a key is a secret by its structure, never by how random its base64 looks, which a draw in a few hundred didnt
func TestMislabeledKeyRedacted(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	m := material{t}
	for range 200 {
		keys := map[string][]byte{
			"brainpool SEC1":   tlv(0x30, m.integer(1), tlv(0x04, m.random(32)), tlv(0xa0, m.oid(1, 3, 36, 3, 3, 2, 8, 1, 1, 7))),
			"encrypted PKCS#8": tlv(0x30, tlv(0x30, m.oid(1, 2, 840, 113549, 1, 5, 13)), tlv(0x04, m.random(64))),
		}
		for kind, key := range keys {
			forms := []string{base64.StdEncoding.EncodeToString(key)}
			for _, label := range publicLabels {
				forms = append(forms, pemOf(label, key))
			}
			for _, w := range forms {
				if got := publicData(t, map[string]string{"note": w})["note"]; got == w {
					t.Fatalf("a %s key is kept as %.40q", kind, w)
				}
			}
		}
	}
}

// check that an SSH signature cut short after its version, as a bad paste leaves one, goes through Process without crashing it
func TestCutSSHSignatureProcessed(t *testing.T) {
	b := append([]byte("SSHSIG"), 0, 0, 0, 1)
	v := "-----BEGIN SSH SIGNATURE-----\n" + base64.StdEncoding.EncodeToString(b) + "\n-----END SSH SIGNATURE-----\n"
	publicData(t, map[string]string{"ca.crt": v})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

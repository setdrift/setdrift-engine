// checks that a token in any primitive of proven public material is redacted: each primitive is checked to its type's grammar or held for the judge,
// a time, a serial, a BOOLEAN, an INTEGER in an extension, a key id, bytes that dont parse, a unique id, a signer's serial and time,
// PGP subpackets of fixed form and an SSH security key's application, in X.509 certificates, requests and CRLs, PKCS7, PGP and SSH
// every token is made when the test runs, so no secret scanner flags this file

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

// ecSPKI makes a P-256 public key's DER
func (m material) ecSPKI() []byte {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		m.t.Fatal(err)
	}
	return m.must(x509.MarshalPKIXPublicKey(&k.PublicKey))
}

// tbsWith makes what a v3 certificate signs, the serial and validity given or plain ones, then the fields after its key
func (m material) tbsWith(serial, validity []byte, after ...[]byte) []byte {
	if serial == nil {
		serial = m.integer(7)
	}
	if validity == nil {
		validity = tlv(0x30, tlv(0x17, []byte("260101000000Z")), tlv(0x17, []byte("360101000000Z")))
	}
	parts := [][]byte{tlv(0xa0, m.integer(2)), serial, tlv(0x30, m.oid(1, 2, 840, 10045, 4, 3, 2)), m.name("acme-root"), validity, m.name("shop.acme.example.com"), m.ecSPKI()}
	return tlv(0x30, append(parts, after...)...)
}

// extension makes an X.509 extension of the id and value, with the critical flag when its given
func extension(id, value, critical []byte) []byte {
	if critical != nil {
		return tlv(0x30, id, critical, tlv(0x04, value))
	}
	return tlv(0x30, id, tlv(0x04, value))
}

// primitiveCases are values whose token rides in a primitive a proof accepts as structure, each a value and whether its PEM block can be written bare too
func (m material) primitiveCases() map[string]struct {
	value string
	bare  bool
} {
	tok := m.token()
	// short is a piece no longer than a key's bytes may hold as text, so only a grammar catches it
	short := tok[:12]
	exts := func(e ...[]byte) []byte { return tlv(0xa3, tlv(0x30, e...)) }
	cert := func(tbs []byte) string { return pemOf("CERTIFICATE", m.signed(tbs)) }
	time2 := func(t []byte) []byte { return tlv(0x30, tlv(0x17, []byte("260101000000Z")), t) }
	basic, ski, san, usage := m.oid(2, 5, 29, 19), m.oid(2, 5, 29, 14), m.oid(2, 5, 29, 17), m.oid(2, 5, 29, 15)
	unknown := m.oid(1, 3, 6, 1, 4, 1, 55555, 2)

	// PGP signatures with the token in a subpacket of fixed form
	pgpSig := func(hashedExtra []byte) []byte { return m.pgpSig(8, hashedExtra) }
	sp39 := append([]byte{33, 39}, tok...)

	sp33 := append([]byte{22, 33, 4}, tok[:20]...)
	sp12 := append([]byte{23, 12, 0x80, 22}, tok[:20]...)
	// PGP signatures with a notation that isnt the salt exactly, of SHA-512, whose salt is 32 bytes, unless the case says
	salt := "salt" + "@notations.openpgpjs.org"
	sha512Sig := func(sp []byte) string { return pgpArmor("PGP SIGNATURE", nil, pgpPacket(2, m.pgpSig(10, sp))) }

	// PKCS7 signed data whose one signer has the serial and signing time given
	signer := func(serial, signingTime []byte) []byte {
		parts := [][]byte{m.integer(1), tlv(0x30, m.name("acme-root"), serial), tlv(0x30, m.oid(2, 16, 840, 1, 101, 3, 4, 2, 1))}
		if signingTime != nil {
			parts = append(parts, tlv(0xa0, tlv(0x30, m.oid(1, 2, 840, 113549, 1, 9, 5), tlv(0x31, signingTime))))
		}
		parts = append(parts, tlv(0x30, m.oid(1, 2, 840, 10045, 4, 3, 2)), tlv(0x04, m.signature(m.random(32))))
		return tlv(0x30, parts...)
	}
	p7 := func(s []byte) string {
		sd := tlv(0x30, m.integer(1), tlv(0x31, tlv(0x30, m.oid(2, 16, 840, 1, 101, 3, 4, 2, 1))), tlv(0x30, m.oid(1, 2, 840, 113549, 1, 7, 1)),
			tlv(0xa0, m.certificate()), tlv(0x31, s))
		return pemOf("PKCS7", tlv(0x30, m.oid(1, 2, 840, 113549, 1, 7, 2), tlv(0xa0, sd)))
	}

	// a request asking for basic constraints whose path length is the token
	csr := m.signed(tlv(0x30, m.integer(0), m.name("shop"), m.ecSPKI(),
		tlv(0xa0, tlv(0x30, m.oid(1, 2, 840, 113549, 1, 9, 14), tlv(0x31, tlv(0x30, extension(basic, tlv(0x30, []byte{1, 1, 0xff}, tlv(0x02, []byte(short))), nil)))))))

	// CRLs Go parses, one revoking a serial that is the token, one with an extension of no known kind holding it as an INTEGER
	crlKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		m.t.Fatal(err)
	}
	issuer := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "acme-root"}, KeyUsage: x509.KeyUsageCRLSign, SubjectKeyId: []byte{1, 2, 3, 4},
		NotBefore: time.Unix(0, 0), NotAfter: time.Unix(1<<31, 0), BasicConstraintsValid: true, IsCA: true}
	crl := func(t *x509.RevocationList) string {
		t.Number, t.ThisUpdate, t.NextUpdate = big.NewInt(1), time.Unix(1<<30, 0), time.Unix(1<<31, 0)
		return pemOf("X509 CRL", m.must(x509.CreateRevocationList(rand.Reader, t, issuer, crlKey)))
	}
	crlSerial := crl(&x509.RevocationList{RevokedCertificateEntries: []x509.RevocationListEntry{{SerialNumber: new(big.Int).SetBytes([]byte(tok)), RevocationTime: time.Unix(1<<30, 0)}}})
	crlExt := crl(&x509.RevocationList{ExtraExtensions: []pkix.Extension{{Id: asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 55555, 3}, Value: tlv(0x02, []byte(tok))}}})

	// an SSH security key whose application is ssh: then the token, in authorized_keys form and bare
	skKey := append(append(sshString([]byte("sk-ssh-ed25519@"+"openssh.com")), sshString(m.random(32))...), sshString([]byte("ssh:"+tok))...)

	type c = struct {
		value string
		bare  bool
	}
	return map[string]c{
		"a validity GeneralizedTime that is the token":         {cert(m.tbsWith(nil, time2(tlv(0x18, []byte(tok))))), true},
		"a validity UTCTime that is a password":                {cert(m.tbsWith(nil, tlv(0x30, tlv(0x17, []byte("password="+tok)), tlv(0x17, []byte("360101000000Z"))))), true},
		"a validity UTCTime that is a short piece":             {cert(m.tbsWith(nil, time2(tlv(0x17, []byte(short))))), true},
		"a serial of 21 token characters":                      {cert(m.tbsWith(tlv(0x02, []byte(tok[:21])), nil)), true},
		"a serial of a short piece and padding past 20 bytes":  {cert(m.tbsWith(tlv(0x02, append([]byte(short), m.random(10)...)), nil)), true},
		"a path length that is the token":                      {cert(m.tbsWith(nil, nil, exts(extension(basic, tlv(0x30, []byte{1, 1, 0xff}, tlv(0x02, []byte(tok))), nil)))), true},
		"a path length that is a short piece":                  {cert(m.tbsWith(nil, nil, exts(extension(basic, tlv(0x30, []byte{1, 1, 0xff}, tlv(0x02, []byte(short))), nil)))), true},
		"a key id of a zero byte then the token":               {cert(m.tbsWith(nil, nil, exts(extension(ski, tlv(0x04, append([]byte{0}, tok...)), nil)))), true},
		"alternative names that dont parse, then the token":    {cert(m.tbsWith(nil, nil, exts(extension(san, tlv(0x30, append([]byte{0x04, 0xff}, tok...)), nil)))), true},
		"a critical flag that is the token":                    {cert(m.tbsWith(nil, nil, exts(extension(usage, []byte{3, 2, 5, 0xa0}, tlv(0x01, []byte(tok)))))), true},
		"a critical flag that is a short piece":                {cert(m.tbsWith(nil, nil, exts(extension(usage, []byte{3, 2, 5, 0xa0}, tlv(0x01, []byte(short)))))), true},
		"an issuer unique id of a zero byte then the token":    {cert(m.tbsWith(nil, nil, tlv(0x81, append([]byte{0}, tok...)))), true},
		"an extension of no known kind holding the token":      {cert(m.tbsWith(nil, nil, exts(extension(unknown, tlv(0x30, tlv(0x02, []byte(tok))), nil)))), true},
		"a critical extension of no known kind, raw bytes":     {cert(m.tbsWith(nil, nil, exts(extension(unknown, tlv(0x04, m.random(32)), []byte{1, 1, 0xff})))), true},
		"a BMPString name that is the token":                   {cert(m.tbsWith(nil, nil, exts(extension(san, tlv(0x30, tlv(0xa4, m.nameOf(tlv(0x1e, bmp(tok))))), nil)))), true},
		"a request's path length that is a short piece":        {pemOf("CERTIFICATE REQUEST", csr), true},
		"a CRL revoking a serial that is the token":            {crlSerial, true},
		"a CRL extension of no known kind holding the token":   {crlExt, true},
		"a PKCS7 signer serial that is the token":              {p7(signer(tlv(0x02, []byte(tok)), nil)), false},
		"a PKCS7 signing time that is the token":               {p7(signer(m.integer(7), tlv(0x18, []byte(tok)))), false},
		"a PKCS7 signing time that is a short piece":           {p7(signer(m.integer(7), tlv(0x17, []byte(short)))), false},
		"a PGP signature's AEAD preferences that are a token":  {pgpArmor("PGP SIGNATURE", nil, pgpPacket(2, pgpSig(sp39))), false},
		"a PGP issuer fingerprint that is the token":           {pgpArmor("PGP SIGNATURE", nil, pgpPacket(2, pgpSig(sp33))), false},
		"a PGP revocation key that is the token":               {pgpArmor("PGP SIGNATURE", nil, pgpPacket(2, pgpSig(sp12))), false},
		"an SSH security key's application in authorized_keys": {"sk-ssh-ed25519@" + "openssh.com " + base64.StdEncoding.EncodeToString(skKey) + " deploy@shop", false},
		"an SSH security key's application, bare":              {base64.StdEncoding.EncodeToString(skKey), false},
		// a string whose decode replaces its bytes, ASCII under a BMPString's or UniversalString's tag, or a short piece, is read as written too
		"a BMPString name that is the token as ASCII":          {cert(m.tbsWith(nil, nil, exts(extension(san, tlv(0x30, tlv(0xa4, m.nameOf(tlv(0x1e, []byte(tok))))), nil)))), true},
		"a BMPString name that is a short piece as ASCII":      {cert(m.tbsWith(nil, nil, exts(extension(san, tlv(0x30, tlv(0xa4, m.nameOf(tlv(0x1e, []byte("password="+short))))), nil)))), true},
		"a UniversalString name that is the token as ASCII":    {cert(m.tbsWith(nil, nil, exts(extension(san, tlv(0x30, tlv(0xa4, m.nameOf(tlv(0x1c, []byte(tok))))), nil)))), true},
		"a subject BMPString organization, the token as ASCII": {pemOf("CERTIFICATE", m.signed(m.tbsSubject(m.nameOf(tlv(0x1e, []byte(tok)))))), true},
		"a subject UniversalString, the token as ASCII":        {pemOf("CERTIFICATE", m.signed(m.tbsSubject(m.nameOf(tlv(0x1c, []byte(tok)))))), true},
		// a notation that isnt the salt exactly: the token as the salt, a salt marked human readable, of a length its hash doesnt take, with more after it,
		// another name, and the salt's name in a human-readable notation of another value
		"a PGP salt notation whose salt is the token":           {sha512Sig(pgpNotation(0, salt, []byte(tok))), false},
		"a PGP salt notation marked human readable":             {sha512Sig(pgpNotation(0x80, salt, m.random(32))), false},
		"a PGP salt notation of a length its hash doesnt take":  {sha512Sig(pgpNotation(0, salt, m.random(16))), false},
		"a PGP salt notation with the token after it":           {sha512Sig(append(pgpNotation(0, salt, m.random(32)), append([]byte{33, 39}, tok...)...)), false},
		"a PGP salt notation with a short piece past its value": {sha512Sig(saltPast(salt, m.random(32), short)), false},
		"a PGP notation of another name":                        {sha512Sig(pgpNotation(0, "salt"+"@notations.acme.example.com", m.random(32))), false},
		"a PGP human-readable notation holding the token":       {sha512Sig(pgpNotation(0x80, "proof"+"@shop.acme.example.com", []byte("https://shop.acme.example.com/"+tok))), false},
	}
}

// pgpSig makes a v4 EdDSA signature body of the hash, its hashed subpackets a creation time then those given, its unhashed an issuer
func (m material) pgpSig(hash byte, hashedExtra []byte) []byte {
	hashed := append(append([]byte{5, 2}, m.random(4)...), hashedExtra...)
	unhashed := append([]byte{9, 16}, m.random(8)...)
	body := []byte{4, 0x13, 22, hash}
	body = append(binary.BigEndian.AppendUint16(body, uint16(len(hashed))), hashed...)
	body = append(binary.BigEndian.AppendUint16(body, uint16(len(unhashed))), unhashed...)
	body = append(body, m.random(2)...)
	return append(append(body, pgpMPI(append([]byte{0x80}, m.random(31)...))...), pgpMPI(append([]byte{0x80}, m.random(31)...))...)
}

// pgpNotation makes a notation subpacket, its length, its type, 20, the flags' first byte, the name and the value
func pgpNotation(flag byte, name string, value []byte) []byte {
	v := binary.BigEndian.AppendUint16([]byte{flag, 0, 0, 0}, uint16(len(name)))
	v = append(binary.BigEndian.AppendUint16(v, uint16(len(value))), name...)
	v = append(v, value...)
	return append([]byte{byte(len(v) + 1), 20}, v...)
}

// saltPast makes a salt notation subpacket whose value is salt, with more bytes after the value inside the subpacket
func saltPast(name string, salt []byte, more string) []byte {
	sp := pgpNotation(0, name, salt)
	sp = append(sp, more...)
	sp[0] += byte(len(more))
	return sp
}

// tbsSubject is tbsWith of a certificate whose subject is the name given
func (m material) tbsSubject(subject []byte) []byte {
	validity := tlv(0x30, tlv(0x17, []byte("260101000000Z")), tlv(0x17, []byte("360101000000Z")))
	return tlv(0x30, tlv(0xa0, m.integer(2)), m.integer(7), tlv(0x30, m.oid(1, 2, 840, 10045, 4, 3, 2)), m.name("acme-root"), validity, subject, m.ecSPKI())
}

// bmp writes s as a BMPString's bytes, UTF-16 big-endian
func bmp(s string) []byte {
	var b []byte
	for _, r := range s {
		b = append(b, byte(r>>8), byte(r))
	}
	return b
}

// utf32 writes s as a UniversalString's bytes, UTF-32 big-endian
func utf32(s string) []byte {
	var b []byte
	for _, r := range s {
		b = binary.BigEndian.AppendUint32(b, uint32(r))
	}
	return b
}

// bareOf gives back a PEM block's base64 on one line, with no PEM lines, as a certificate in XML is
func bareOf(v string) string {
	_, body, _ := strings.Cut(v, "\n")
	body, _, _ = strings.Cut(body, "-----END")
	return strings.ReplaceAll(body, "\n", "")
}

// check that a token in any primitive of public material is redacted, as a block and bare
func TestPrimitiveTokenRedacted(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	m := material{t}
	for name, c := range m.primitiveCases() {
		forms := map[string]string{"as written": c.value}
		if c.bare {
			forms["bare"] = bareOf(c.value)
		}
		for form, v := range forms {
			if got := publicData(t, map[string]string{"ca.crt": v})["ca.crt"]; got == v {
				t.Errorf("%s, %s: kept", name, form)
			}
		}
	}
}

// check that the same structures without a token are kept, so the cases above fail for the token, not for the structure
func TestPrimitiveControlsKept(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	m := material{t}
	exts := func(e ...[]byte) []byte { return tlv(0xa3, tlv(0x30, e...)) }
	cert := func(tbs []byte) string { return pemOf("CERTIFICATE", m.signed(tbs)) }
	skKey := append(append(sshString([]byte("sk-ssh-ed25519@"+"openssh.com")), sshString(m.random(32))...), sshString([]byte("ssh:"))...)
	salt := "salt" + "@notations.openpgpjs.org"
	controls := map[string]string{
		"a plain certificate":               cert(m.tbsWith(nil, nil)),
		"a GeneralizedTime with a fraction": cert(m.tbsWith(nil, tlv(0x30, tlv(0x18, []byte("20260101000000.5Z")), tlv(0x18, []byte("20360101000000Z"))))),
		"a 20-byte serial":                  cert(m.tbsWith(tlv(0x02, append([]byte{0x7f}, m.random(19)...)), nil)),
		"a path length of 3, critical":      cert(m.tbsWith(nil, nil, exts(extension(m.oid(2, 5, 29, 19), tlv(0x30, []byte{1, 1, 0xff}, m.integer(3)), []byte{1, 1, 0xff})))),
		// a key id's random bytes can parse as DER by chance, a broken time or flag inside is held, never refuses the proof
		"a key id that parses as a broken time": cert(m.tbsWith(nil, nil, exts(extension(m.oid(2, 5, 29, 14), tlv(0x04, tlv(0x30, tlv(0x17, []byte{0xff, 0xfe}), tlv(0x01, []byte{7, 7}))), nil)))),
		"a random key id":                       cert(m.tbsWith(nil, nil, exts(extension(m.oid(2, 5, 29, 14), tlv(0x04, m.random(20)), nil)))),
		"an extension of no known kind, hash":   cert(m.tbsWith(nil, nil, exts(extension(m.oid(2, 23, 42, 7, 0), tlv(0x30, m.integer(0), tlv(0x04, m.random(32))), nil)))),
		"a BMPString organization":              cert(m.tbsWith(nil, nil, exts(extension(m.oid(2, 5, 29, 17), tlv(0x30, tlv(0xa4, m.nameOf(tlv(0x1e, bmp("Acme Shop Root"))))), nil)))),
		"an SSH security key":                   "sk-ssh-ed25519@" + "openssh.com " + base64.StdEncoding.EncodeToString(skKey) + " deploy@shop",
		"a UniversalString organization":        pemOf("CERTIFICATE", m.signed(m.tbsSubject(m.nameOf(tlv(0x1c, utf32("Acme Shop Root")))))),
		"a subject BMPString organization":      pemOf("CERTIFICATE", m.signed(m.tbsSubject(m.nameOf(tlv(0x1e, bmp("Acme Shop Root")))))),
		// the salt OpenPGP.js, Proton and GopenPGP write, of each hash's length, SHA-256, SHA-384 and SHA-512
		"a PGP salt notation, SHA-256": pgpArmor("PGP SIGNATURE", nil, pgpPacket(2, m.pgpSig(8, pgpNotation(0, salt, m.random(16))))),
		"a PGP salt notation, SHA-384": pgpArmor("PGP SIGNATURE", nil, pgpPacket(2, m.pgpSig(9, pgpNotation(0, salt, m.random(24))))),
		"a PGP salt notation, SHA-512": pgpArmor("PGP SIGNATURE", nil, pgpPacket(2, m.pgpSig(10, pgpNotation(0, salt, m.random(32))))),
	}
	for name, v := range controls {
		for _, form := range []string{v, bareOf(v)} {
			// an SSH key and PGP armor have no bare form
			if (strings.HasPrefix(v, "sk-") || strings.Contains(v, "BEGIN PGP ")) && form != v {
				continue
			}
			if got := publicData(t, map[string]string{"ca.crt": form})["ca.crt"]; got != form {
				t.Errorf("%s: redacted", name)
			}
		}
	}
}

// nameOf makes an X.509 name whose one attribute, an organization, has the string value given as DER
func (m material) nameOf(value []byte) []byte {
	return tlv(0x30, tlv(0x31, tlv(0x30, m.oid(2, 5, 4, 10), value)))
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// checks that public material is kept as public only when it parses as what it says it is: a certificate, a chain in any line endings,
// a public key of every PEM type, a signature or an SSH key, as written, base64 or after a flag, and that no private key passes as public in any of those wrappers
// every value is made when the test runs, so no secret scanner flags this file

package redact_test

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"testing/cryptotest"
	"time"
)

// plainNames are names that say nothing about their value
var plainNames = []string{"note", "config", "ca.crt", "data.txt"}

// publicData runs the redactor on a ConfigMap holding data and gives back the data after it
func publicData(t *testing.T, data map[string]string) map[string]any {
	t.Helper()
	d, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	o := process(t, `{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "api", "namespace": "shop"}, "data": `+string(d)+`}`)
	return o.Object["data"].(map[string]any)
}

// pemOf writes b as a PEM block of one type
func pemOf(typ string, b []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: b}))
}

// tlv is one DER value of a tag, holding the values after it, written one after another
func tlv(tag byte, in ...[]byte) []byte {
	var body []byte
	for _, b := range in {
		body = append(body, b...)
	}
	n := len(body)
	switch {
	case n < 0x80:
		return append([]byte{tag, byte(n)}, body...)
	case n < 0x100:
		return append([]byte{tag, 0x81, byte(n)}, body...)
	default:
		return append([]byte{tag, 0x82, byte(n >> 8), byte(n)}, body...)
	}
}

// sshString is one SSH wire string, its length then its bytes
func sshString(b []byte) []byte {
	return append(binary.BigEndian.AppendUint32(nil, uint32(len(b))), b...)
}

// material makes the public material and private keys the tests use, each when the test runs
type material struct {
	t *testing.T
}

// must gives back b, failing the test on err
func (m material) must(b []byte, err error) []byte {
	m.t.Helper()
	if err != nil {
		m.t.Fatal(err)
	}
	return b
}

// random gives n random bytes
func (m material) random(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		m.t.Fatal(err)
	}
	return b
}

// oid gives the DER of an object identifier
func (m material) oid(o ...int) []byte { return m.must(asn1.Marshal(asn1.ObjectIdentifier(o))) }

// integer gives the DER of an integer
func (m material) integer(n int64) []byte { return m.must(asn1.Marshal(big.NewInt(n))) }

// certificate makes a self-signed certificate Go parses, with a serial of 0x4fc7, and gives back its DER
func (m material) certificate() []byte {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		m.t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(0x4fc7), Subject: pkix.Name{CommonName: "shop.acme.example.com"}, NotBefore: time.Unix(0, 0), NotAfter: time.Unix(1<<31, 0)}
	return m.must(x509.CreateCertificate(rand.Reader, c, c, pub, key))
}

// negativeSerial makes a certificate whose serial is negative, which Go refuses to parse and some CAs wrote, by turning certificate's serial 0x4fc7 into 0xcfc7
func (m material) negativeSerial() []byte {
	der := m.certificate()
	i := strings.Index(string(der), "\x02\x02\x4f\xc7")
	if i < 0 {
		m.t.Fatal("no serial in the certificate")
	}
	der[i+2] = 0xcf
	return der
}

// brainpoolKey makes a public key on brainpoolP256r1, a curve Go doesnt know, as SubjectPublicKeyInfo DER
func (m material) brainpoolKey() []byte {
	point := append([]byte{0, 4}, m.random(64)...)
	return tlv(0x30, tlv(0x30, m.oid(1, 2, 840, 10045, 2, 1), m.oid(1, 3, 36, 3, 3, 2, 8, 1, 1, 7)), tlv(0x03, point))
}

// name gives the DER of a name holding one common name
func (m material) name(cn string) []byte {
	return tlv(0x30, tlv(0x31, tlv(0x30, m.oid(2, 5, 4, 3), tlv(0x0c, []byte(cn)))))
}

// signature signs body with a new P-256 key, ECDSA with SHA-256, and gives back the signature's DER
func (m material) signature(body []byte) []byte {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		m.t.Fatal(err)
	}
	digest := sha256.Sum256(body)
	return m.must(ecdsa.SignASN1(rand.Reader, k, digest[:]))
}

// signed gives the DER of a signed X.509 object, what was signed, ECDSA with SHA-256 and its signature
func (m material) signed(body []byte) []byte {
	return tlv(0x30, body, tlv(0x30, m.oid(1, 2, 840, 10045, 4, 3, 2)), tlv(0x03, append([]byte{0}, m.signature(body)...)))
}

// group makes a DSA or X9.42 group of a 1024-bit p and a 160-bit q, both prime, q dividing p-1, and g of order q
func (m material) group() (p, q, g *big.Int) {
	q, err := rand.Prime(rand.Reader, 160)
	if err != nil {
		m.t.Fatal(err)
	}
	one := big.NewInt(1)
	for {
		k := new(big.Int).SetBytes(m.random(108))
		k.SetBit(k, 863, 1)
		p = new(big.Int).Add(new(big.Int).Mul(k, q), one)
		if p.BitLen() == 1024 && p.ProbablyPrime(20) {
			break
		}
	}
	e := new(big.Int).Div(new(big.Int).Sub(p, one), q)
	for h := int64(2); ; h++ {
		if g = new(big.Int).Exp(big.NewInt(h), e, p); g.Cmp(one) > 0 {
			return p, q, g
		}
	}
}

// ecKey makes a P-256 public key
func (m material) ecKey() *ecdsa.PublicKey {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		m.t.Fatal(err)
	}
	return &k.PublicKey
}

// bigInteger gives the DER of a big integer
func (m material) bigInteger(n *big.Int) []byte { return m.must(asn1.Marshal(n)) }

// dsaKey makes a DSA public key in its group as SubjectPublicKeyInfo DER
func (m material) dsaKey() []byte {
	p, q, g := m.group()
	x := new(big.Int).SetBytes(m.random(19))
	y := new(big.Int).Exp(g, x, p)
	params := tlv(0x30, m.bigInteger(p), m.bigInteger(q), m.bigInteger(g))
	return tlv(0x30, tlv(0x30, m.oid(1, 2, 840, 10040, 4, 1), params), tlv(0x03, append([]byte{0}, m.bigInteger(y)...)))
}

// pgpPacket is one OpenPGP packet in the new format, its tag and body
func pgpPacket(tag byte, body []byte) []byte {
	if len(body) < 192 {
		return append([]byte{0xc0 | tag, byte(len(body))}, body...)
	}
	n := len(body) - 192
	return append([]byte{0xc0 | tag, byte(n>>8) + 192, byte(n)}, body...)
}

// pgpMPI is an OpenPGP MPI of b, its bit count then its bytes
func pgpMPI(b []byte) []byte {
	n := new(big.Int).SetBytes(b)
	return append(binary.BigEndian.AppendUint16(nil, uint16(n.BitLen())), n.Bytes()...)
}

// pgpSignature makes a v4 OpenPGP signature packet's body, a positive certification by EdDSA with SHA-256, a creation time and issuer, then r and s
func (m material) pgpSignature() []byte {
	hashed := append([]byte{5, 2}, m.random(4)...)
	unhashed := append([]byte{9, 16}, m.random(8)...)
	body := []byte{4, 0x13, 22, 8}
	body = append(binary.BigEndian.AppendUint16(body, uint16(len(hashed))), hashed...)
	body = append(binary.BigEndian.AppendUint16(body, uint16(len(unhashed))), unhashed...)
	body = append(body, m.random(2)...)
	return append(append(body, pgpMPI(append([]byte{0x80}, m.random(31)...))...), pgpMPI(append([]byte{0x80}, m.random(31)...))...)
}

// pgpKey makes OpenPGP packets of a v4 Ed25519 public key, as gpg --export writes them: the key, a user id, and its signature
func (m material) pgpKey(uid string) []byte {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		m.t.Fatal(err)
	}
	curve := m.oid(1, 3, 6, 1, 4, 1, 11591, 15, 1)[1:]
	key := append(append([]byte{4, 0x66, 0, 0, 0, 22}, curve...), pgpMPI(append([]byte{0x40}, pub...))...)
	return append(append(pgpPacket(6, key), pgpPacket(13, []byte(uid))...), pgpPacket(2, m.pgpSignature())...)
}

// crc24 is OpenPGP armor's checksum of b
func crc24(b []byte) []byte {
	crc := uint32(0xb704ce)
	for _, c := range b {
		crc ^= uint32(c) << 16
		for range 8 {
			crc <<= 1
			if crc&0x1000000 != 0 {
				crc ^= 0x1864cfb
			}
		}
	}
	return []byte{byte(crc >> 16), byte(crc >> 8), byte(crc)}
}

// pgpArmor writes b as gpg does, its headers, the base64 in lines of 64, then the checksum
func pgpArmor(kind string, headers []string, b []byte) string {
	s := "-----BEGIN " + kind + "-----\n"
	for _, h := range headers {
		s += h + "\n"
	}
	s += "\n"
	enc := base64.StdEncoding.EncodeToString(b)
	for len(enc) > 64 {
		s, enc = s+enc[:64]+"\n", enc[64:]
	}
	return s + enc + "\n=" + base64.StdEncoding.EncodeToString(crc24(b)) + "\n-----END " + kind + "-----\n"
}

// brainpoolCertificate makes a certificate of a brainpool key, which Go refuses to parse
func (m material) brainpoolCertificate() []byte {
	validity := tlv(0x30, tlv(0x17, []byte("260101000000Z")), tlv(0x17, []byte("360101000000Z")))
	tbs := tlv(0x30, tlv(0xa0, m.integer(2)), m.integer(7), tlv(0x30, m.oid(1, 2, 840, 10045, 4, 3, 2)), m.name("acme-root"), validity, m.name("shop.acme.example.com"), m.brainpoolKey())
	return m.signed(tbs)
}

// sshKeyBlob makes an SSH ed25519 public key as the wire format writes it
func (m material) sshKeyBlob() []byte {
	return append(sshString([]byte("ssh-ed25519")), sshString(m.random(32))...)
}

// sshSignature makes an SSH signature as ssh-keygen -Y sign writes it
func (m material) sshSignature() []byte {
	b := append([]byte("SSHSIG"), 0, 0, 0, 1)
	b = append(b, sshString(m.sshKeyBlob())...)
	b = append(b, sshString([]byte("file"))...)
	b = append(b, sshString(nil)...)
	b = append(b, sshString([]byte("sha512"))...)
	return append(b, sshString(append(sshString([]byte("ssh-ed25519")), sshString(m.random(64))...))...)
}

// signedData makes PKCS7 signed data holding certs and no content, a .p7b bundle, with signers, a detached signature, when signer is set
func (m material) signedData(signer bool, certs ...[]byte) []byte {
	var signers []byte
	if signer {
		signers = tlv(0x30, m.integer(1), tlv(0x30, m.name("acme-root"), m.integer(7)), tlv(0x30, m.oid(2, 16, 840, 1, 101, 3, 4, 2, 1)),
			tlv(0x30, m.oid(1, 2, 840, 10045, 4, 3, 2)), tlv(0x04, m.signature(m.random(32))))
	}
	sd := tlv(0x30, m.integer(1), tlv(0x31, tlv(0x30, m.oid(2, 16, 840, 1, 101, 3, 4, 2, 1))), tlv(0x30, m.oid(1, 2, 840, 113549, 1, 7, 1)),
		tlv(0xa0, certs...), tlv(0x31, signers))
	return tlv(0x30, m.oid(1, 2, 840, 113549, 1, 7, 2), tlv(0xa0, sd))
}

// public gives each kind of public material, written as its own tools write it
func (m material) public() map[string]string {
	ek, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		m.t.Fatal(err)
	}
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		m.t.Fatal(err)
	}
	cert, negative, brainpool := m.certificate(), m.negativeSerial(), m.brainpoolCertificate()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "acme"}, KeyUsage: x509.KeyUsageCRLSign, SubjectKeyId: []byte{1, 2, 3, 4}}
	prime, err := rand.Prime(rand.Reader, 1024)
	if err != nil {
		m.t.Fatal(err)
	}
	gp, gq, gg := m.group()
	j := new(big.Int).Div(new(big.Int).Sub(gp, big.NewInt(1)), gq)
	csr := tlv(0x30, m.integer(0), m.name("shop.acme.example.com"), m.brainpoolKey(), tlv(0xa0))
	sshBlob := base64.StdEncoding.EncodeToString(m.sshKeyBlob())
	sshRSA := append(append(sshString([]byte("ssh-rsa")), sshString(big.NewInt(int64(rk.E)).Bytes())...), sshString(append([]byte{0}, rk.N.Bytes()...))...)
	point := m.must(ek.PublicKey.Bytes())
	sshECDSA := append(append(sshString([]byte("ecdsa-sha2-nistp256")), sshString([]byte("nistp256"))...), sshString(point)...)
	return map[string]string{
		"certificate":                   pemOf("CERTIFICATE", cert),
		"negative serial certificate":   pemOf("CERTIFICATE", negative),
		"brainpool certificate":         pemOf("CERTIFICATE", brainpool),
		"X509 CERTIFICATE":              pemOf("X509 CERTIFICATE", negative),
		"chain":                         pemOf("CERTIFICATE", cert) + pemOf("CERTIFICATE", negative) + pemOf("CERTIFICATE", brainpool),
		"trusted certificate":           pemOf("TRUSTED CERTIFICATE", append(append([]byte{}, cert...), tlv(0x30, tlv(0x30, m.oid(1, 3, 6, 1, 5, 5, 7, 3, 1)))...)),
		"P-256 public key":              pemOf("PUBLIC KEY", m.must(x509.MarshalPKIXPublicKey(&ek.PublicKey))),
		"RSA public key":                pemOf("PUBLIC KEY", m.must(x509.MarshalPKIXPublicKey(&rk.PublicKey))),
		"brainpool public key":          pemOf("PUBLIC KEY", m.brainpoolKey()),
		"PKCS1 public key":              pemOf("RSA PUBLIC KEY", x509.MarshalPKCS1PublicKey(&rk.PublicKey)),
		"certificate request":           pemOf("CERTIFICATE REQUEST", m.must(x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "acme"}}, ek))),
		"brainpool certificate request": pemOf("NEW CERTIFICATE REQUEST", m.signed(csr)),
		"CRL":                           pemOf("X509 CRL", m.must(x509.CreateRevocationList(rand.Reader, &x509.RevocationList{Number: big.NewInt(1)}, ca, ek))),
		"p7b bundle":                    pemOf("PKCS7", m.signedData(false, cert, negative)),
		"CMS detached signature":        pemOf("CMS", m.signedData(true, cert)),
		"DH parameters":                 pemOf("DH PARAMETERS", tlv(0x30, m.bigInteger(prime), m.integer(2))),
		"X9.42 parameters":              pemOf("X9.42 DH PARAMETERS", tlv(0x30, m.bigInteger(gp), m.bigInteger(gg), m.bigInteger(gq), m.bigInteger(j))),
		"DSA public key":                pemOf("PUBLIC KEY", m.dsaKey()),
		"EC parameters":                 pemOf("EC PARAMETERS", m.oid(1, 2, 840, 10045, 3, 1, 7)),
		"PGP public key":                pgpArmor("PGP PUBLIC KEY BLOCK", []string{"Comment: acme release key"}, m.pgpKey("acme release <release@shop.acme.example.com>")),
		"PGP signature":                 pgpArmor("PGP SIGNATURE", nil, pgpPacket(2, m.pgpSignature())),
		"SSH RSA key":                   "ssh-rsa " + base64.StdEncoding.EncodeToString(sshRSA) + " deploy@shop\n",
		"SSH ECDSA key":                 "ecdsa-sha2-nistp256 " + base64.StdEncoding.EncodeToString(sshECDSA) + " deploy@shop\n",
		"SSH signature":                 pemOf("SSH SIGNATURE", m.sshSignature()),
		"SSH2 public key":               "---- BEGIN SSH2 PUBLIC KEY ----\nComment: \"acme\"\n" + sshBlob + "\n---- END SSH2 PUBLIC KEY ----\n",
		"authorized key":                "ssh-ed25519 " + sshBlob + " deploy@shop\n",
		"bare SSH key":                  sshBlob,
		"bare certificate":              base64.StdEncoding.EncodeToString(cert),
		"certificate in XML":            "<ds:X509Certificate>\n" + base64.StdEncoding.EncodeToString(negative) + "\n</ds:X509Certificate>\n",
	}
}

// b64 is the standard base64 of v
func b64(v string) string { return base64.StdEncoding.EncodeToString([]byte(v)) }

// wrappers are the ways a value of lines is written around: its line endings, its indent, joined on one line, base64 and after a flag
var wrappers = map[string]func(string) string{
	"as written":      func(v string) string { return v },
	"CRLF":            func(v string) string { return strings.ReplaceAll(v, "\n", "\r\n") },
	"CR":              func(v string) string { return strings.ReplaceAll(v, "\n", "\r") },
	"no last newline": func(v string) string { return strings.TrimSuffix(v, "\n") },
	"indented":        func(v string) string { return "    " + strings.ReplaceAll(strings.TrimSuffix(v, "\n"), "\n", "\n    ") },
	"one line":        func(v string) string { return strings.ReplaceAll(strings.TrimSpace(v), "\n", " ") },
	"base64":          b64,
	"base64 of CRLF":  func(v string) string { return b64(strings.ReplaceAll(v, "\n", "\r\n")) },
	"flag base64":     func(v string) string { return "--ca=" + b64(v) },
	"flag base64 of one line": func(v string) string {
		return "--ca=" + b64(strings.ReplaceAll(strings.TrimSpace(v), "\n", " "))
	},
}

// publicFalsePositives names the public material redacted today, armor with headers cant be told from its base64 once its lines are joined, so its judged as text then
// the release bar lets the list hold 4, a case leaves or joins it only with a line in the release gate log
var publicFalsePositives = map[string]bool{
	"PGP public key, one line":                true,
	"PGP public key, flag base64 of one line": true,
}

// check that every kind of public material is kept under a plain name in every wrapper, the forms the secret corpus's pr524-keep cases take among them
func TestPublicMaterialKept(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	m := material{t}
	if len(publicFalsePositives) > 4 {
		t.Errorf("%d public false positives are listed, the bar is 4", len(publicFalsePositives))
	}
	seen := 0
	for kind, v := range m.public() {
		for how, wrap := range wrappers {
			// a bare base64 run has no lines to wrap, only its encodings
			if strings.HasPrefix(kind, "bare") && how != "as written" && !strings.Contains(how, "base64") {
				continue
			}
			w := wrap(v)
			listed := publicFalsePositives[kind+", "+how]
			if listed {
				seen++
			}
			for _, name := range plainNames {
				got := publicData(t, map[string]string{name: w})[name]
				if got != w && !listed {
					t.Errorf("%s, %s: redacted under %s", kind, how, name)
				}
				if got == w && listed {
					t.Errorf("%s, %s: kept under %s, take it off publicFalsePositives", kind, how, name)
				}
			}
		}
	}
	// a listed name no case has would hide nothing and still count
	if seen != len(publicFalsePositives) {
		t.Errorf("%d of the %d listed false positives are cases", seen, len(publicFalsePositives))
	}
	// a webhook's caBundle redacted would block every write it checks, with failurePolicy Fail
	for _, der := range [][]byte{m.negativeSerial(), m.brainpoolCertificate()} {
		bundle := b64(pemOf("CERTIFICATE", der))
		o := process(t, `{"apiVersion": "admissionregistration.k8s.io/v1", "kind": "ValidatingWebhookConfiguration", "metadata": {"name": "shop-policy"},
			"webhooks": [{"name": "orders.shop.acme.example.com", "failurePolicy": "Fail", "clientConfig": {"caBundle": "`+bundle+`", "service": {"name": "policy", "namespace": "shop"}}}]}`)
		if got := o.Object["webhooks"].([]any)[0].(map[string]any)["clientConfig"].(map[string]any)["caBundle"]; got != bundle {
			t.Error("a webhook's caBundle of a certificate Go refuses is changed")
		}
	}
}

// privateKeys gives the DER of a private key of each kind, by the label its own tools write it under
func (m material) privateKeys() map[string][]byte {
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		m.t.Fatal(err)
	}
	ek, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		m.t.Fatal(err)
	}
	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		m.t.Fatal(err)
	}
	// a brainpool key in SEC1, which Go cant make: version 1, the key, then the curve
	sec1 := tlv(0x30, m.integer(1), tlv(0x04, m.random(32)), tlv(0xa0, m.oid(1, 3, 36, 3, 3, 2, 8, 1, 1, 7)))
	// an encrypted PKCS#8 key, PBES2's algorithm then the key as an OCTET STRING
	encrypted := tlv(0x30, tlv(0x30, m.oid(1, 2, 840, 113549, 1, 5, 13)), tlv(0x04, m.random(96)))
	return map[string][]byte{
		"RSA PRIVATE KEY": x509.MarshalPKCS1PrivateKey(rk), "PRIVATE KEY (RSA)": m.must(x509.MarshalPKCS8PrivateKey(rk)),
		"EC PRIVATE KEY": m.must(x509.MarshalECPrivateKey(ek)), "PRIVATE KEY (EC)": m.must(x509.MarshalPKCS8PrivateKey(ek)),
		"PRIVATE KEY (Ed25519)": m.must(x509.MarshalPKCS8PrivateKey(edKey)), "EC PRIVATE KEY (brainpool)": sec1, "ENCRYPTED PRIVATE KEY": encrypted,
		"OPENSSH PRIVATE KEY":   append([]byte("openssh-key-v1\x00\x00\x00\x00\x04none\x00\x00\x00\x04none"), m.random(64)...),
		"PGP PRIVATE KEY BLOCK": append([]byte{0x95, 64}, m.random(64)...),
	}
}

// publicLabels are the PEM types public material is written under, a private key under any of them is still redacted
var publicLabels = []string{"CERTIFICATE", "X509 CERTIFICATE", "TRUSTED CERTIFICATE", "PUBLIC KEY", "RSA PUBLIC KEY", "CERTIFICATE REQUEST", "NEW CERTIFICATE REQUEST",
	"X509 CRL", "ATTRIBUTE CERTIFICATE", "PKCS7", "CMS", "DH PARAMETERS", "X9.42 DH PARAMETERS", "EC PARAMETERS", "SSH SIGNATURE", "PGP SIGNATURE",
	"PGP PUBLIC KEY BLOCK", "SSH2 PUBLIC KEY"}

// check that a private key of each kind is redacted under a plain name in every wrapper public material is kept in:
// under its own label or a public one's, in every line ending, indented, on one line, between certificates of a chain, base64, after a flag, and as bare DER
func TestPrivateKeyRedactedInEveryWrapper(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	m := material{t}
	chain := pemOf("CERTIFICATE", m.certificate()) + pemOf("CERTIFICATE", m.negativeSerial())
	for kind, key := range m.privateKeys() {
		own, _, _ := strings.Cut(kind, " (")
		blocks := map[string]string{own: pemOf(own, key), "bare DER": base64.StdEncoding.EncodeToString(key), "in a chain": chain + pemOf(own, key) + chain}
		for _, label := range publicLabels {
			blocks["as "+label] = pemOf(label, key)
		}
		blocks["as SSH2 PUBLIC KEY"] = "---- BEGIN SSH2 PUBLIC KEY ----\n" + base64.StdEncoding.EncodeToString(key) + "\n---- END SSH2 PUBLIC KEY ----\n"
		for form, block := range blocks {
			for how, wrap := range wrappers {
				w := wrap(block)
				for _, name := range plainNames {
					if got := publicData(t, map[string]string{name: w})[name]; got == w {
						t.Errorf("%s %s, %s: kept under %s", kind, form, how, name)
					}
				}
			}
		}
	}
}

// check that a private key built into a part of public material a check allows, at any depth or past the parts it reads, is redacted in every wrapper
// in a certificate's extension, after one, in a trust setting, an X9.42 parameter, a PKCS7 bundle, an SSH key's field, an SSH signature's key and a PGP packet
func TestNestedPrivateKeyRedacted(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	m := material{t}
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ek, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string][]byte{"PKCS#1": x509.MarshalPKCS1PrivateKey(rk), "PKCS#8": m.must(x509.MarshalPKCS8PrivateKey(ek)), "SEC1": m.must(x509.MarshalECPrivateKey(ek)),
		"encrypted PKCS#8": tlv(0x30, tlv(0x30, m.oid(1, 2, 840, 113549, 1, 12, 1, 3)), tlv(0x04, m.random(96)))}
	cert := m.certificate()
	signer, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	// a real certificate Go parses, with an extension whose value is a key
	withExtension := func(key []byte) []byte {
		c := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "shop.acme.example.com"},
			ExtraExtensions: []pkix.Extension{{Id: asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 55555, 1}, Value: key}}}
		return m.must(x509.CreateCertificate(rand.Reader, c, c, &signer.PublicKey, signer))
	}
	p, g, q := m.integer(0x7fffffffffffffe7), m.integer(2), m.integer(0x7fffffff)
	for name, key := range keys {
		sshKey := append(append(sshString([]byte("ssh-rsa")), sshString([]byte{1, 0, 1})...), sshString(key)...)
		sig := append([]byte("SSHSIG\x00\x00\x00\x01"), sshString(sshKey)...)
		sig = append(append(append(append(sig, sshString([]byte("file"))...), sshString(nil)...), sshString([]byte("sha512"))...), sshString(append(sshString([]byte("ssh-rsa")), sshString(m.random(64))...))...)
		nested := map[string]string{
			"in a certificate's extension":      pemOf("CERTIFICATE", withExtension(key)),
			"as what a certificate signs":       pemOf("CERTIFICATE", m.signed(tlv(0x30, key))),
			"after a trusted certificate":       pemOf("TRUSTED CERTIFICATE", append(append([]byte{}, cert...), key...)),
			"in a trust setting":                pemOf("TRUSTED CERTIFICATE", append(append([]byte{}, cert...), tlv(0x30, key)...)),
			"as an X9.42 parameter":             pemOf("X9.42 DH PARAMETERS", tlv(0x30, p, g, q, key)),
			"among a bundle's certificates":     pemOf("PKCS7", m.signedData(false, cert, key)),
			"in a public key's bits":            pemOf("PUBLIC KEY", tlv(0x30, tlv(0x30, m.oid(1, 2, 840, 10045, 2, 1)), tlv(0x03, append([]byte{0}, key...)))),
			"in an SSH2 public key's field":     "---- BEGIN SSH2 PUBLIC KEY ----\n" + base64.StdEncoding.EncodeToString(sshKey) + "\n---- END SSH2 PUBLIC KEY ----\n",
			"in an authorized key's field":      "ssh-rsa " + base64.StdEncoding.EncodeToString(sshKey) + " deploy@shop\n",
			"in a bare SSH key's field":         base64.StdEncoding.EncodeToString(sshKey),
			"in an SSH signature's key":         pemOf("SSH SIGNATURE", sig),
			"in a PGP public key packet":        pemOf("PGP PUBLIC KEY BLOCK", append([]byte{0x99, byte((len(key) + 1) >> 8), byte(len(key) + 1), 0x04}, key...)),
			"in a bare certificate's extension": base64.StdEncoding.EncodeToString(withExtension(key)),
			"in an XML certificate's extension": "<ds:X509Certificate>\n" + base64.StdEncoding.EncodeToString(withExtension(key)) + "\n</ds:X509Certificate>\n",
		}
		for form, v := range nested {
			for how, wrap := range wrappers {
				w := wrap(v)
				for _, n := range plainNames {
					if got := publicData(t, map[string]string{n: w})[n]; got == w {
						t.Errorf("a %s key %s, %s: kept under %s", name, form, how, n)
					}
				}
			}
		}
	}
}

// check that a secret written in the shape of public material, between its lines, beside it or encoded with it, is redacted under a plain name
func TestSecretShapedLikePublicRedacted(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	m := material{t}
	secret := base64.RawStdEncoding.EncodeToString(m.random(30))
	cert := pemOf("CERTIFICATE", m.negativeSerial())
	lines := func(typ string) string {
		return "-----BEGIN " + typ + "-----\n" + secret + "\n-----END " + typ + "-----\n"
	}
	values := map[string]string{
		"after a certificate":               cert + secret + "\n",
		"before a certificate":              secret + "\n" + cert,
		"between certificates":              cert + secret + "\n" + cert,
		"in a block with no end":            "-----BEGIN PUBLIC KEY-----\n" + secret + "\n",
		"in a PEM header":                   strings.Replace(cert, "-----\n", "-----\nNote: "+secret+"\n\n", 1),
		"after a certificate's DER":         pemOf("CERTIFICATE", append(m.negativeSerial(), []byte(secret)...)),
		"as an SSH signature's only field":  pemOf("SSH SIGNATURE", append([]byte("SSHSIG\x00\x00\x00\x01"), sshString([]byte(secret))...)),
		"as an SSH signature's key":         pemOf("SSH SIGNATURE", append(append([]byte("SSHSIG\x00\x00\x00\x01"), sshString([]byte(secret))...), m.sshSignature()[10:]...)),
		"an SSH key's base64 then a secret": "ssh-ed25519 " + base64.StdEncoding.EncodeToString(append(m.sshKeyBlob(), []byte(secret)...)),
	}
	for _, typ := range publicLabels {
		values["in "+typ+" lines"] = lines(typ)
	}
	for form, v := range values {
		for how, wrap := range wrappers {
			w := wrap(v)
			for _, name := range plainNames {
				got := publicData(t, map[string]string{name: w})[name].(string)
				if got == w || strings.Contains(got, secret) {
					t.Errorf("a secret %s, %s: kept under %s", form, how, name)
				}
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

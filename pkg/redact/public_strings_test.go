// checks that a string inside proven public material is judged in every text a library reads it as, with the result its UTF8String twin gets:
// each ASN.1 string type, in a name, an alternative name, an extension, a policy qualifier and a request, a token cut by any byte or written in UTF-16 or UTF-32 of either byte order,
// and the alternative names' mail, DNS names and URIs under their tags; real names in each script and random bytes in tagged binary fields are kept
// every token is made when the test runs, so no secret scanner flags this file

package redact_test

import (
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
	"testing/cryptotest"
	"unicode/utf16"
)

// stringTags are ASN.1's string types, each tag by name
var stringTypes = map[string]byte{"UTF8String": 0x0c, "NumericString": 0x12, "PrintableString": 0x13, "T61String": 0x14, "VideotexString": 0x15, "IA5String": 0x16,
	"GraphicString": 0x19, "VisibleString": 0x1a, "GeneralString": 0x1b, "UniversalString": 0x1c, "BMPString": 0x1e, "ObjectDescriptor": 0x07}

// unnamedTypes are the string types a name doesnt take, a certificate whose subject holds one isnt proven and is judged whole
var unnamedTypes = map[byte]bool{0x15: true, 0x19: true, 0x1b: true, 0x07: true}

// cut gives s cut into pieces of n, sep between each
func cut(s string, n int, sep ...byte) []byte {
	var b []byte
	for i := 0; i < len(s); i += n {
		if i > 0 {
			b = append(b, sep...)
		}
		b = append(b, s[i:min(i+n, len(s))]...)
	}
	return b
}

// encode16 writes s as UTF-16, little-endian when le is set
func encode16(s string, le bool) []byte {
	var b []byte
	for _, u := range utf16.Encode([]rune(s)) {
		if le {
			b = binary.LittleEndian.AppendUint16(b, u)
		} else {
			b = binary.BigEndian.AppendUint16(b, u)
		}
	}
	return b
}

// encode32 writes s as UTF-32, little-endian when le is set
func encode32(s string, le bool) []byte {
	var b []byte
	for _, r := range s {
		if le {
			b = binary.LittleEndian.AppendUint32(b, uint32(r))
		} else {
			b = binary.BigEndian.AppendUint32(b, uint32(r))
		}
	}
	return b
}

// readings gives the texts a library reads a string of the tag as: its bytes, Latin-1, and for BMPString UTF-16 and for UniversalString UTF-32, each in both byte orders
func readings(tag byte, b []byte) [][]byte {
	latin := make([]rune, len(b))
	for i, c := range b {
		latin[i] = rune(c)
	}
	out := [][]byte{b, []byte(string(latin))}
	switch {
	case tag == 0x1e && len(b)%2 == 0:
		be, le := make([]uint16, len(b)/2), make([]uint16, len(b)/2)
		for i := range be {
			be[i], le[i] = binary.BigEndian.Uint16(b[2*i:]), binary.LittleEndian.Uint16(b[2*i:])
		}
		out = append(out, []byte(string(utf16.Decode(be))), []byte(string(utf16.Decode(le))))
	case tag == 0x1c && len(b)%4 == 0:
		be, le := make([]rune, len(b)/4), make([]rune, len(b)/4)
		for i := range be {
			be[i], le[i] = rune(binary.BigEndian.Uint32(b[4*i:])), rune(binary.LittleEndian.Uint32(b[4*i:]))
		}
		out = append(out, []byte(string(be)), []byte(string(le)))
	}
	return out
}

// stringPlaces are the places a string sits in public material, each making the material around a string's DER
func (m material) stringPlaces() map[string]func(v []byte) string {
	exts := func(e ...[]byte) []byte { return tlv(0xa3, tlv(0x30, e...)) }
	cert := func(tbs []byte) string { return pemOf("CERTIFICATE", m.signed(tbs)) }
	withExt := func(id, v []byte) string { return cert(m.tbsWith(nil, nil, exts(extension(id, v, nil)))) }
	validity := tlv(0x30, tlv(0x17, []byte("260101000000Z")), tlv(0x17, []byte("360101000000Z")))
	san, unknown := m.oid(2, 5, 29, 17), m.oid(2, 23, 42, 7, 0)
	return map[string]func(v []byte) string{
		"a subject": func(v []byte) string { return cert(m.tbsSubject(m.nameOf(v))) },
		"an issuer": func(v []byte) string {
			return cert(tlv(0x30, tlv(0xa0, m.integer(2)), m.integer(7), tlv(0x30, m.oid(1, 2, 840, 10045, 4, 3, 2)), m.nameOf(v), validity, m.name("shop"), m.ecSPKI()))
		},
		"a directory name in alternative names": func(v []byte) string { return withExt(san, tlv(0x30, tlv(0xa4, m.nameOf(v)))) },
		"an extension of no known kind":         func(v []byte) string { return withExt(unknown, v) },
		"a policy's user notice": func(v []byte) string {
			return withExt(m.oid(2, 5, 29, 32), tlv(0x30, tlv(0x30, m.oid(2, 5, 29, 32, 0), tlv(0x30, tlv(0x30, m.oid(1, 3, 6, 1, 5, 5, 7, 2, 2), tlv(0x30, v))))))
		},
		"a request's extension": func(v []byte) string {
			info := tlv(0x30, m.integer(0), m.name("shop"), m.ecSPKI(), tlv(0xa0, tlv(0x30, m.oid(1, 2, 840, 113549, 1, 9, 14), tlv(0x31, tlv(0x30, extension(unknown, v, nil))))))
			return pemOf("CERTIFICATE REQUEST", m.signed(info))
		},
	}
}

// redactedForms tells if v is redacted, as written and, for a certificate, bare
func redactedForms(t *testing.T, v string) (written, bare bool) {
	written = publicData(t, map[string]string{"ca.crt": v})["ca.crt"] != v
	if !strings.Contains(v, "BEGIN CERTIFICATE-") {
		return written, written
	}
	b := bareOf(v)
	return written, publicData(t, map[string]string{"ca.crt": b})["ca.crt"] != b
}

// check that a token in a string of any type, cut by any byte or in any encoding, is redacted wherever its UTF8String twin in the same place, of any text a library reads it as, is
func TestStringTypesJudgedAsTwin(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	m := material{t}
	tok := m.token()
	forms := map[string][]byte{"the token": []byte(tok)}
	for _, n := range []int{1, 2, 4, 8, 11, 16} {
		for _, sep := range [][]byte{{0}, {1}, {0x80}, {0xff}, {0, 0xff}} {
			forms[fmt.Sprintf("cut in %d by %x", n, sep)] = cut(tok, n, sep...)
		}
	}
	for _, le := range []bool{false, true} {
		forms[fmt.Sprintf("UTF-16, little-endian %v", le)] = encode16(tok, le)
		forms[fmt.Sprintf("UTF-32, little-endian %v", le)] = encode32(tok, le)
		forms[fmt.Sprintf("UTF-16 after password=, little-endian %v", le)] = encode16("password="+tok, le)
		forms[fmt.Sprintf("UTF-16 cut in 8, little-endian %v", le)] = encode16(string(cut(tok, 8, 0)), le)
	}
	places := m.stringPlaces()
	twins := map[string]bool{}
	twin := func(place string, b []byte) bool {
		k := place + "\x00" + string(b)
		if r, ok := twins[k]; ok {
			return r
		}
		r, _ := redactedForms(t, places[place](tlv(0x0c, b)))
		twins[k] = r
		return r
	}
	for fn, b := range forms {
		for tn, tag := range stringTypes {
			for _, unit := range []int{1, 2, 4} {
				v := append([]byte(nil), b...)
				for len(v)%unit != 0 {
					v = append(v, 0)
				}
				if unit > 1 && len(v) == len(b) {
					continue
				}
				for place, at := range places {
					want := false
					for _, r := range readings(tag, v) {
						if want = twin(place, r); want {
							break
						}
					}
					if !want {
						continue
					}
					if written, bare := redactedForms(t, at(tlv(tag, v))); !written || !bare {
						t.Errorf("%s, a %s of the token %s, to %d bytes: kept, as written %v, bare %v", place, tn, fn, unit, !written, !bare)
					}
				}
			}
		}
	}
	// an alternative name's mail, DNS name or URI, an IA5String under its own tag, where alternative names sit: GeneralNames, an access location, a name constraint
	exts := func(e ...[]byte) []byte { return tlv(0xa3, tlv(0x30, e...)) }
	withExt := func(id, v []byte) string {
		return pemOf("CERTIFICATE", m.signed(m.tbsWith(nil, nil, exts(extension(id, v, nil)))))
	}
	tagged := map[string]func(b []byte) string{
		"alternative names' mail": func(b []byte) string { return withExt(m.oid(2, 5, 29, 17), tlv(0x30, tlv(0x81, b))) },
		"alternative names' DNS name, beside an address": func(b []byte) string {
			return withExt(m.oid(2, 5, 29, 17), tlv(0x30, tlv(0x87, []byte{10, 0, 0, 1}), tlv(0x82, b)))
		},
		"issuer names' URI": func(b []byte) string { return withExt(m.oid(2, 5, 29, 18), tlv(0x30, tlv(0x86, b))) },
		"an access location": func(b []byte) string {
			return withExt(m.oid(1, 3, 6, 1, 5, 5, 7, 1, 1), tlv(0x30, tlv(0x30, m.oid(1, 3, 6, 1, 5, 5, 7, 48, 1), tlv(0x86, b))))
		},
		"a CRL distribution point": func(b []byte) string {
			return withExt(m.oid(2, 5, 29, 31), tlv(0x30, tlv(0x30, tlv(0xa0, tlv(0xa0, tlv(0x86, b))))))
		},
		"a name constraint, with its minimum": func(b []byte) string {
			return withExt(m.oid(2, 5, 29, 30), tlv(0x30, tlv(0xa0, tlv(0x30, tlv(0x82, b), tlv(0x80, []byte{0})))))
		},
	}
	for fn, b := range forms {
		want := false
		for _, r := range readings(0x16, b) {
			if want = twin("a subject", r); want {
				break
			}
		}
		if !want {
			continue
		}
		for place, at := range tagged {
			if written, bare := redactedForms(t, at(b)); !written || !bare {
				t.Errorf("%s, the token %s: kept, as written %v, bare %v", place, fn, !written, !bare)
			}
		}
	}
}

// redactedEither tells if v is redacted as written or bare
func redactedEither(t *testing.T, v string) bool {
	written, bare := redactedForms(t, v)
	return written || bare
}

// chanceKey tells if v's base64, as written or bare, holds a Google API key's shape by chance, AIza and 35 more, which the value as written is judged by
// before its proof, about once in 10^5 certificates of random keys and signatures
func chanceKey(v string) bool {
	return strings.Contains(v, "AIza") || strings.Contains(bareOf(v), "AIza")
}

// check that real names, in every script a root store holds and in each string type that can write them, are kept, as are random bytes in tagged binary fields
func TestStringTypesRealKept(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	m := material{t}
	names := []string{"Acme Shop Root CA", "TC TrustCenter Class 2 CA II", "中国金融认证中心", "中国金融认证中心 Certification Authority", "日本認証サービス株式会社", "한국정보인증 Root CA",
		"Ελληνικός Οργανισμός", "Türkiye Bilimsel ve Teknolojik Araştırma Kurumu - TÜBİTAK", "NetLock Kft. Tanúsítványkiadók (Certification Services)",
		"Česká pošta, s.p. [IČ 47114983]", "AC Raíz Certicámara S.A.", "Főtanúsítvány 2009"}
	for place, at := range m.stringPlaces() {
		for _, n := range names {
			for tn, tag := range stringTypes {
				if unnamedTypes[tag] && (place == "a subject" || place == "an issuer") {
					continue
				}
				b := []byte(n)
				switch tag {
				case 0x1e:
					b = encode16(n, false)
				case 0x1c:
					b = encode32(n, false)
				}
				if v := at(tlv(tag, b)); !chanceKey(v) && redactedEither(t, v) {
					t.Errorf("%s, a %s of %q: redacted", place, tn, n)
				}
			}
		}
	}
	exts := func(e ...[]byte) []byte { return tlv(0xa3, tlv(0x30, e...)) }
	withExt := func(id, v []byte) string {
		return pemOf("CERTIFICATE", m.signed(m.tbsWith(nil, nil, exts(extension(id, v, nil)))))
	}
	aki, san := m.oid(2, 5, 29, 35), m.oid(2, 5, 29, 17)
	for _, n := range []int{20, 32, 64, 100} {
		for i := range 20 {
			binary := map[string]string{
				"an authority key id and serial": withExt(aki, tlv(0x30, tlv(0x80, m.random(n)), tlv(0xa1, tlv(0xa4, m.name("acme-root"))), tlv(0x82, m.random(min(n, 20))))),
				"an authority key id alone":      withExt(aki, tlv(0x30, tlv(0x80, m.random(n)))),
				"an issuer and serial":           withExt(aki, tlv(0x30, tlv(0xa1, tlv(0xa4, m.name("acme-root"))), tlv(0x82, m.random(min(n, 20))))),
				"an address":                     withExt(san, tlv(0x30, tlv(0x82, []byte("shop.acme.example.com")), tlv(0x87, m.random(n)))),
				"a subject key id":               withExt(m.oid(2, 5, 29, 14), tlv(0x04, m.random(n))),
			}
			for name, v := range binary {
				if !chanceKey(v) && redactedEither(t, v) {
					t.Errorf("%s of %d random bytes, try %d: redacted", name, n, i)
				}
			}
		}
	}
}

// check that a token written as UTF-16 of either byte order, or cut into single characters by NULs, in a binary field of a certificate is redacted, as written and bare
func TestZeroCutBinaryRedacted(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	m := material{t}
	tok := m.token()
	exts := func(e ...[]byte) []byte { return tlv(0xa3, tlv(0x30, e...)) }
	cert := func(tbs []byte) string { return pemOf("CERTIFICATE", m.signed(tbs)) }
	withExt := func(id, v []byte) string { return cert(m.tbsWith(nil, nil, exts(extension(id, v, nil)))) }
	unknown, san, upn := m.oid(2, 23, 42, 7, 0), m.oid(2, 5, 29, 17), m.oid(1, 3, 6, 1, 4, 1, 311, 20, 2, 3)
	le, be := encode16(tok, true), encode16(tok, false)
	places := map[string]func(r []byte) string{
		"a subject key id":             func(r []byte) string { return withExt(m.oid(2, 5, 29, 14), tlv(0x04, r)) },
		"an authority key id":          func(r []byte) string { return withExt(m.oid(2, 5, 29, 35), tlv(0x30, tlv(0x80, r))) },
		"an unknown extension's bytes": func(r []byte) string { return withExt(unknown, tlv(0x04, r)) },
		"an unknown extension's OCTET": func(r []byte) string { return withExt(unknown, tlv(0x04, tlv(0x04, r))) },
		"an other name's OCTET":        func(r []byte) string { return withExt(san, tlv(0x30, tlv(0xa0, upn, tlv(0xa0, tlv(0x04, r))))) },
		"an other name's BIT STRING": func(r []byte) string {
			return withExt(san, tlv(0x30, tlv(0xa0, upn, tlv(0xa0, tlv(0x03, append([]byte{0}, r...))))))
		},
		"an other name's tagged bytes": func(r []byte) string { return withExt(san, tlv(0x30, tlv(0xa0, upn, tlv(0x80, r)))) },
		"an issuer unique id":          func(r []byte) string { return cert(m.tbsWith(nil, nil, tlv(0x81, append([]byte{0}, r...)))) },
		"an SCT list's SCT extensions": func(r []byte) string {
			return withExt(m.oid(1, 3, 6, 1, 4, 1, 11129, 2, 4, 2), tlv(0x04, sctList(m, r)))
		},
	}
	forms := map[string][]byte{"UTF-16LE": le, "UTF-16BE": be, "UTF-16LE with a BOM": append([]byte{0xff, 0xfe}, le...), "cut by NULs": cut(tok, 1, 0)}
	for place, at := range places {
		for form, r := range forms {
			if written, bare := redactedForms(t, at(r)); !written || !bare {
				t.Errorf("%s, the token as %s: kept, as written %v, bare %v", place, form, !written, !bare)
			}
		}
	}
	for name, v := range map[string]string{
		"a BMPString and a byte after it": withExt(unknown, tlv(0x04, append(tlv(0x1e, be), 0x05, 0x00))),
		"two halves in BMPStrings":        withExt(unknown, tlv(0x04, append(tlv(0x1e, be[:len(be)/2]), tlv(0x1e, be[len(be)/2:])...))),
	} {
		if written, bare := redactedForms(t, v); !written || !bare {
			t.Errorf("an unknown extension, the token in %s: kept, as written %v, bare %v", name, !written, !bare)
		}
	}
}

// sctList writes a signed certificate timestamp list of one SCT whose extensions are ext, as TLS writes one
func sctList(m material, ext []byte) []byte {
	sct := append([]byte{0}, m.random(40)...)
	sct = append(sct, byte(len(ext)>>8), byte(len(ext)))
	sct = append(sct, ext...)
	sig := m.random(70)
	sct = append(sct, 4, 3, 0, byte(len(sig)))
	sct = append(sct, sig...)
	return append([]byte{byte((len(sct) + 2) >> 8), byte(len(sct) + 2), byte(len(sct) >> 8), byte(len(sct))}, sct...)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

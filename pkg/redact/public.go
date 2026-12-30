// keeps public material out of what the judge reads, a block or a run of base64 only when it parses as what it says it is, and no private key rides inside it,
// so a certificate, a chain in any line endings, a public key of any PEM type, a signature or an SSH key is kept, as written, base64 or after a flag, and a secret in their shape is judged like any other

package redact

import (
	"bytes"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/binary"
	"regexp"
	"slices"
	"strings"
)

var (
	// blockBegin matches the line a PEM block starts with, or an SSH2 one with its four dashes, its group is the block's type
	blockBegin = regexp.MustCompile(`----[- ]BEGIN ([A-Za-z0-9][A-Za-z0-9 ._]*?)[- ]----`)
	// bareDER matches base64 of a long DER sequence, over any number of lines, like a certificate in XML with no PEM lines
	bareDER = regexp.MustCompile(`MI[GHI](?:[A-Za-z0-9+/]|\s)+={0,2}`)
	// bareSSH matches base64 of an SSH public key with no type before it, its type's length is the 4 bytes it starts with, AAAA
	bareSSH = regexp.MustCompile(`AAAA[A-Za-z0-9+/]{16,}={0,2}`)
)

// cutPublic gives back text without each block that parses as the public material its type names, each run of base64 that is a whole certificate or public key,
// and the base64 of each SSH public key, so the judge reads only what could be secret
// a block that doesnt parse, isnt closed, names a private type, or hides a private key stays in, and so does the text a PGP signature signs, which has no end line
// lines can end in LF, CRLF or CR, be indented, or be joined into one line with spaces
func cutPublic(s string) string {
	if strings.Contains(s, "BEGIN ") {
		s = cutBlocks(s)
	}
	if strings.Contains(s, "MI") {
		// invoking bareDERPublic, its defined below
		s = bareDER.ReplaceAllStringFunc(s, func(run string) string {
			if bareDERPublic(run) {
				return "\n"
			}
			return run
		})
	}
	if strings.Contains(s, "AAAA") {
		// invoking cutPublicSSH for a key after its type, as known_hosts and authorized_keys write one, its defined in payload.go
		s = cutPublicSSH(s)
		s = bareSSH.ReplaceAllStringFunc(s, func(run string) string {
			if b, err := base64.StdEncoding.DecodeString(run); err == nil && sshKeyBytes(b) {
				return "\n"
			}
			return run
		})
	}
	return s
}

// publicBase64 tells if v is the standard base64 of a whole certificate, public key or SSH public key, with nothing around it, as a bare value or after a flag
func publicBase64(v string) bool {
	// invoking encodedShape, the cheap check first, its defined in decode.go
	if len(v) < minPublicBase64 || !encodedShape(v) {
		return false
	}
	b, err := base64.StdEncoding.DecodeString(v)
	if err != nil {
		return false
	}
	// invoking bareDERPublic and sshKeyBytes, theyre defined below
	return strings.HasPrefix(v, "M") && bareDERPublic(v) || strings.HasPrefix(v, "AAAA") && sshKeyBytes(b)
}

// minPublicBase64 is the shortest base64 publicBase64 reads, an Ed25519 public key's, the smallest public material there is
const minPublicBase64 = 40

// cutBlocks is cutPublic of the blocks alone, each block is cut whole or stays as it is
func cutBlocks(s string) string {
	var out strings.Builder
	// going through the blocks, keeping the text before each and each block that isnt public
	for {
		at := blockBegin.FindStringSubmatchIndex(s)
		if at == nil {
			out.WriteString(s)
			break
		}
		out.WriteString(s[:at[0]])
		begin, kind := s[at[0]:at[1]], s[at[2]:at[3]]
		// checking if its the text a PGP signature signs, which has no end line, if so its judged as text and the signature after it as a block
		if kind == "PGP SIGNED MESSAGE" {
			out.WriteString(begin)
			s = s[at[1]:]
			continue
		}
		body, rest, ended := strings.Cut(s[at[1]:], strings.Replace(begin, "BEGIN", "END", 1))
		// invoking publicArmor, its defined below
		if ended && publicArmor(kind, body) {
			out.WriteString("\n")
			s = rest
			continue
		}
		out.WriteString(begin)
		s = s[at[1]:]
	}
	return out.String()
}

// bareDERPublic tells if a run of base64 is a whole certificate or public key, its whitespace taken out
func bareDERPublic(run string) bool {
	der, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(run), ""))
	if err != nil {
		return false
	}
	if certificate(der) {
		return true
	}
	_, err = x509.ParsePKIXPublicKey(der)
	return (err == nil || publicKeyShape(der)) && !hidesPrivateKey(der)
}

// publicArmor tells if the body of a block of one type parses as the public material the type names
func publicArmor(kind, body string) bool {
	armored := strings.HasPrefix(kind, "PGP ") || strings.HasPrefix(kind, "SSH2 ")
	var b64 strings.Builder
	// going through the lines, leaving out the headers and checksum PGP and SSH2 armor have, a PEM block with headers doesnt parse
	// a CR ends a line too, and the spaces in a line go, a block can be joined into one line with spaces
	for _, line := range strings.FieldsFunc(body, func(r rune) bool { return r == '\n' || r == '\r' }) {
		line = strings.TrimSpace(line)
		if armored && (strings.Contains(line, ": ") || (len(line) == 5 && line[0] == '=')) {
			continue
		}
		b64.WriteString(strings.Join(strings.Fields(line), ""))
	}
	der, err := base64.StdEncoding.DecodeString(b64.String())
	if err != nil || len(der) == 0 {
		return false
	}
	// invoking publicDER and hidesPrivateKey, theyre defined below
	return publicDER(kind, der) && !hidesPrivateKey(der)
}

// publicDER tells if der, a block's body, is shaped like the public material the block's type names, each element checked, not only the first few
func publicDER(kind string, der []byte) bool {
	var err error
	switch kind {
	case "CERTIFICATE", "X509 CERTIFICATE":
		return certificate(der)
	case "PUBLIC KEY":
		_, err = x509.ParsePKIXPublicKey(der)
		return err == nil || publicKeyShape(der)
	case "RSA PUBLIC KEY":
		_, err = x509.ParsePKCS1PublicKey(der)
	case "CERTIFICATE REQUEST", "NEW CERTIFICATE REQUEST":
		_, err = x509.ParseCertificateRequest(der)
		return err == nil || signedShape(der)
	case "X509 CRL":
		_, err = x509.ParseRevocationList(der)
		return err == nil || signedShape(der)
	case "ATTRIBUTE CERTIFICATE":
		return signedShape(der)
	case "TRUSTED CERTIFICATE":
		// a certificate, then what openssl trusts it for
		var cert asn1.RawValue
		rest, e := asn1.Unmarshal(der, &cert)
		return e == nil && (len(rest) == 0 || trustAux(rest)) && certificate(cert.FullBytes)
	case "DH PARAMETERS":
		// p and g, and the private value's length, all integers, an RSA private key has nine
		parts := sequence(der)
		return len(parts) >= 2 && len(parts) <= 3 && !slices.ContainsFunc(parts, func(v asn1.RawValue) bool { return !is(v, asn1.TagInteger) })
	case "X9.42 DH PARAMETERS":
		// p, g and q, then j, then the seed and counter that check them, a BIT STRING and an INTEGER
		parts := sequence(der)
		if len(parts) < 3 || len(parts) > 5 || slices.ContainsFunc(parts[:3], func(v asn1.RawValue) bool { return !is(v, asn1.TagInteger) }) {
			return false
		}
		rest := parts[3:]
		if len(rest) > 0 && is(rest[0], asn1.TagInteger) {
			rest = rest[1:]
		}
		return len(rest) == 0 || (len(rest) == 1 && validationParms(rest[0]))
	case "PKCS7", "CMS":
		// signed data alone, as a certificate bundle or a detached signature holds it, never data or enveloped data, which hold what they carry as it is
		return signedData(der)
	case "EC PARAMETERS":
		var curve asn1.ObjectIdentifier
		rest, e := asn1.Unmarshal(der, &curve)
		return e == nil && len(rest) == 0
	case "PGP PUBLIC KEY BLOCK", "PGP SIGNATURE":
		return publicPackets(der)
	case "SSH2 PUBLIC KEY":
		return sshPublicKey(der)
	case "SSH SIGNATURE":
		return sshSignature(der)
	default:
		return false
	}
	return err == nil
}

// certificate tells if der is an X.509 certificate: one Go parses, or one shaped like one, which Go refuses for a negative serial or a curve it doesnt know, like brainpool
// and no private key rides inside it, like in an extension
func certificate(der []byte) bool {
	_, err := x509.ParseCertificate(der)
	return (err == nil || signedShape(der)) && !hidesPrivateKey(der)
}

// signedShape tells if der is shaped like a signed X.509 object, a certificate, request or CRL: what was signed, the algorithm and the signature, and nothing after
// a private key starts with an INTEGER, or is an OCTET STRING when encrypted, so it never has this shape
func signedShape(der []byte) bool {
	parts := sequence(der)
	return len(parts) == 3 && is(parts[0], asn1.TagSequence) && algorithm(parts[1]) && is(parts[2], asn1.TagBitString)
}

// publicKeyShape tells if der is shaped like a public key, its algorithm then the key as a BIT STRING, and nothing after
// an encrypted private key has the algorithm then an OCTET STRING, so it never has this shape
func publicKeyShape(der []byte) bool {
	parts := sequence(der)
	return len(parts) == 2 && algorithm(parts[0]) && is(parts[1], asn1.TagBitString)
}

// algorithm tells if v is an algorithm identifier, a sequence starting with an object identifier
func algorithm(v asn1.RawValue) bool {
	parts := sequence(v.FullBytes)
	return is(v, asn1.TagSequence) && len(parts) > 0 && is(parts[0], asn1.TagOID)
}

// is tells if v is a universal value with the tag
func is(v asn1.RawValue, tag int) bool { return v.Class == asn1.ClassUniversal && v.Tag == tag }

// sequence gives back what a DER sequence holds, nil when der isnt one sequence and nothing after
func sequence(der []byte) []asn1.RawValue {
	parts, _ := elements(der, asn1.ClassUniversal, asn1.TagSequence)
	return parts
}

// elements gives back what one constructed DER value of the class and tag holds, and whether der is that value and nothing after
func elements(der []byte, class, tag int) ([]asn1.RawValue, bool) {
	var outer asn1.RawValue
	rest, err := asn1.Unmarshal(der, &outer)
	if err != nil || len(rest) > 0 || outer.Class != class || outer.Tag != tag || !outer.IsCompound {
		return nil, false
	}
	var parts []asn1.RawValue
	for b := outer.Bytes; len(b) > 0; {
		var v asn1.RawValue
		if b, err = asn1.Unmarshal(b, &v); err != nil {
			return nil, false
		}
		parts = append(parts, v)
	}
	return parts, true
}

// trustAux tells if der is what openssl writes after a trusted certificate, one sequence of: the uses it's trusted for, the uses it's rejected for tagged [0],
// an alias, a key id, and other algorithms tagged [1], each element by its tag, so nothing else rides after the certificate
func trustAux(der []byte) bool {
	parts, ok := elements(der, asn1.ClassUniversal, asn1.TagSequence)
	if !ok {
		return false
	}
	oids := func(v asn1.RawValue, class, tag int) bool {
		in, ok := elements(v.FullBytes, class, tag)
		return ok && !slices.ContainsFunc(in, func(x asn1.RawValue) bool { return !is(x, asn1.TagOID) })
	}
	return !slices.ContainsFunc(parts, func(v asn1.RawValue) bool {
		switch {
		case is(v, asn1.TagSequence):
			return !oids(v, asn1.ClassUniversal, asn1.TagSequence)
		case v.Class == asn1.ClassContextSpecific && v.Tag == 0:
			return !oids(v, asn1.ClassContextSpecific, 0)
		case is(v, asn1.TagUTF8String), is(v, asn1.TagOctetString):
			return false
		case v.Class == asn1.ClassContextSpecific && v.Tag == 1:
			in, ok := elements(v.FullBytes, asn1.ClassContextSpecific, 1)
			return !ok || slices.ContainsFunc(in, func(x asn1.RawValue) bool { return !algorithm(x) })
		}
		return true
	})
}

// validationParms tells if v is X9.42's check of its parameters, the seed as a BIT STRING then the counter as an INTEGER
func validationParms(v asn1.RawValue) bool {
	parts := sequence(v.FullBytes)
	return is(v, asn1.TagSequence) && len(parts) == 2 && is(parts[0], asn1.TagBitString) && is(parts[1], asn1.TagInteger)
}

// oidSignedData is PKCS7's and CMS's signed data, the only content type kept as public
var oidSignedData = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 7, 2}

// signedData tells if der is PKCS7 or CMS signed data with nothing in it but certificates, CRLs and signatures, as a .p7b bundle or a detached signature is:
// the version, the digest algorithms, the content's type with no content, the certificates tagged [0], the CRLs tagged [1], then who signed it, each checked
func signedData(der []byte) bool {
	var oid asn1.ObjectIdentifier
	parts := sequence(der)
	if len(parts) != 2 || !is(parts[0], asn1.TagOID) || parts[1].Class != asn1.ClassContextSpecific || parts[1].Tag != 0 || !parts[1].IsCompound {
		return false
	}
	if rest, err := asn1.Unmarshal(parts[0].FullBytes, &oid); err != nil || len(rest) > 0 || !oid.Equal(oidSignedData) {
		return false
	}
	var inner asn1.RawValue
	if rest, err := asn1.Unmarshal(parts[1].Bytes, &inner); err != nil || len(rest) > 0 {
		return false
	}
	sd := sequence(inner.FullBytes)
	if len(sd) < 4 || len(sd) > 6 || !is(sd[0], asn1.TagInteger) || !is(sd[1], asn1.TagSet) || !is(sd[len(sd)-1], asn1.TagSet) {
		return false
	}
	// the content, its type alone, since a signed bundle or a detached signature carries none
	if content := sequence(sd[2].FullBytes); !is(sd[2], asn1.TagSequence) || len(content) != 1 || !is(content[0], asn1.TagOID) {
		return false
	}
	last := -1
	// going through the certificates and CRLs, each tag once and in order
	for _, v := range sd[3 : len(sd)-1] {
		in, ok := elements(v.FullBytes, asn1.ClassContextSpecific, v.Tag)
		switch {
		case !ok || v.Tag > 1 || v.Tag <= last:
			return false
		case v.Tag == 0 && slices.ContainsFunc(in, func(x asn1.RawValue) bool { return !certificate(x.FullBytes) }):
			return false
		case v.Tag == 1 && slices.ContainsFunc(in, func(x asn1.RawValue) bool { return !signedShape(x.FullBytes) }):
			return false
		}
		last = v.Tag
	}
	signers, ok := elements(sd[len(sd)-1].FullBytes, asn1.ClassUniversal, asn1.TagSet)
	return ok && !slices.ContainsFunc(signers, func(x asn1.RawValue) bool { return !is(x, asn1.TagSequence) })
}

// the object identifiers an encrypted private key's algorithm starts with, PKCS#5's and PKCS#12's password-based encryption, as the bytes DER writes them in
// one identifier starts with another just when its bytes do, each arc's last byte is under 0x80
// 1.2.840.113549.1.5 and 1.2.840.113549.1.12.1, a test checks them against asn1.Marshal
var (
	oidPKCS5  = []byte{0x2a, 0x86, 0x48, 0x86, 0xf7, 0x0d, 0x01, 0x05}
	oidPKCS12 = []byte{0x2a, 0x86, 0x48, 0x86, 0xf7, 0x0d, 0x01, 0x0c, 0x01}
)

// maxKeyParts is the most elements after the version privateKeyAt reads, RSA's eight integers then a multi-prime key's other primes
// a sequence holding more is no key, so trying one offset reads a bounded number of headers, whatever length it claims
const maxKeyParts = 9

// hidesPrivateKey tells if a private key's DER starts anywhere in b, at any depth and past the end of what a check reads:
// in a certificate's extension, an X9.42 parameter, a field of an SSH key or a PGP packet, so no public block or run of base64 carries one
// every offset a sequence could start at is tried, so nothing is skipped by how the value around it is built, each try reads at most maxKeyParts+1 headers, so the scan is linear
func hidesPrivateKey(b []byte) bool {
	for i := 0; i < len(b); i++ {
		j := bytes.IndexByte(b[i:], 0x30)
		if j < 0 {
			return false
		}
		i += j
		// invoking privateKeyAt, its defined below
		if privateKeyAt(b[i:]) {
			return true
		}
	}
	return false
}

// privateKeyAt tells if b starts with a private key's DER: PKCS#1 or DSA, five to nine integers after a version of 0 or 1;
// a multi-prime RSA key, eight integers after the version then the other primes' sequence; PKCS#8, a version, an algorithm and the key in an OCTET STRING;
// SEC1, version 1 and the key in an OCTET STRING; or an encrypted PKCS#8, a password-based algorithm and an OCTET STRING alone
// it reads at most maxKeyParts+1 elements, each by its header alone, and never walks what they hold, so it takes the same time whatever b claims to hold
func privateKeyAt(b []byte) bool {
	var outer asn1.RawValue
	if _, err := asn1.Unmarshal(b, &outer); err != nil || !is(outer, asn1.TagSequence) || !outer.IsCompound {
		return false
	}
	in := outer.Bytes
	// a version of 0 or 1, its tag, length and value
	if len(in) >= 3 && in[0] == asn1.TagInteger && in[1] == 1 && in[2] <= 1 {
		version, rest := in[2], in[3:]
		var parts []asn1.RawValue
		// whole says every element up to the end was read, one that doesnt parse, or more than maxKeyParts, means it isnt
		whole := true
		for len(rest) > 0 {
			var v asn1.RawValue
			var err error
			if len(parts) > maxKeyParts {
				whole = false
				break
			}
			if rest, err = asn1.Unmarshal(rest, &v); err != nil {
				whole = false
				break
			}
			parts = append(parts, v)
		}
		ints := 0
		for ints < len(parts) && is(parts[ints], asn1.TagInteger) {
			ints++
		}
		switch {
		case len(parts) >= 2 && algorithmHead(parts[0]) != nil && is(parts[1], asn1.TagOctetString):
			return true
		case version == 1 && len(parts) >= 1 && is(parts[0], asn1.TagOctetString):
			return true
		case whole && ints == len(parts) && ints >= 5 && ints <= maxKeyParts:
			return true
		case whole && ints == 8 && len(parts) == 9 && is(parts[8], asn1.TagSequence) && parts[8].IsCompound:
			// a multi-prime RSA key, its otherPrimeInfos last, openssl genrsa -primes 3 writes it
			return true
		}
		return false
	}
	// an encrypted key, a password-based algorithm then an OCTET STRING, and nothing after
	if len(in) == 0 || in[0] != 0x30 {
		return false
	}
	var alg, key asn1.RawValue
	rest, err := asn1.Unmarshal(in, &alg)
	if err != nil {
		return false
	}
	oid := algorithmHead(alg)
	if oid == nil {
		return false
	}
	if rest, err = asn1.Unmarshal(rest, &key); err != nil || len(rest) > 0 || !is(key, asn1.TagOctetString) {
		return false
	}
	return bytes.HasPrefix(oid, oidPKCS5) || bytes.HasPrefix(oid, oidPKCS12)
}

// algorithmHead gives back the object identifier an algorithm identifier starts with, its bytes, reading only that first element and never the rest,
// or nil when v isnt a sequence starting with one
func algorithmHead(v asn1.RawValue) []byte {
	if !is(v, asn1.TagSequence) || !v.IsCompound {
		return nil
	}
	var first asn1.RawValue
	if _, err := asn1.Unmarshal(v.Bytes, &first); err != nil || !is(first, asn1.TagOID) || len(first.Bytes) == 0 {
		return nil
	}
	return first.Bytes
}

// publicPackets tells if b is whole OpenPGP packets, starting with a public key or a signature, and none of a secret key
func publicPackets(b []byte) bool {
	for first := true; len(b) > 0; first = false {
		var tag, head, n int
		switch {
		case b[0]&0x80 == 0 || len(b) < 2:
			return false
		case b[0]&0x40 == 0: // the old format, its length in 1, 2 or 4 bytes
			tag, head = int(b[0]&0x3c)>>2, 1+1<<(b[0]&3)
			if b[0]&3 == 3 || len(b) < head {
				return false
			}
			for _, c := range b[1:head] {
				n = n<<8 | int(c)
			}
		case b[1] < 192:
			tag, head, n = int(b[0]&0x3f), 2, int(b[1])
		case b[1] < 224 && len(b) >= 3:
			tag, head, n = int(b[0]&0x3f), 3, (int(b[1])-192)<<8+int(b[2])+192
		case b[1] == 255 && len(b) >= 6:
			tag, head, n = int(b[0]&0x3f), 6, int(binary.BigEndian.Uint32(b[2:6]))
		default:
			return false
		}
		// a signature is 2 and a public key 6, then user ids, attributes, trust and subkeys, a secret key is 5 or 7
		if (first && tag != 2 && tag != 6) || !slices.Contains([]int{2, 6, 12, 13, 14, 17}, tag) || n < 0 || n > len(b)-head {
			return false
		}
		b = b[head+n:]
	}
	return true
}

// sshPublicKey tells if b is an SSH public key, strings each with its length before it, the first naming the key's type
func sshPublicKey(b []byte) bool {
	fields := sshStrings(b)
	return len(fields) > 0 && (bytes.HasPrefix(fields[0], []byte("ssh-")) || bytes.HasPrefix(fields[0], []byte("ecdsa-")) || bytes.HasPrefix(fields[0], []byte("sk-")))
}

// sshKeyBytes tells if b is an SSH public key of a known type with as many fields as that type has, as bare base64 of one is, with no type written before it
func sshKeyBytes(b []byte) bool {
	fields := sshStrings(b)
	return len(fields) > 0 && sshFields[string(fields[0])] == len(fields) && !hidesPrivateKey(b)
}

// sshSignature tells if b is an SSH signature, as ssh-keygen -Y sign writes: SSHSIG, version 1, then the public key, namespace, reserved, hash and signature,
// the key an SSH public key and the signature its algorithm then the signature
func sshSignature(b []byte) bool {
	rest, ok := bytes.CutPrefix(b, []byte("SSHSIG"))
	if !ok || len(rest) < 4 || binary.BigEndian.Uint32(rest) != 1 {
		return false
	}
	fields := sshStrings(rest[4:])
	return len(fields) == 5 && sshPublicKey(fields[0]) && len(sshStrings(fields[4])) == 2
}

// sshStrings gives back the strings b is, each with its length before it, nil when b isnt only those
func sshStrings(b []byte) [][]byte {
	var out [][]byte
	for len(b) > 0 {
		if len(b) < 4 {
			return nil
		}
		n := binary.BigEndian.Uint32(b)
		if uint64(n) > uint64(len(b)-4) {
			return nil
		}
		out = append(out, b[4:4+n])
		b = b[4+n:]
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

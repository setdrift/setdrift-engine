// keeps public material out of what the judge reads, a block, a run of base64 or an SSH key only when its whole structure proves it public material of a known kind,
// so a certificate, a chain in any line endings, a public key of any PEM type, a signature or an SSH key is kept, as written, base64 or after a flag
// shape alone proves nothing: each key needs a known algorithm and lengths that fit it, each signature a known algorithm and a length that fits, each field a known kind
// the text a proof doesnt cover, armor headers, user ids, names and other readable runs inside, is judged as normal, and anything not proven public is judged whole

package redact

import (
	"bytes"
	"crypto/ecdh"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/binary"
	"math/big"
	"math/bits"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

var (
	// blockBegin matches the line a PEM block starts with, or an SSH2 one with its four dashes, its group is the block's type
	blockBegin = regexp.MustCompile(`----[- ]BEGIN ([A-Za-z0-9][A-Za-z0-9 ._]*?)[- ]----`)
	// bareDER matches base64 of a long DER sequence, over any number of lines, like a certificate in XML with no PEM lines
	bareDER = regexp.MustCompile(`MI[GHI](?:[A-Za-z0-9+/]|\s)+={0,2}`)
	// bareSSH matches base64 of an SSH public key with no type before it, its type's length is the 4 bytes it starts with, AAAA
	bareSSH = regexp.MustCompile(`AAAA[A-Za-z0-9+/]{16,}={0,2}`)
)

// proof gathers the text inside public material that its structure doesnt prove, which the judge reads in place of the material,
// and whether a primitive broke its type's grammar, a time, a BOOLEAN, a serial or a count that isnt one, which no client accepts, so the material isnt proven
type proof struct {
	held   strings.Builder
	broken bool
	// wrapped counts the OCTET and BIT STRINGs holdWrapped is inside, whose DER may be a key id's or a signature's random bytes that parse by chance
	wrapped int
}

// refuse marks the proof failed, a primitive b broke its grammar, unless its inside bytes that may be DER only by chance, which are held as readable runs
func (p *proof) refuse(b []byte) {
	if p.wrapped > 0 {
		holdRuns(b, p)
		return
	}
	p.broken = true
}

// text holds a string of the tag as holdText does, unless its inside bytes that may be DER only by chance and isnt wholeText, as a key id's or a signature's random bytes
// that parse as a string arent, which are held as readable runs
func (p *proof) text(tag int, b []byte) {
	if p.wrapped > 0 && !wholeText(tag, b) {
		holdRuns(b, p)
		return
	}
	holdText(tag, b, p)
}

// hold adds s to the text the judge reads
func (p *proof) hold(s string) {
	if s != "" {
		p.held.WriteString(s)
		p.held.WriteByte('\n')
	}
}

// cutPublic gives back text with each block that is proven the public material its type names, each run of base64 that is a whole certificate or public key,
// and the base64 of each SSH public key, swapped for the text inside them their structure doesnt prove, so the judge reads only what could be secret
// a block that isnt proven, isnt closed, names a private type, or holds a private key stays in, and so does the text a PGP signature signs, which has no end line
// lines can end in LF, CRLF or CR, be indented, or be joined into one line with spaces
func cutPublic(s string) string {
	s, _ = cutPublicOf(s)
	return s
}

// privateBlockWhy is why a value holding a block whose body is a private key's DER, under any name, is a secret
const privateBlockWhy = "a private key in a block"

// brokenProofWhy is why a value is a secret when a proof of the public material in it panicked, the value is redacted whole rather than read in part
const brokenProofWhy = "public material its proof couldnt read"

// proofPanics counts the proofs that panicked, each failed closed, the value redacted whole
var proofPanics atomic.Int64

// ProofPanics gives back how many proofs of public material panicked since the process started, each value was redacted whole, none crashed the redactor
func ProofPanics() int64 { return proofPanics.Load() }

// failClosed is deferred at the top of a proof, a panic inside is counted and fail is run, so the proof fails closed and never crashes the redactor
func failClosed(fail func()) {
	if recover() != nil {
		proofPanics.Add(1)
		fail()
	}
}

// proofFault is nil but in the tests, which set it to panic at the start of each proof, publicArmor, derPublic, sshKeyHeld and hidesPrivateKey, and check it fails closed
var proofFault func()

// cutPublicOf is cutPublic that also tells why the value is a secret, when a block under any name holds a private key, so a key written under a public name,
// or one the judge doesnt know, is one, or when a proof panicked, so the value is redacted whole, empty when neither
func cutPublicOf(v string) (out, why string) {
	defer failClosed(func() { out, why = v, brokenProofWhy })
	s := v
	private := false
	// inside gathers the text each proof held, which the credential patterns read once the material is cut, invoking heldWhy, its defined below
	var inside strings.Builder
	if strings.Contains(s, "BEGIN ") {
		s, private = cutBlocks(s, &inside)
	}
	if strings.Contains(s, "MI") {
		// invoking bareDERPublic, its defined below
		s = bareDER.ReplaceAllStringFunc(s, func(run string) string {
			if held, ok := bareDERPublic(run); ok {
				return keepHeld(held, &inside)
			}
			return run
		})
	}
	if strings.Contains(s, "AAAA") {
		// invoking cutPublicSSH for a key after its type, as known_hosts and authorized_keys write one, its defined in payload.go
		s = cutPublicSSH(s, &inside)
		s = bareSSH.ReplaceAllStringFunc(s, func(run string) string {
			if b, err := base64.StdEncoding.DecodeString(run); err == nil {
				if held, ok := sshKeyHeld(b); ok {
					return keepHeld(held, &inside)
				}
			}
			return run
		})
	}
	if private {
		return s, privateBlockWhy
	}
	return s, heldWhy(inside.String())
}

// keepHeld adds the text a proof held to inside, for heldWhy, and gives it back on lines of its own, in place of the material
func keepHeld(held string, inside *strings.Builder) string {
	inside.WriteString(held)
	inside.WriteByte('\n')
	return "\n" + held + "\n"
}

// heldWhy tells why the text proofs held inside public material is a secret, by the credential patterns, or empty when it isnt one
// the patterns ran on the value as written, the base64, which never shows what a certificate's names, extensions or zero-cut runs say, so they read the text decoded here,
// an access key id, a token or a private key's header is a credential in a subject's CN as anywhere, and a chance match in base64 is no part of this text
// a URL whose path names a certificate or CRL file, as an issuer's or a CRL's locator in a certificate does, like /pki/certs/AcmeCodeSigningCA2026_2026-01-01.crt,
// names public material, its file name isnt a token, it was judged with the rest of the held text before (candidatesWhy in candidate.go), so the patterns look past it
func heldWhy(held string) string {
	if strings.TrimSpace(held) == "" {
		return ""
	}
	// going through what the patterns find, at most maxHeldLocators locators looked past, invoking valueSpan, its defined in patterns.go
	for range maxHeldLocators {
		why, start, end := valueSpan(held)
		if why != urlPathWhy || !publicFileName(held[start:end]) {
			return why
		}
		held = held[:start] + Placeholder + held[end:]
	}
	return urlPathWhy
}

// maxHeldLocators is how many URLs naming public files heldWhy looks past, more than any certificate holds, past it the URL is judged a token
const maxHeldLocators = 16

// publicFileExtensions are the extensions of files that hold a certificate, a chain or a CRL, which an issuer's and a CRL's locators name
var publicFileExtensions = []string{".crt", ".cer", ".der", ".pem", ".crl", ".p7c", ".p7b"}

// publicFileName tells if a piece of a URL's path is a file name with the extension of public material
func publicFileName(piece string) bool {
	lower := strings.ToLower(piece)
	for _, x := range publicFileExtensions {
		if strings.HasSuffix(lower, x) {
			return true
		}
	}
	return false
}

// publicBase64 tells if v is the standard base64 of a whole certificate, public key or SSH public key, with nothing around it, as a bare value or after a flag,
// and the text inside it its structure doesnt prove holds no secret, and if its proof panicked or that text holds a credential, so the caller treats v as a secret
func publicBase64(v string) (public, broken bool) {
	defer failClosed(func() { public, broken = false, true })
	// invoking encodedShape, the cheap check first, its defined in decode.go
	if len(v) < minPublicBase64 || !encodedShape(v) {
		return false, false
	}
	b, err := base64.StdEncoding.DecodeString(v)
	if err != nil {
		return false, false
	}
	switch {
	case strings.HasPrefix(v, "M"):
		// invoking derPublic, its defined below, and candidateWhy for the text inside, its defined in candidate.go
		held, ok := derPublic(b)
		return heldPublic(held, ok)
	case strings.HasPrefix(v, "AAAA"):
		held, ok := sshKeyHeld(b)
		return heldPublic(held, ok)
	}
	return false, false
}

// heldPublic is publicBase64's answer for material proven or not, by ok, and the text its proof held: public when that text holds no secret,
// and a secret, as a broken proof is, when the credential patterns find one in it, invoking heldWhy and candidateWhy, theyre defined above and in candidate.go
func heldPublic(held string, ok bool) (public, secret bool) {
	switch {
	case !ok:
		return false, false
	case heldWhy(held) != "":
		return false, true
	}
	return strings.TrimSpace(held) == "" || candidateWhy(held) == "", false
}

// minPublicBase64 is the shortest base64 publicBase64 reads, an Ed25519 public key's, the smallest public material there is
const minPublicBase64 = 40

// cutBlocks is cutPublicOf of the blocks alone, each block is swapped whole for its headers and the text it holds, or stays as it is
func cutBlocks(s string, inside *strings.Builder) (string, bool) {
	var out strings.Builder
	private := false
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
		if ended {
			held, ok, der := publicArmor(kind, body)
			if ok {
				out.WriteString(keepHeld(held, inside))
				s = rest
				continue
			}
			// checking if what the block holds is a private key, whatever its name, invoking holdsPrivate, its defined below
			private = private || len(der) > 0 && holdsPrivate(der)
		}
		out.WriteString(begin)
		s = s[at[1]:]
	}
	return out.String(), private
}

// bareDERPublic tells if a run of base64 is a whole certificate or public key, its whitespace taken out, and gives back the text inside it to judge
func bareDERPublic(run string) (string, bool) {
	der, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(run), ""))
	if err != nil {
		return "", false
	}
	return derPublic(der)
}

// derPublic tells if der is a whole certificate or public key, and gives back the text inside it to judge
func derPublic(der []byte) (string, bool) {
	if proofFault != nil {
		proofFault()
	}
	var p proof
	if !certificate(der, &p) && !spki(der) {
		return "", false
	}
	return proven(der, &p)
}

// publicArmor tells if the body of a block of one type is proven the public material the type names, and gives back its headers and the text inside it to judge
// PGP and SSH2 armor can start with "Key: value" headers, ssh-keygen -e and gpg --comment write a Comment, the headers are judged, never left out
// a header after the base64 starts, or a line after PGP's checksum, means it isnt public, so is a PEM block with headers, as an encrypted key's Proc-Type
// der is what the block's base64 holds, when it decodes, for the caller to check for a private key
func publicArmor(kind, body string) (string, bool, []byte) {
	if proofFault != nil {
		proofFault()
	}
	armored := strings.HasPrefix(kind, "PGP ") || strings.HasPrefix(kind, "SSH2 ")
	var p proof
	var b64 strings.Builder
	var sum string
	inBody, more := false, false
	// going through the lines, a CR ends a line too, and the spaces in a line go, a block can be joined into one line with spaces
	for _, line := range strings.FieldsFunc(body, func(r rune) bool { return r == '\n' || r == '\r' }) {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
			continue
		case armored && !inBody && (more || strings.Contains(line, ":")):
			// a header, an SSH2 one goes on to the next line when it ends in a backslash
			p.hold(line)
			more = strings.HasSuffix(line, `\`)
			continue
		}
		inBody = true
		// going through the line's words, a base64 line never starts with =, so a word of = and four more is PGP's checksum, the last word there is
		for _, w := range strings.Fields(line) {
			switch {
			case sum != "":
				return "", false, nil
			case armored && len(w) == 5 && w[0] == '=':
				sum = w[1:]
			default:
				b64.WriteString(w)
			}
		}
	}
	der, err := base64.StdEncoding.DecodeString(b64.String())
	if err != nil || len(der) == 0 {
		return "", false, nil
	}
	// checking PGP's checksum, a CRC-24 of what the base64 holds, if its there
	if sum != "" {
		c, err := base64.StdEncoding.DecodeString(sum)
		if err != nil || len(c) != 3 || uint32(c[0])<<16|uint32(c[1])<<8|uint32(c[2]) != crc24(der) {
			return "", false, der
		}
	}
	// invoking publicDER and proven, theyre defined below
	if !publicDER(kind, der, &p) {
		return "", false, der
	}
	held, ok := proven(der, &p)
	return held, ok, der
}

// crc24 is OpenPGP armor's checksum of b
func crc24(b []byte) uint32 {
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
	return crc & 0xffffff
}

// minHeldRun is the shortest run of readable bytes inside public material that is read for a private key written as text
const minHeldRun = 12

// proven finishes a proof of der: it fails when a private key rides anywhere inside, as DER, as an OpenSSH key, or as PEM or base64 text in a field,
// and otherwise gives back the text the judge reads in its place, what the proof held and, for ASN.1, every string inside, as names, URLs, comments and aliases are
func proven(der []byte, p *proof) (string, bool) {
	// invoking holdsPrivate, its defined below
	if holdsPrivate(der) {
		return "", false
	}
	if len(der) > 0 && der[0] == 0x30 {
		// invoking holdStrings, its defined below
		holdStrings(der, p, 0)
	}
	if p.broken {
		return "", false
	}
	return p.held.String(), true
}

// maxStringDepth is how deep holdStrings walks, deeper than any public material nests
const maxStringDepth = 32

// holdStrings walks the DER values in b, and each primitive value is checked to its type's grammar or held for the judge:
// a string of any string type as its text, BMPString and UniversalString decoded, a tagged value that is all printable, as a name in a certificate's alternative names is,
// a time or a BOOLEAN that isnt well formed refuses the proof, the strings in an OCTET or BIT STRING that holds DER, as an extension's value does,
// and of any other primitive, an INTEGER, an object identifier, a key id or bytes that arent DER, each readable run longer than a key's bytes may hold
// bytes that dont parse, or that nest deeper than maxStringDepth, are held as readable runs too, so nothing is passed over unread
func holdStrings(b []byte, p *proof, depth int) {
	if depth > maxStringDepth {
		holdRuns(b, p)
		return
	}
	// names is whether b is a list of alternative names, each a tagged value, as GeneralNames is, known only once a name of a text form isnt all printable
	all, names := b, 0
	for len(b) > 0 {
		var v asn1.RawValue
		rest, err := asn1.Unmarshal(b, &v)
		if err != nil {
			holdRuns(b, p)
			return
		}
		b = rest
		switch {
		case v.IsCompound:
			holdStrings(v.Bytes, p, depth+1)
		case v.Class == asn1.ClassUniversal && textTags[v.Tag]:
			// invoking text, its defined below
			p.text(v.Tag, v.Bytes)
		case is(v, asn1.TagUTCTime) || is(v, asn1.TagGeneralizedTime):
			if !timeText(v.Tag, v.Bytes) {
				p.refuse(v.Bytes)
			}
		case is(v, asn1.TagBoolean):
			if len(v.Bytes) != 1 || v.Bytes[0] != 0 && v.Bytes[0] != 0xff {
				p.refuse(v.Bytes)
			}
		case v.Class != asn1.ClassUniversal && printableBytes(v.Bytes):
			p.hold(string(v.Bytes))
		case v.Class == asn1.ClassApplication || v.Class == asn1.ClassPrivate:
			// a value of an application's or a private tag, which no public material this proves writes, is read as text, whatever bytes cut it
			p.text(asn1.TagIA5String, v.Bytes)
		case v.Class == asn1.ClassContextSpecific && (v.Tag == 1 || v.Tag == 2 || v.Tag == 6) && generalNames(all, &names):
			// an alternative name's mail, DNS name or URI, an IA5String under its tag, read as its UTF8String twin is, whatever bytes cut it
			p.text(asn1.TagIA5String, v.Bytes)
		case is(v, asn1.TagOctetString) && printableBytes(v.Bytes):
			p.hold(string(v.Bytes))
		case is(v, asn1.TagOctetString):
			if !holdWrapped(v.Bytes, p, depth) {
				holdRuns(v.Bytes, p)
			}
		case is(v, asn1.TagBitString) && len(v.Bytes) > 1 && v.Bytes[0] == 0:
			if !holdWrapped(v.Bytes[1:], p, depth) {
				holdRuns(v.Bytes, p)
			}
		default:
			holdRuns(v.Bytes, p)
		}
	}
}

// holdWrapped is holdStrings of what an OCTET or BIT STRING holds, when its one constructed DER value, one string or one OCTET STRING, as an extension's value is,
// never of a key's or a signature's bytes, which are one such value only by chance, and tells if it was
// a grammar broken inside holds the bytes rather than refusing the proof, as a key id's random bytes can parse as a time by chance;
// the fields a check proves, an extension's flag, a path length, a serial, a validity or a signing time, are outside one or checked by that check
func holdWrapped(b []byte, p *proof, depth int) bool {
	if v, ok := one(b); ok && (v.IsCompound || v.Class == asn1.ClassUniversal && (textTags[v.Tag] || v.Tag == asn1.TagOctetString)) {
		p.wrapped++
		holdStrings(b, p, depth+1)
		p.wrapped--
		return true
	}
	return false
}

// holdRuns holds each run of readable bytes in b longer than maxKeyText, the most a key's or a signature's bytes hold by chance, each run alone,
// so text in a primitive the structure doesnt read as text, an INTEGER, a key id, a fingerprint or bytes that dont parse, is judged
// bytes that are cutText, text cut by other bytes, are held whole, as a UTF8String of them is, so text cut into runs no longer than a key's may hold is judged too
func holdRuns(b []byte, p *proof) {
	start, readable := -1, 0
	var runs [][2]int
	for i := 0; i <= len(b); i++ {
		if i < len(b) && b[i] >= 0x20 && b[i] < 0x7f {
			readable++
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 && i-start > maxKeyText {
			runs = append(runs, [2]int{start, i})
		}
		start = -1
	}
	if cutText(b, readable, len(b)) {
		p.hold(string(b))
		return
	}
	for _, r := range runs {
		p.hold(string(b[r[0]:r[1]]))
	}
	// text whose letters are cut by zero bytes, UTF-16 or UTF-32 of either byte order or cut by NULs, is read with the zeros taken out
	if z := bytes.Count(b, []byte{0}); z > 0 && cutText(b, readable, len(b)-z) {
		p.hold(string(bytes.ReplaceAll(b, []byte{0}, nil)))
		return
	}
	for _, t := range zeroCutRuns(b) {
		p.hold(t)
	}
}

// zeroCutRuns gives the runs of readable bytes in b longer than maxKeyText once its zero bytes are taken out, each run with a zero inside it
func zeroCutRuns(b []byte) []string {
	if bytes.IndexByte(b, 0) < 0 {
		return nil
	}
	var out []string
	var cur []byte
	zero := false
	flush := func() {
		if zero && len(cur) > maxKeyText {
			out = append(out, string(cur))
		}
		cur, zero = cur[:0], false
	}
	for _, c := range b {
		switch {
		case c >= 0x20 && c < 0x7f:
			cur = append(cur, c)
		case c == 0:
			if len(cur) > 0 {
				zero = true
			}
		default:
			flush()
		}
	}
	flush()
	return out
}

// wholeText tells if b, a string of the tag, is text rather than random bytes: graphic or format characters of its type, a BMPString as UTF-16 and a UniversalString as UTF-32
// of either byte order, any other as UTF-8, or more than maxKeyText of its bytes readable and half or more of them but its zeros,
// as text cut by other bytes is and a key id's random bytes, about three in eight readable, almost never are
func wholeText(tag int, b []byte) bool {
	readable, zeros := 0, 0
	for _, c := range b {
		switch {
		case c >= 0x20 && c < 0x7f:
			readable++
		case c == 0:
			zeros++
		}
	}
	if readable > maxKeyText && 2*readable >= len(b)-zeros {
		return true
	}
	graphic := func(r rune) bool {
		return r == '\t' || r == '\n' || r == '\r' || r != utf8.RuneError && (unicode.IsGraphic(r) || unicode.Is(unicode.Cf, r))
	}
	switch {
	case tag == asn1.TagBMPString && len(b)%2 == 0:
		for _, le := range []bool{false, true} {
			u := make([]uint16, len(b)/2)
			for i := range u {
				if le {
					u[i] = binary.LittleEndian.Uint16(b[2*i:])
				} else {
					u[i] = binary.BigEndian.Uint16(b[2*i:])
				}
			}
			if allRunes(utf16.Decode(u), graphic) {
				return true
			}
		}
		return false
	case tag == tagUniversalString && len(b)%4 == 0:
		for _, le := range []bool{false, true} {
			r := make([]rune, len(b)/4)
			for i := range r {
				if le {
					r[i] = rune(binary.LittleEndian.Uint32(b[4*i:]))
				} else {
					r[i] = rune(binary.BigEndian.Uint32(b[4*i:]))
				}
			}
			if allRunes(r, graphic) {
				return true
			}
		}
		return false
	}
	return utf8.Valid(b) && allRunes([]rune(string(b)), graphic)
}

// allRunes tells if every rune of r is ok
func allRunes(r []rune, ok func(rune) bool) bool {
	for _, c := range r {
		if !ok(c) {
			return false
		}
	}
	return true
}

// generalNames tells if all, the values holdStrings walks, is where an alternative name sits, as GeneralNames, an access description's location,
// or a name constraint's subtree is, so its mail, DNS name or URI, tagged [1], [2] or [6], is read as text: no universal value but an object identifier,
// no [1] that is constructed, and not first a primitive [0], so the serial in an authority key id, after its key id or its issuer's names,
// and a certificate's unique ids, beside its serial and key, arent read as text; known caches the answer, 0 not yet known, 1 yes, 2 no
func generalNames(all []byte, known *int) bool {
	if *known == 0 {
		*known = 1
		for first := true; len(all) > 0; first = false {
			var v asn1.RawValue
			rest, err := asn1.Unmarshal(all, &v)
			if err != nil || v.Class == asn1.ClassUniversal && v.Tag != asn1.TagOID || v.Class == asn1.ClassContextSpecific && (v.Tag == 1 && v.IsCompound || v.Tag == 0 && !v.IsCompound && first) {
				*known = 2
				break
			}
			all = rest
		}
	}
	return *known == 1
}

// textTags are the string types holdStrings reads as text, a name's stringTags and the rest of ASN.1's, ObjectDescriptor, VideotexString, GraphicString and GeneralString
var textTags = map[int]bool{asn1.TagUTF8String: true, asn1.TagPrintableString: true, asn1.TagIA5String: true, asn1.TagT61String: true, asn1.TagBMPString: true,
	asn1.TagNumericString: true, 26: true, 28: true, 7: true, 21: true, 25: true, 27: true}

// holdText holds a string of the tag in each text a library may read it as, so the judge reads every one of them as it reads a UTF8String of that text:
// a string of one byte a character as its bytes, and as Latin-1 when they arent UTF-8, as T61String is read;
// a BMPString as UTF-16 and a UniversalString as UTF-32, each in both byte orders, a decode only when it reads some ASCII, as a token is written,
// and as its bytes when they hold ASCII, two readable bytes side by side as whole, else the readable bytes alone joined, so text cut by any byte is read;
// a real name's UTF-16 or UTF-32 bytes, a zero or a script's high byte before each letter, give back only the name's own letters
func holdText(tag int, b []byte, p *proof) {
	switch {
	case tag == asn1.TagBMPString && len(b)%2 == 0:
		be, le := make([]uint16, len(b)/2), make([]uint16, len(b)/2)
		for i := range be {
			be[i], le[i] = binary.BigEndian.Uint16(b[2*i:]), binary.LittleEndian.Uint16(b[2*i:])
		}
		holdBytes(b, p)
		p.hold(string(utf16.Decode(be)))
		holdASCII(string(utf16.Decode(le)), p)
	case tag == tagUniversalString && len(b)%4 == 0:
		be, le := make([]rune, len(b)/4), make([]rune, len(b)/4)
		for i := range be {
			be[i], le[i] = rune(binary.BigEndian.Uint32(b[4*i:])), rune(binary.LittleEndian.Uint32(b[4*i:]))
		}
		holdBytes(b, p)
		p.hold(string(be))
		holdASCII(string(le), p)
	default:
		// a BMPString or UniversalString of a length its code units dont fill is read as its bytes too
		holdRaw(b, p)
	}
}

// holdRaw holds b as a UTF8String's bytes are read, as written, and as Latin-1 when they arent UTF-8, as T61String is read
func holdRaw(b []byte, p *proof) {
	p.hold(string(b))
	if !utf8.Valid(b) {
		r := make([]rune, len(b))
		for i, c := range b {
			r[i] = rune(c)
		}
		p.hold(string(r))
	}
}

// holdBytes holds a BMPString's or UniversalString's bytes as a reader that ignores the tag reads them: whole when two readable bytes sit side by side,
// otherwise its readable bytes joined, when there are any, so ASCII cut into single bytes by any other byte is read as one text
func holdBytes(b []byte, p *proof) {
	var alone []byte
	for i, c := range b {
		if c < 0x20 || c >= 0x7f {
			continue
		}
		if i+1 < len(b) && b[i+1] >= 0x20 && b[i+1] < 0x7f {
			holdRaw(b, p)
			return
		}
		alone = append(alone, c)
	}
	p.hold(string(alone))
}

// holdASCII holds s, a decode in a byte order a string's tag doesnt name, only when it reads some printable ASCII, as a token written in that order does,
// so a real name, whose bytes read in the other order are other scripts' letters, adds nothing
func holdASCII(s string, p *proof) {
	for _, c := range s {
		if c >= 0x20 && c < 0x7f {
			p.hold(s)
			return
		}
	}
}

// tagUniversalString is ASN.1's UniversalString, UTF-32, which encoding/asn1 doesnt name
const tagUniversalString = 28

// timeText tells if b is a well-formed UTCTime or GeneralizedTime: YYMMDDHHMM or YYYYMMDDHHMM, then seconds, for GeneralizedTime a fraction too,
// then Z or an offset of +hhmm or -hhmm, as RFC 5280 and the older forms a few long-lived roots still carry write them
func timeText(tag int, b []byte) bool {
	digits := func(n int) bool {
		if len(b) < n {
			return false
		}
		for _, c := range b[:n] {
			if c < '0' || c > '9' {
				return false
			}
		}
		b = b[n:]
		return true
	}
	year := 2
	if tag == asn1.TagGeneralizedTime {
		year = 4
	}
	if !digits(year + 8) {
		return false
	}
	if len(b) >= 2 && b[0] >= '0' && b[0] <= '9' && !digits(2) {
		return false
	}
	if tag == asn1.TagGeneralizedTime && len(b) > 1 && (b[0] == '.' || b[0] == ',') {
		b = b[1:]
		n := 0
		for n < len(b) && b[n] >= '0' && b[n] <= '9' {
			n++
		}
		if n == 0 || !digits(n) {
			return false
		}
	}
	switch {
	case len(b) == 1 && b[0] == 'Z':
		return true
	case len(b) == 5 && (b[0] == '+' || b[0] == '-'):
		b = b[1:]
		return digits(4)
	}
	return tag == asn1.TagGeneralizedTime && len(b) == 0
}

// maxSerial is the most bytes a certificate's serial, a CRL entry's or a signer's may have, RFC 5280's 20 octets
const maxSerial = 20

// maxSmallInteger is the most bytes an extension's count, as a path length or a number of certificates to skip, has, a 32-bit number
const maxSmallInteger = 4

// holdLong refuses the proof when an INTEGER's magnitude is longer than its field allows, as Go refuses a certificate of one, so a piece of text no judge would flag cant ride in it
func holdLong(v asn1.RawValue, most int, p *proof) {
	b := v.Bytes
	if len(b) > 1 && b[0] == 0 {
		b = b[1:]
	}
	if len(b) > most {
		p.refuse(v.Bytes)
	}
}

// printableBytes tells if b is printable ASCII and not empty
func printableBytes(b []byte) bool {
	for _, c := range b {
		if c < 0x20 || c >= 0x7f {
			return false
		}
	}
	return len(b) > 0
}

// holdsPrivate tells if a private key rides anywhere in b: as DER, hidesPrivateKey finds it, or as text or an OpenSSH key's bytes, holdsPrivateText finds it
func holdsPrivate(b []byte) bool {
	// invoking readableRuns and holdsPrivateText, theyre defined below
	return hidesPrivateKey(b) || holdsPrivateText(readableRuns(b))
}

// maxKeyText is the longest run of readable bytes a key or signature's bytes may hold, a longer one comes by chance almost never, about once in 10^8 kilobytes,
// so a key or signature holding one is text framed as a key, not a key
const maxKeyText = 19

// noText tells if b, a key's or signature's bytes, holds no run of readable bytes longer than maxKeyText and isnt cutText, text cut into shorter runs
func noText(b []byte) bool {
	run, readable := 0, 0
	for _, c := range b {
		if c >= 0x20 && c < 0x7f {
			readable++
			if run++; run > maxKeyText {
				return false
			}
			continue
		}
		run = 0
	}
	return !cutText(b, readable, len(b)) && len(zeroCutRuns(b)) == 0
}

// cutText tells if b, of length n but its zeros when they're taken out, readable of them readable, is text cut by other bytes rather than a key's, a key id's
// or a signature's random bytes: more than maxKeyText readable, three in four of them or more, and the bytes that cut it, but zeros, of two values at most,
// as a separator or two between pieces are; random bytes, about three in eight readable and the rest of any of 161 values, almost never are
func cutText(b []byte, readable, n int) bool {
	if readable <= maxKeyText || 4*readable < 3*n {
		return false
	}
	var cutters [2]byte
	seen := 0
	for _, c := range b {
		if c == 0 || c >= 0x20 && c < 0x7f || seen > 0 && cutters[0] == c || seen > 1 && cutters[1] == c {
			continue
		}
		if seen == 2 {
			return false
		}
		cutters[seen] = c
		seen++
	}
	return true
}

// opensshMagic starts an OpenSSH private key, its bytes once its base64 is decoded
var opensshMagic = []byte("openssh-key-v1\x00")

// readableRuns gives back the runs of printable ASCII in b, minHeldRun long or longer
func readableRuns(b []byte) []string {
	var runs []string
	start := -1
	for i := 0; i <= len(b); i++ {
		if i < len(b) && b[i] >= 0x20 && b[i] < 0x7f {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 && i-start >= minHeldRun {
			runs = append(runs, string(b[start:i]))
		}
		start = -1
	}
	return runs
}

// holdsPrivateText tells if a readable run holds a private key as text: a PEM private key's lines, a PuTTY key, or base64 of a key's DER or of an OpenSSH key
func holdsPrivateText(runs []string) bool {
	for _, r := range runs {
		if strings.Contains(r, "PRIVATE KEY") || strings.Contains(r, "PuTTY-User-Key-File") || strings.Contains(r, "openssh-key-v1") {
			return true
		}
		for _, w := range strings.FieldsFunc(r, func(c rune) bool { return !base64Char(c) }) {
			if len(w) < minPublicBase64 {
				continue
			}
			// the run can start or end with a byte of the DER around the text that is in base64's alphabet, so each of the first four starts is tried,
			// up to the padding, or the last whole group of four
			for i := range 4 {
				t := w[i:]
				if end := strings.IndexByte(t, '='); end >= 0 {
					t = strings.TrimRight(t[:end], "=")
				}
				t = t[:len(t)-len(t)%4]
				for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
					if d, err := enc.DecodeString(t); err == nil && (hidesPrivateKey(d) || bytes.Contains(d, opensshMagic)) {
						return true
					}
				}
			}
		}
	}
	return false
}

// base64Char tells if c is in standard or URL base64's alphabet, its padding among them
func base64Char(c rune) bool {
	return 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '+' || c == '/' || c == '-' || c == '_' || c == '='
}

// publicDER tells if der, a block's body, is proven the public material the block's type names, each element checked against what that kind holds
// a CRL is kept only when Go parses it, an attribute certificate never is, and any other type isnt public
func publicDER(kind string, der []byte, p *proof) bool {
	switch kind {
	case "CERTIFICATE", "X509 CERTIFICATE":
		return certificate(der, p)
	case "PUBLIC KEY":
		return spki(der)
	case "RSA PUBLIC KEY":
		return rsaPublic(der)
	case "CERTIFICATE REQUEST", "NEW CERTIFICATE REQUEST":
		return request(der, p)
	case "X509 CRL":
		return revocationList(der, p)
	case "TRUSTED CERTIFICATE":
		return trustedCertificate(der, p)
	case "DH PARAMETERS":
		return dhParameters(der)
	case "X9.42 DH PARAMETERS":
		return x942Parameters(der)
	case "PKCS7", "CMS":
		return signedData(der, p)
	case "EC PARAMETERS":
		v, ok := one(der)
		return ok && curveSizes[oidOf(v)] > 0
	case "PGP PUBLIC KEY BLOCK":
		return pgpPackets(der, false, p)
	case "PGP SIGNATURE":
		return pgpPackets(der, true, p)
	case "SSH2 PUBLIC KEY":
		held, ok := sshKeyHeld(der)
		p.hold(held)
		return ok
	case "SSH SIGNATURE":
		return sshSignature(der, p)
	}
	return false
}

// the kinds of signature a known signature algorithm makes, each with the lengths it can have
const (
	sigECDSA = iota + 1
	sigRSA
	sigEd25519
	sigEd448
	sigDSA
)

// object identifiers this file names more than once, the Edwards and Montgomery curves' under their arc, 1.3.101
const (
	oidEdwards   = "1.3.101."
	oidRSA       = "1.2.840.113549.1.1.1"
	oidRSAPSS    = "1.2.840.113549.1.1.10"
	oidECKey     = "1.2.840.10045.2.1"
	oidDSA       = "1.2.840.10040.4.1"
	oidEd25519   = oidEdwards + "112"
	oidEd448     = oidEdwards + "113"
	oidX25519    = oidEdwards + "110"
	oidX448      = oidEdwards + "111"
	oidP256      = "1.2.840.10045.3.1.7"
	oidP384      = "1.3.132.0.34"
	oidP521      = "1.3.132.0.35"
	oidData      = "1.2.840.113549.1.7.1"
	oidSigned    = "1.2.840.113549.1.7.2"
	oidPGP25519  = "1.3.6.1.4.1.3029.1.5.1"
	oidPGPEd     = "1.3.6.1.4.1.11591.15.1"
	oidExtReq    = "1.2.840.113549.1.9.14"
	oidMSExtReq  = "1.3.6.1.4.1.311.2.1.14"
	oidAnyUsage  = "2.5.29.37.0"
	oidUsageArcs = "1.3.6.1.5.5.7.3."
)

// signatures are the signature algorithms a certificate, request, CRL or signer can name, and the kind of signature each makes
var signatures = map[string]int{
	"1.2.840.10045.4.1": sigECDSA, "1.2.840.10045.4.3.1": sigECDSA, "1.2.840.10045.4.3.2": sigECDSA, "1.2.840.10045.4.3.3": sigECDSA, "1.2.840.10045.4.3.4": sigECDSA,
	"1.2.156.10197.1.501":  sigECDSA,
	"1.2.840.113549.1.1.4": sigRSA, "1.2.840.113549.1.1.5": sigRSA, oidRSAPSS: sigRSA, "1.2.840.113549.1.1.11": sigRSA, "1.2.840.113549.1.1.12": sigRSA,
	"1.2.840.113549.1.1.13": sigRSA, "1.2.840.113549.1.1.14": sigRSA,
	oidEd25519: sigEd25519, oidEd448: sigEd448,
	"1.2.840.10040.4.3": sigDSA, "2.16.840.1.101.3.4.3.1": sigDSA, "2.16.840.1.101.3.4.3.2": sigDSA,
}

// digests are the digest algorithms PKCS7 and CMS signed data can name
var digests = map[string]bool{
	"1.2.840.113549.2.5": true, "1.3.14.3.2.26": true, "2.16.840.1.101.3.4.2.1": true, "2.16.840.1.101.3.4.2.2": true, "2.16.840.1.101.3.4.2.3": true,
	"2.16.840.1.101.3.4.2.4": true, "2.16.840.1.101.3.4.2.6": true, "2.16.840.1.101.3.4.2.8": true, "2.16.840.1.101.3.4.2.9": true, "2.16.840.1.101.3.4.2.10": true,
}

// curveSizes are the named curves an EC public key can be on, and the bytes in one coordinate of a point on each
var curveSizes = map[string]int{
	oidP256: 32, oidP384: 48, oidP521: 66, "1.3.132.0.33": 28, "1.2.840.10045.3.1.1": 24, "1.3.132.0.10": 32, "1.2.156.10197.1.301": 32,
	// brainpool, r1 and t1 of each size
	"1.3.36.3.3.2.8.1.1.1": 20, "1.3.36.3.3.2.8.1.1.2": 20, "1.3.36.3.3.2.8.1.1.3": 24, "1.3.36.3.3.2.8.1.1.4": 24, "1.3.36.3.3.2.8.1.1.5": 28,
	"1.3.36.3.3.2.8.1.1.6": 28, "1.3.36.3.3.2.8.1.1.7": 32, "1.3.36.3.3.2.8.1.1.8": 32, "1.3.36.3.3.2.8.1.1.9": 40, "1.3.36.3.3.2.8.1.1.10": 40,
	"1.3.36.3.3.2.8.1.1.11": 48, "1.3.36.3.3.2.8.1.1.12": 48, "1.3.36.3.3.2.8.1.1.13": 64, "1.3.36.3.3.2.8.1.1.14": 64,
}

// nistCurves are the curves crypto/ecdh checks a point is on
var nistCurves = map[string]ecdh.Curve{oidP256: ecdh.P256(), oidP384: ecdh.P384(), oidP521: ecdh.P521()}

// extensions are the X.509 extensions of known kinds a certificate, request or CRL can hold, one of any other kind is proven only when its not critical
var extensions = map[string]bool{}

func init() {
	// RFC 5280's, for certificates and CRLs, each under the certificate extensions' arc, 2.5.29
	for _, arc := range []int{9, 14, 15, 16, 17, 18, 19, 20, 21, 23, 24, 27, 28, 29, 30, 31, 32, 33, 35, 36, 37, 46, 54} {
		extensions[oidCertExtensions+strconv.Itoa(arc)] = true
	}
	for _, o := range []string{
		// PKIX: authority and subject information access, qualified statements, logotypes, TLS features, OCSP's no check
		"1.3.6.1.5.5.7.1.1", "1.3.6.1.5.5.7.1.3", "1.3.6.1.5.5.7.1.11", "1.3.6.1.5.5.7.1.12", "1.3.6.1.5.5.7.1.24", "1.3.6.1.5.5.7.48.1.5",
		// certificate transparency: the SCT list, the poison, and OCSP's SCTs
		"1.3.6.1.4.1.11129.2.4.2", "1.3.6.1.4.1.11129.2.4.3", "1.3.6.1.4.1.11129.2.4.5",
		// S/MIME capabilities, Netscape's and Microsoft's certificate services, Entrust's version
		"1.2.840.113549.1.9.15", "2.16.840.1.113730.1.1", "2.16.840.1.113730.1.2", "2.16.840.1.113730.1.3", "2.16.840.1.113730.1.4", "2.16.840.1.113730.1.7",
		"2.16.840.1.113730.1.8", "2.16.840.1.113730.1.12", "2.16.840.1.113730.1.13", "1.3.6.1.4.1.311.20.2", "1.3.6.1.4.1.311.21.1", "1.3.6.1.4.1.311.21.2",
		"1.3.6.1.4.1.311.21.7", "1.3.6.1.4.1.311.21.10", "1.3.6.1.4.1.311.25.2", "1.2.840.113533.7.65.0",
	} {
		extensions[o] = true
	}
}

// one gives back the one DER value b is, false when b isnt one value with nothing after
func one(b []byte) (asn1.RawValue, bool) {
	var v asn1.RawValue
	rest, err := asn1.Unmarshal(b, &v)
	return v, err == nil && len(rest) == 0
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

// within gives back what v holds when its a constructed value of the class and tag
func within(v asn1.RawValue, class, tag int) ([]asn1.RawValue, bool) {
	if v.Class != class || v.Tag != tag {
		return nil, false
	}
	return elements(v.FullBytes, class, tag)
}

// oidOf gives back v's object identifier, dotted, or empty when v isnt one
func oidOf(v asn1.RawValue) string {
	if !is(v, asn1.TagOID) {
		return ""
	}
	var o asn1.ObjectIdentifier
	if rest, err := asn1.Unmarshal(v.FullBytes, &o); err != nil || len(rest) > 0 {
		return ""
	}
	return o.String()
}

// algorithmID gives back an algorithm identifier's object identifier and what follows it, at most one value, false when v isnt one
func algorithmID(v asn1.RawValue) (string, []asn1.RawValue, bool) {
	parts, ok := within(v, asn1.ClassUniversal, asn1.TagSequence)
	if !ok || len(parts) == 0 || len(parts) > 2 {
		return "", nil, false
	}
	o := oidOf(parts[0])
	return o, parts[1:], o != ""
}

// noParams tells if an algorithm's parameters are absent or NULL
func noParams(params []asn1.RawValue) bool {
	return len(params) == 0 || len(params) == 1 && is(params[0], asn1.TagNull) && len(params[0].Bytes) == 0
}

// bitString gives back what a BIT STRING of whole bytes holds
func bitString(v asn1.RawValue) ([]byte, bool) {
	if !is(v, asn1.TagBitString) || v.IsCompound || len(v.Bytes) == 0 || v.Bytes[0] != 0 {
		return nil, false
	}
	return v.Bytes[1:], true
}

// unsigned gives back the magnitude of a non-negative DER INTEGER, its leading zero taken off, false when v isnt one
func unsigned(v asn1.RawValue) ([]byte, bool) {
	b := v.Bytes
	if !is(v, asn1.TagInteger) || v.IsCompound || len(b) == 0 || b[0]&0x80 != 0 || len(b) > 1 && b[0] == 0 && b[1]&0x80 == 0 {
		return nil, false
	}
	if b[0] == 0 {
		b = b[1:]
	}
	return b, true
}

// unsignedAll gives back the magnitudes of the INTEGERs a sequence holds, n of them, false when it holds anything else
func unsignedAll(v asn1.RawValue, n int) ([][]byte, bool) {
	parts, ok := within(v, asn1.ClassUniversal, asn1.TagSequence)
	if !ok || len(parts) != n {
		return nil, false
	}
	out := make([][]byte, n)
	for i, x := range parts {
		if out[i], ok = unsigned(x); !ok {
			return nil, false
		}
	}
	return out, true
}

// signed tells if der is a signed X.509 object, what was signed, a known signature algorithm, and a signature of a length that algorithm makes, and gives back what was signed and the algorithm
func signed(der []byte) (asn1.RawValue, asn1.RawValue, bool) {
	v, ok := one(der)
	parts, ok2 := within(v, asn1.ClassUniversal, asn1.TagSequence)
	if !ok || !ok2 || len(parts) != 3 || !is(parts[0], asn1.TagSequence) {
		return asn1.RawValue{}, asn1.RawValue{}, false
	}
	alg, params, ok := algorithmID(parts[1])
	kind := signatures[alg]
	sig, ok2 := bitString(parts[2])
	if !ok || !ok2 || kind == 0 || !(noParams(params) || alg == oidRSAPSS && is(params[0], asn1.TagSequence)) || !signatureFits(kind, sig) {
		return asn1.RawValue{}, asn1.RawValue{}, false
	}
	return parts[0], parts[1], true
}

// signatureFits tells if sig has a length, and for ECDSA and DSA the shape, a signature of the kind has
// an RSA signature is as long as its key, 1024 to 8192 bits in steps of 512, ECDSA's and DSA's are two integers no longer than the largest curve's
func signatureFits(kind int, sig []byte) bool {
	if !noText(sig) {
		return false
	}
	switch kind {
	case sigECDSA, sigDSA:
		rs, ok := one(sig)
		if !ok {
			return false
		}
		pair, ok := unsignedAll(rs, 2)
		return ok && len(pair[0]) > 0 && len(pair[0]) <= 66 && len(pair[1]) > 0 && len(pair[1]) <= 66
	case sigRSA:
		return len(sig) >= 128 && len(sig) <= 1024 && len(sig)%64 == 0
	case sigEd25519:
		return len(sig) == 64
	case sigEd448:
		return len(sig) == 114
	}
	return false
}

// certificate tells if der is an X.509 certificate proven from its structure: a signature that fits its known algorithm, then what was signed,
// a version of 1 to 3, a serial of 20 octets or less, the same algorithm, two names, a validity, a public key proven by spki, and extensions knownExtensions proves
// Go refuses a negative serial or a curve it doesnt know, like brainpool, this doesnt, since neither is a way to hide a secret
func certificate(der []byte, p *proof) bool {
	tbs, alg, ok := signed(der)
	if !ok {
		return false
	}
	e, _ := within(tbs, asn1.ClassUniversal, asn1.TagSequence)
	i := 0
	if len(e) > 0 && e[0].Class == asn1.ClassContextSpecific && e[0].Tag == 0 {
		version, ok := elements(e[0].FullBytes, asn1.ClassContextSpecific, 0)
		if !ok || len(version) != 1 || !is(version[0], asn1.TagInteger) || len(version[0].Bytes) != 1 || version[0].Bytes[0] > 2 {
			return false
		}
		i++
	}
	if len(e) < i+6 || !is(e[i], asn1.TagInteger) || e[i].IsCompound || len(e[i].Bytes) == 0 || !bytes.Equal(e[i+1].FullBytes, alg.FullBytes) ||
		!name(e[i+2]) || !validity(e[i+3]) || !name(e[i+4]) || !spki(e[i+5].FullBytes) {
		return false
	}
	// a serial longer than RFC 5280's 20 octets refuses the proof
	holdLong(e[i], maxSerial, p)
	last := 0
	// going through the unique ids, tagged [1] and [2], and the extensions, tagged [3], each once and in order
	for _, x := range e[i+6:] {
		if x.Class != asn1.ClassContextSpecific || x.Tag <= last || x.Tag > 3 {
			return false
		}
		last = x.Tag
		if x.Tag < 3 && x.IsCompound {
			return false
		}
		if x.Tag == 3 {
			in, ok := elements(x.FullBytes, asn1.ClassContextSpecific, 3)
			if !ok || len(in) != 1 || !knownExtensions(in[0], p) {
				return false
			}
		}
	}
	return true
}

// knownExtensions tells if v is a sequence of X.509 extensions, each an object identifier, an optional critical flag, then its value as one DER value in an OCTET STRING
// an extension of a kind not in extensions is proven when its not critical, since proven walks its value like any other, each primitive checked or held;
// a critical one isnt, as no client would accept the certificate, and a value that isnt DER isnt either
// an INTEGER in a value longer than a serial, or a count longer than a 32-bit number, as a path length, refuses the proof
func knownExtensions(v asn1.RawValue, p *proof) bool {
	exts, ok := within(v, asn1.ClassUniversal, asn1.TagSequence)
	if !ok {
		return false
	}
	for _, x := range exts {
		parts, ok := within(x, asn1.ClassUniversal, asn1.TagSequence)
		if !ok || len(parts) < 2 || len(parts) > 3 || len(parts) == 3 && !is(parts[1], asn1.TagBoolean) {
			return false
		}
		o := oidOf(parts[0])
		critical := len(parts) == 3 && !bytes.Equal(parts[1].Bytes, []byte{0})
		if o == "" || !extensions[o] && critical {
			return false
		}
		value := parts[len(parts)-1]
		if !is(value, asn1.TagOctetString) || value.IsCompound {
			return false
		}
		if _, ok := one(value.Bytes); !ok {
			return false
		}
		most := maxSerial
		if o == oidBasicConstraints || o == oidPolicyConstraints || o == oidInhibitAnyPolicy {
			most = maxSmallInteger
		}
		holdLongIntegers(value.Bytes, most, p, 0)
	}
	return true
}

// oidCertExtensions is the certificate extensions' arc, 2.5.29, its object identifiers are built from it so none reads as an address
const oidCertExtensions = "2.5.29."

// the extensions whose INTEGERs are counts, a path length or a number of certificates, 19, 36 and 54 under the arc
var (
	oidBasicConstraints  = oidCertExtensions + strconv.Itoa(19)
	oidPolicyConstraints = oidCertExtensions + strconv.Itoa(36)
	oidInhibitAnyPolicy  = oidCertExtensions + strconv.Itoa(54)
)

// holdLongIntegers refuses the proof for an INTEGER in the DER values of b longer than most bytes, as holdLong does, at any depth holdStrings walks,
// one inside an OCTET STRING in them held as readable runs, as proof.refuse holds one
func holdLongIntegers(b []byte, most int, p *proof, depth int) {
	for len(b) > 0 && depth <= maxStringDepth {
		var v asn1.RawValue
		rest, err := asn1.Unmarshal(b, &v)
		if err != nil {
			return
		}
		b = rest
		switch {
		case v.IsCompound:
			holdLongIntegers(v.Bytes, most, p, depth+1)
		case is(v, asn1.TagInteger):
			holdLong(v, most, p)
		case is(v, asn1.TagOctetString):
			// what an OCTET STRING in the value holds may be a key id's random bytes that parse by chance, so an INTEGER too long in it is held as readable runs
			if w, ok := one(v.Bytes); ok && w.IsCompound {
				p.wrapped++
				holdLongIntegers(v.Bytes, most, p, depth+1)
				p.wrapped--
			}
		}
	}
}

// name tells if v is an X.509 name, a sequence of sets of a type and a string
func name(v asn1.RawValue) bool {
	rdns, ok := within(v, asn1.ClassUniversal, asn1.TagSequence)
	if !ok {
		return false
	}
	for _, rdn := range rdns {
		atvs, ok := within(rdn, asn1.ClassUniversal, asn1.TagSet)
		if !ok || len(atvs) == 0 {
			return false
		}
		for _, atv := range atvs {
			parts, ok := within(atv, asn1.ClassUniversal, asn1.TagSequence)
			if !ok || len(parts) != 2 || oidOf(parts[0]) == "" || parts[1].Class != asn1.ClassUniversal || parts[1].IsCompound || !stringTags[parts[1].Tag] {
				return false
			}
		}
	}
	return true
}

// stringTags are the string types a name's value can be
var stringTags = map[int]bool{asn1.TagUTF8String: true, asn1.TagPrintableString: true, asn1.TagIA5String: true, asn1.TagT61String: true, asn1.TagBMPString: true,
	asn1.TagNumericString: true, 26: true, 28: true}

// validity tells if v is a certificate's validity, two times
func validity(v asn1.RawValue) bool {
	times, ok := within(v, asn1.ClassUniversal, asn1.TagSequence)
	return ok && len(times) == 2 && timeValue(times[0]) && timeValue(times[1])
}

// timeValue tells if v is a UTCTime or a GeneralizedTime
func timeValue(v asn1.RawValue) bool {
	return is(v, asn1.TagUTCTime) || is(v, asn1.TagGeneralizedTime)
}

// spki tells if der is a public key, its algorithm then the key, proven from its structure: RSA's two numbers of lengths an RSA key has,
// a point of its named curve's length, on the curve for the curves crypto/ecdh knows, Ed25519, Ed448, X25519 and X448 keys of their lengths,
// or a DSA key in its group; any other algorithm, or a key of another length, isnt proven
func spki(der []byte) bool {
	v, ok := one(der)
	parts, ok2 := within(v, asn1.ClassUniversal, asn1.TagSequence)
	if !ok || !ok2 || len(parts) != 2 {
		return false
	}
	alg, params, ok := algorithmID(parts[0])
	key, ok2 := bitString(parts[1])
	if !ok || !ok2 || !noText(key) {
		return false
	}
	switch alg {
	case oidRSA:
		return noParams(params) && rsaPublic(key)
	case oidRSAPSS:
		return (len(params) == 0 || is(params[0], asn1.TagSequence)) && rsaPublic(key)
	case oidECKey:
		return len(params) == 1 && ecPoint(key, oidOf(params[0]))
	case oidEd25519, oidX25519:
		return len(params) == 0 && len(key) == 32
	case oidEd448:
		return len(params) == 0 && len(key) == 57
	case oidX448:
		return len(params) == 0 && len(key) == 56
	case oidDSA:
		if len(params) != 1 {
			return false
		}
		pqg, ok := unsignedAll(params[0], 3)
		y, ok2 := one(key)
		ym, ok3 := unsigned(y)
		return ok && ok2 && ok3 && dsaGroup(pqg[0], pqg[1], pqg[2], ym)
	}
	return false
}

// rsaPublic tells if der is a PKCS#1 RSA public key, the modulus and the exponent
func rsaPublic(der []byte) bool {
	v, ok := one(der)
	if !ok {
		return false
	}
	ne, ok := unsignedAll(v, 2)
	return ok && rsaNumbers(ne[0], ne[1])
}

// rsaNumbers tells if n and e, magnitudes, are numbers an RSA public key has: an odd modulus of 1024 to 8192 bits, and a small odd exponent above 1
func rsaNumbers(n, e []byte) bool {
	return noText(n) && len(n) >= 128 && len(n) <= 1024 && n[0] != 0 && n[len(n)-1]&1 == 1 && len(e) > 0 && len(e) <= 8 && e[0] != 0 && e[len(e)-1]&1 == 1 && !(len(e) == 1 && e[0] == 1)
}

// ecPoint tells if key is a point of the length a named curve's points have, uncompressed or compressed, and on the curve when crypto/ecdh knows it
func ecPoint(key []byte, curve string) bool {
	n := curveSizes[curve]
	if n == 0 {
		return false
	}
	c := nistCurves[curve]
	switch {
	case len(key) == 1+2*n && key[0] == 4:
		if c != nil {
			_, err := c.NewPublicKey(key)
			return err == nil
		}
		return true
	case len(key) == 1+n && (key[0] == 2 || key[0] == 3):
		// a compressed point, crypto/ecdh cant check it, Go refuses it on these curves too
		return c == nil
	}
	return false
}

// dsaGroup tells if p, q and g, magnitudes, are a DSA or X9.42 group, and y, when given, a public key in it:
// p of 1024, 2048 or 3072 bits, q of 160, 224 or 256 bits, both probable primes, q dividing p-1, and g, and y, of order q
func dsaGroup(p, q, g, y []byte) bool {
	if len(p) != 128 && len(p) != 256 && len(p) != 384 || len(q) != 20 && len(q) != 28 && len(q) != 32 {
		return false
	}
	P, Q, G := new(big.Int).SetBytes(p), new(big.Int).SetBytes(q), new(big.Int).SetBytes(g)
	unit := big.NewInt(1)
	if new(big.Int).Mod(new(big.Int).Sub(P, unit), Q).Sign() != 0 || !probablePrime(Q) || !probablePrime(P) {
		return false
	}
	// inGroup tells if x is above 1, below p, and of order q
	inGroup := func(x *big.Int) bool {
		return x.Cmp(unit) > 0 && x.Cmp(P) < 0 && new(big.Int).Exp(x, Q, P).Cmp(unit) == 0
	}
	return inGroup(G) && (y == nil || inGroup(new(big.Int).SetBytes(y)))
}

// probablePrime is a Fermat test of n to base 2, one modular power, which a random number passes almost never
func probablePrime(n *big.Int) bool {
	if n.BitLen() < 3 || n.Bit(0) == 0 {
		return false
	}
	return new(big.Int).Exp(big.NewInt(2), new(big.Int).Sub(n, big.NewInt(1)), n).Cmp(big.NewInt(1)) == 0
}

// request tells if der is a certificate request proven from its structure: a signature that fits its known algorithm, then version 0, a name,
// a public key proven by spki, and attributes that are only requested extensions of known kinds; a challenge password or any other attribute isnt proven
func request(der []byte, p *proof) bool {
	info, _, ok := signed(der)
	if !ok {
		return false
	}
	e, _ := within(info, asn1.ClassUniversal, asn1.TagSequence)
	if len(e) != 4 || !is(e[0], asn1.TagInteger) || !bytes.Equal(e[0].Bytes, []byte{0}) || !name(e[1]) || !spki(e[2].FullBytes) {
		return false
	}
	attrs, ok := within(e[3], asn1.ClassContextSpecific, 0)
	if !ok {
		return false
	}
	for _, a := range attrs {
		parts, ok := within(a, asn1.ClassUniversal, asn1.TagSequence)
		if !ok || len(parts) != 2 {
			return false
		}
		if o := oidOf(parts[0]); o != oidExtReq && o != oidMSExtReq {
			return false
		}
		values, ok := within(parts[1], asn1.ClassUniversal, asn1.TagSet)
		if !ok || len(values) != 1 || !knownExtensions(values[0], p) {
			return false
		}
	}
	return true
}

// revocationList tells if der is a CRL Go parses, signed with a signature that fits its known algorithm, with extensions knownExtensions proves,
// an unknown one only when its not critical, and no entry's serial longer than RFC 5280's 20 octets
func revocationList(der []byte, p *proof) bool {
	if _, _, ok := signed(der); !ok {
		return false
	}
	crl, err := x509.ParseRevocationList(der)
	if err != nil {
		return false
	}
	// ext tells if an extension Go parsed is proven, as knownExtensions proves one
	ext := func(x pkix.Extension) bool {
		if !extensions[x.Id.String()] && x.Critical {
			return false
		}
		if _, ok := one(x.Value); !ok {
			return false
		}
		holdLongIntegers(x.Value, maxSerial, p, 0)
		return true
	}
	for _, x := range crl.Extensions {
		if !ext(x) {
			return false
		}
	}
	for _, r := range crl.RevokedCertificateEntries {
		if b := r.SerialNumber.Bytes(); len(b) > maxSerial {
			p.refuse(b)
		}
		for _, x := range r.Extensions {
			if !ext(x) {
				return false
			}
		}
	}
	return true
}

// trustedCertificate tells if der is what openssl writes for a trusted certificate: a certificate, then the extended key usages its trusted and rejected for,
// and an alias, which proven holds for the judge; a key id or other algorithms, which openssl can write too, arent proven
func trustedCertificate(der []byte, p *proof) bool {
	var cert asn1.RawValue
	rest, err := asn1.Unmarshal(der, &cert)
	if err != nil || !certificate(cert.FullBytes, p) {
		return false
	}
	if len(rest) == 0 {
		return true
	}
	parts, ok := elements(rest, asn1.ClassUniversal, asn1.TagSequence)
	if !ok {
		return false
	}
	// usages tells if v holds only extended key usages
	usages := func(v asn1.RawValue, class, tag int) bool {
		in, ok := within(v, class, tag)
		for _, x := range in {
			if o := oidOf(x); o != oidAnyUsage && !strings.HasPrefix(o, oidUsageArcs) {
				return false
			}
		}
		return ok
	}
	for _, v := range parts {
		switch {
		case is(v, asn1.TagSequence):
			if !usages(v, asn1.ClassUniversal, asn1.TagSequence) {
				return false
			}
		case v.Class == asn1.ClassContextSpecific && v.Tag == 0:
			if !usages(v, asn1.ClassContextSpecific, 0) {
				return false
			}
		case is(v, asn1.TagUTF8String) && utf8.Valid(v.Bytes):
			// an alias, proven holds it for the judge with every other string
		default:
			return false
		}
	}
	return true
}

// ffdhSizes are the lengths in bytes of the primes DH parameters use, 1024 to 8192 bits
var ffdhSizes = map[int]bool{128: true, 192: true, 256: true, 384: true, 512: true, 768: true, 1024: true}

// dhParameters tells if der is PKCS#3 DH parameters: a probable prime p of a size DH uses, a small generator, and the private value's length if its there
func dhParameters(der []byte) bool {
	parts := sequence(der)
	if len(parts) < 2 || len(parts) > 3 {
		return false
	}
	var n [3][]byte
	for i, v := range parts {
		var ok bool
		if n[i], ok = unsigned(v); !ok {
			return false
		}
	}
	g := new(big.Int).SetBytes(n[1])
	return ffdhSizes[len(n[0])] && probablePrime(new(big.Int).SetBytes(n[0])) && len(n[1]) <= 4 && g.Cmp(big.NewInt(1)) > 0 && len(n[2]) <= 2
}

// x942Parameters tells if der is X9.42 DH parameters: p, g and q a group dsaGroup proves, then j, (p-1)/q, if its there
// the seed and counter that check how p and q were made are a random BIT STRING, so parameters with them arent proven
func x942Parameters(der []byte) bool {
	parts := sequence(der)
	if len(parts) < 3 || len(parts) > 4 {
		return false
	}
	n := make([][]byte, len(parts))
	for i, v := range parts {
		var ok bool
		if n[i], ok = unsigned(v); !ok {
			return false
		}
	}
	if !dsaGroup(n[0], n[2], n[1], nil) {
		return false
	}
	if len(n) == 4 {
		j := new(big.Int).Div(new(big.Int).Sub(new(big.Int).SetBytes(n[0]), big.NewInt(1)), new(big.Int).SetBytes(n[2]))
		return j.Cmp(new(big.Int).SetBytes(n[3])) == 0
	}
	return true
}

// signedData tells if der is PKCS7 or CMS signed data proven from its structure, as a .p7b bundle or a detached signature is: a small version, known digests,
// the data content type with no content, certificates certificate proves, CRLs revocationList proves, then signers signerInfo proves
// any other content type, enveloped data among them, holds what it carries, so it isnt proven
func signedData(der []byte, p *proof) bool {
	ci := sequence(der)
	if len(ci) != 2 || oidOf(ci[0]) != oidSigned {
		return false
	}
	inner, ok := within(ci[1], asn1.ClassContextSpecific, 0)
	if !ok || len(inner) != 1 {
		return false
	}
	sd, ok := within(inner[0], asn1.ClassUniversal, asn1.TagSequence)
	if !ok || len(sd) < 4 || len(sd) > 6 || !is(sd[0], asn1.TagInteger) || len(sd[0].Bytes) != 1 || sd[0].Bytes[0] > 5 {
		return false
	}
	algs, ok := within(sd[1], asn1.ClassUniversal, asn1.TagSet)
	if !ok {
		return false
	}
	for _, a := range algs {
		if o, params, ok := algorithmID(a); !ok || !digests[o] || !noParams(params) {
			return false
		}
	}
	// the content, the data type alone, since a signed bundle or a detached signature carries none
	if content, ok := within(sd[2], asn1.ClassUniversal, asn1.TagSequence); !ok || len(content) != 1 || oidOf(content[0]) != oidData {
		return false
	}
	last := -1
	// going through the certificates and CRLs, each tag once and in order
	for _, v := range sd[3 : len(sd)-1] {
		in, ok := elements(v.FullBytes, asn1.ClassContextSpecific, v.Tag)
		if !ok || v.Class != asn1.ClassContextSpecific || v.Tag > 1 || v.Tag <= last {
			return false
		}
		for _, x := range in {
			if v.Tag == 0 && !certificate(x.FullBytes, p) || v.Tag == 1 && !revocationList(x.FullBytes, p) {
				return false
			}
		}
		last = v.Tag
	}
	signers, ok := within(sd[len(sd)-1], asn1.ClassUniversal, asn1.TagSet)
	if !ok {
		return false
	}
	for _, s := range signers {
		if !signerInfo(s, p) {
			return false
		}
	}
	return true
}

// signerInfo tells if v is a CMS signer proven from its structure: version 1 or 3, the signer's issuer and serial or key id, a known digest,
// signed attributes that are only the content type, the digest of a length a digest has, and the signing time, then a signature that fits its algorithm,
// and no unsigned attributes, which can carry anything
func signerInfo(v asn1.RawValue, p *proof) bool {
	e, ok := within(v, asn1.ClassUniversal, asn1.TagSequence)
	if !ok || len(e) < 5 || len(e) > 6 || !is(e[0], asn1.TagInteger) || len(e[0].Bytes) != 1 || e[0].Bytes[0] != 1 && e[0].Bytes[0] != 3 {
		return false
	}
	switch sid := e[1]; {
	case is(sid, asn1.TagSequence):
		parts, ok := within(sid, asn1.ClassUniversal, asn1.TagSequence)
		if !ok || len(parts) != 2 || !name(parts[0]) || !is(parts[1], asn1.TagInteger) {
			return false
		}
		holdLong(parts[1], maxSerial, p)
	case sid.Class == asn1.ClassContextSpecific && sid.Tag == 0 && !sid.IsCompound && len(sid.Bytes) > 0 && len(sid.Bytes) <= 64:
	default:
		return false
	}
	if o, params, ok := algorithmID(e[2]); !ok || !digests[o] || !noParams(params) {
		return false
	}
	i := 3
	if len(e) == 6 {
		if !signedAttributes(e[3]) {
			return false
		}
		i++
	}
	alg, params, ok := algorithmID(e[i])
	kind := signatures[alg]
	switch alg {
	case oidRSA:
		kind = sigRSA
	case oidECKey:
		kind = sigECDSA
	}
	sig := e[i+1]
	return ok && kind != 0 && (noParams(params) || alg == oidRSAPSS) && is(sig, asn1.TagOctetString) && !sig.IsCompound && signatureFits(kind, sig.Bytes)
}

// signedAttributes tells if v is a CMS signer's signed attributes, each a content type, a message digest of a digest's length, or a signing time
func signedAttributes(v asn1.RawValue) bool {
	attrs, ok := within(v, asn1.ClassContextSpecific, 0)
	if !ok {
		return false
	}
	for _, a := range attrs {
		parts, ok := within(a, asn1.ClassUniversal, asn1.TagSequence)
		if !ok || len(parts) != 2 {
			return false
		}
		values, ok := within(parts[1], asn1.ClassUniversal, asn1.TagSet)
		if !ok || len(values) != 1 {
			return false
		}
		x := values[0]
		switch oidOf(parts[0]) {
		case "1.2.840.113549.1.9.3":
			ok = oidOf(x) != ""
		case "1.2.840.113549.1.9.4":
			ok = is(x, asn1.TagOctetString) && !x.IsCompound && signedDigestLengths[len(x.Bytes)]
		case "1.2.840.113549.1.9.5":
			ok = timeValue(x)
		default:
			ok = false
		}
		if !ok {
			return false
		}
	}
	return true
}

// signedDigestLengths are the lengths in bytes of the digests signed data names, MD5's to SHA-512's
var signedDigestLengths = map[int]bool{16: true, 20: true, 28: true, 32: true, 48: true, 64: true}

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
// in a certificate's extension, an X9.42 parameter, a field of an SSH key or a PGP packet; proven checks for a key written as text in a field too, PEM or base64
// every offset a sequence could start at is tried, so nothing is skipped by how the value around it is built, each try reads at most maxKeyParts+1 headers, so the scan is linear
func hidesPrivateKey(b []byte) (found bool) {
	// a panic finds one, so the bytes are a secret
	defer failClosed(func() { found = true })
	if proofFault != nil {
		proofFault()
	}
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

// pgpPackets tells if b is whole OpenPGP packets proven public: a v4 public key, then user ids, which are held for the judge, signatures and subkeys,
// or signatures alone, each packet's body parsed as its tag says; a secret key, a trust packet, a user attribute or any other packet isnt proven
func pgpPackets(b []byte, signatureOnly bool, p *proof) bool {
	for first := true; len(b) > 0; first = false {
		// invoking pgpPacket, pgpKey and pgpSignature, theyre defined below
		tag, body, rest, ok := pgpPacket(b)
		switch {
		case !ok, signatureOnly && tag != 2, first && !signatureOnly && tag != 6:
			return false
		case tag == 6 || tag == 14:
			ok = pgpKey(body)
		case tag == 2:
			ok = pgpSignature(body, p)
		case tag == 13:
			ok = utf8.Valid(body)
			p.hold(string(body))
		default:
			ok = false
		}
		if !ok {
			return false
		}
		b = rest
	}
	return true
}

// pgpPacket gives back the tag and body of the OpenPGP packet b starts with, and what follows it, in the old or new format, never a partial length
func pgpPacket(b []byte) (int, []byte, []byte, bool) {
	var tag, head, n int
	switch {
	case len(b) < 2 || b[0]&0x80 == 0:
		return 0, nil, nil, false
	case b[0]&0x40 == 0: // the old format, its length in 1, 2 or 4 bytes
		tag, head = int(b[0]&0x3c)>>2, 1+1<<(b[0]&3)
		if b[0]&3 == 3 || len(b) < head {
			return 0, nil, nil, false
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
		return 0, nil, nil, false
	}
	if n < 0 || n > len(b)-head {
		return 0, nil, nil, false
	}
	return tag, b[head : head+n], b[head+n:], true
}

// pgpMPI gives back the number an OpenPGP MPI holds, and what follows it, its bit count exact, false when b doesnt start with one
func pgpMPI(b []byte) ([]byte, []byte, bool) {
	if len(b) < 2 {
		return nil, nil, false
	}
	nbits := int(binary.BigEndian.Uint16(b))
	n := (nbits + 7) / 8
	if n == 0 || len(b) < 2+n || bits.Len8(b[2]) != nbits-8*(n-1) {
		return nil, nil, false
	}
	return b[2 : 2+n], b[2+n:], true
}

// pgpMPIs gives back the count MPIs b is, false when b isnt exactly them
func pgpMPIs(b []byte, count int) ([][]byte, bool) {
	out := make([][]byte, count)
	for i := range out {
		var ok bool
		if out[i], b, ok = pgpMPI(b); !ok {
			return nil, false
		}
	}
	return out, len(b) == 0
}

// pgpCurve gives back the curve OpenPGP names by its object identifier's bytes, a length then the bytes, dotted, and what follows it
func pgpCurve(b []byte) (string, []byte, bool) {
	if len(b) < 2 || b[0] == 0 || b[0] == 0xff || len(b) < 1+int(b[0]) {
		return "", nil, false
	}
	n := int(b[0])
	o := oidOf(asn1.RawValue{Class: asn1.ClassUniversal, Tag: asn1.TagOID, FullBytes: append([]byte{asn1.TagOID, byte(n)}, b[1:1+n]...)})
	return o, b[1+n:], o != ""
}

// pgpPoint tells if point is a public point on an OpenPGP curve: Curve25519 and Ed25519 as 0x40 then 32 bytes, any other curve as ecPoint proves
func pgpPoint(curve string, point []byte) bool {
	if curve == oidPGP25519 || curve == oidPGPEd {
		return len(point) == 33 && point[0] == 0x40
	}
	return ecPoint(point, curve)
}

// pgpKey tells if body is a v4 OpenPGP public key or subkey proven from its structure: its time, a known algorithm, and that algorithm's numbers filling it exactly
func pgpKey(body []byte) bool {
	if len(body) < 7 || body[0] != 4 {
		return false
	}
	f := body[6:]
	if !noText(f) {
		return false
	}
	switch body[5] {
	case 1, 2, 3: // RSA
		n, ok := pgpMPIs(f, 2)
		return ok && rsaNumbers(n[0], n[1])
	case 17: // DSA
		n, ok := pgpMPIs(f, 4)
		return ok && dsaGroup(n[0], n[1], n[2], n[3])
	case 16, 20: // ElGamal
		n, ok := pgpMPIs(f, 3)
		if !ok || !ffdhSizes[len(n[0])] {
			return false
		}
		P, unit := new(big.Int).SetBytes(n[0]), big.NewInt(1)
		g, y := new(big.Int).SetBytes(n[1]), new(big.Int).SetBytes(n[2])
		return probablePrime(P) && g.Cmp(unit) > 0 && g.Cmp(P) < 0 && y.Cmp(unit) > 0 && y.Cmp(P) < 0
	case 18: // ECDH, its curve, the point, then the KDF's hash and cipher
		curve, rest, ok := pgpCurve(f)
		if !ok {
			return false
		}
		point, rest, ok := pgpMPI(rest)
		return ok && pgpPoint(curve, point) && len(rest) == 4 && rest[0] == 3 && rest[1] == 1 && rest[2] >= 8 && rest[2] <= 10 && rest[3] >= 7 && rest[3] <= 9
	case 19, 22: // ECDSA and EdDSA, the curve then the point
		curve, rest, ok := pgpCurve(f)
		if !ok || body[5] == 22 && curve != oidPGPEd || body[5] == 19 && (curve == oidPGPEd || curve == oidPGP25519) {
			return false
		}
		point, ok := pgpMPIs(rest, 1)
		return ok && pgpPoint(curve, point[0])
	case 25, 27: // X25519 and Ed25519, the key as it is
		return len(f) == 32
	case 26:
		return len(f) == 56
	case 28:
		return len(f) == 57
	}
	return false
}

// pgpSignature tells if body is a v4 OpenPGP signature proven from its structure: a known type and hash, subpackets pgpSubpacket proves,
// then the signature, numbers of the lengths its algorithm makes filling it exactly
func pgpSignature(body []byte, p *proof) bool {
	if len(body) < 6 || body[0] != 4 || !pgpSigTypes[body[1]] || !pgpHashes[body[3]] {
		return false
	}
	f := body[4:]
	// going through the hashed then the unhashed subpackets, each with its length before it
	for range 2 {
		if len(f) < 2 {
			return false
		}
		n := int(binary.BigEndian.Uint16(f))
		if len(f) < 2+n || !pgpSubpackets(f[2:2+n], body[3], p) {
			return false
		}
		f = f[2+n:]
	}
	if len(f) < 2 {
		return false
	}
	// the hash's first two bytes, then the signature
	if f = f[2:]; !noText(f) {
		return false
	}
	switch body[2] {
	case 1, 3:
		s, ok := pgpMPIs(f, 1)
		return ok && len(s[0]) >= 120 && len(s[0]) <= 1024
	case 17, 19, 22:
		rs, ok := pgpMPIs(f, 2)
		return ok && len(rs[0]) <= 66 && len(rs[1]) <= 66
	case 27:
		return len(f) == 64
	case 28:
		return len(f) == 114
	}
	return false
}

// pgpSigTypes are the OpenPGP signature types, binary and text documents, certifications, bindings, revocations, keys, timestamps and third-party confirmations
var pgpSigTypes = map[byte]bool{0x00: true, 0x01: true, 0x02: true, 0x10: true, 0x11: true, 0x12: true, 0x13: true, 0x18: true, 0x19: true, 0x1f: true,
	0x20: true, 0x28: true, 0x30: true, 0x40: true, 0x50: true}

// pgpHashes are the OpenPGP hash algorithms, MD5, SHA-1, RIPEMD-160, SHA-2 and SHA-3
var pgpHashes = map[byte]bool{1: true, 2: true, 3: true, 8: true, 9: true, 10: true, 11: true, 12: true, 14: true}

// pgpSubpackets tells if b is OpenPGP signature subpackets, each with its length before it, and each proven by pgpSubpacket for a signature of the hash
func pgpSubpackets(b []byte, hash byte, p *proof) bool {
	for len(b) > 0 {
		var n int
		switch c := b[0]; {
		case c < 192:
			n, b = int(c), b[1:]
		case c < 255:
			if len(b) < 2 {
				return false
			}
			n, b = (int(c)-192)<<8+int(b[1])+192, b[2:]
		default:
			if len(b) < 5 {
				return false
			}
			n, b = int(binary.BigEndian.Uint32(b[1:5])), b[5:]
		}
		if n < 1 || n > len(b) || !pgpSubpacket(b[0]&0x7f, b[1:n], hash, p) {
			return false
		}
		b = b[n:]
	}
	return true
}

// pgpSubpacket tells if v is a subpacket of a known type, of the length that type has: times, flags, preferences, issuers and fingerprints,
// an embedded signature pgpSignature proves, or text, a keyserver, a policy URL, a signer's user id or a revocation's reason, which is held for the judge
// a subpacket of fixed form, a key id, a fingerprint or a list of preferences, holds no readable run longer than a key's bytes may, so a fingerprint that is text isnt proven
// notation data, which can carry anything, isnt proven, but for the salt saltNotation proves
func pgpSubpacket(typ byte, v []byte, hash byte, p *proof) bool {
	switch typ {
	case 20, 24, 26, 28, 29, 32:
	default:
		if !noText(v) {
			return false
		}
	}
	switch typ {
	case 2, 3, 9:
		return len(v) == 4
	case 4, 7, 25:
		return len(v) == 1
	case 5:
		return len(v) == 2
	case 11, 21, 22, 34:
		return len(v) <= 16
	case 23, 27, 30:
		return len(v) <= 8
	case 39:
		return len(v) <= 32 && len(v)%2 == 0
	case 12:
		return len(v) == 22
	case 16:
		return len(v) == 8
	case 33, 35:
		return len(v) == 21 && v[0] == 4 || len(v) == 33 && v[0] == 6
	case 20:
		return saltNotation(v, hash)
	case 32:
		return pgpSignature(v, p)
	case 24, 26, 28:
		p.hold(string(v))
		return utf8.Valid(v)
	case 29:
		if len(v) == 0 {
			return false
		}
		p.hold(string(v[1:]))
		return utf8.Valid(v[1:])
	}
	return false
}

// pgpSaltNotation names the notation OpenPGP.js, and so Proton and GopenPGP, add to every v4 signature by default, its value random bytes that salt the hash
// its name is built from two parts so it doesnt read as an address
const pgpSaltNotation = "salt" + "@notations.openpgpjs.org"

// pgpSaltLengths are the bytes of salt RFC 9580 gives each OpenPGP hash, by its id, SHA-256, SHA-384, SHA-512, SHA-224, SHA3-256 and SHA3-512, the length the salt notation's value has
var pgpSaltLengths = map[byte]int{8: 16, 9: 24, 10: 32, 11: 16, 12: 16, 14: 32}

// saltNotation tells if v, a notation subpacket's body, is the salt notation exactly: no flags, so not human readable, the name, and a value of the length the signature's hash takes,
// with no readable run longer than random bytes may hold
func saltNotation(v []byte, hash byte) bool {
	if len(v) < 8 || binary.BigEndian.Uint32(v) != 0 {
		return false
	}
	n, m := int(binary.BigEndian.Uint16(v[4:])), int(binary.BigEndian.Uint16(v[6:]))
	if len(v) != 8+n+m || string(v[8:8+n]) != pgpSaltNotation {
		return false
	}
	return m == pgpSaltLengths[hash] && noText(v[8+n:])
}

// sshCurves are the curves an SSH ECDSA key names, and their object identifiers
var sshCurves = map[string]string{"nistp256": oidP256, "nistp384": oidP384, "nistp521": oidP521}

// sshKeyHeld tells if b is an SSH public key proven from its structure, as bare base64 of one is, with no type written before it:
// a known type, then its fields, RSA's numbers of lengths an RSA key has, a DSA key in its group, an Ed25519 key of 32 bytes, an ECDSA point on the curve its type names,
// and a security key's application, ssh: and any name, which is given back for the judge, as text its grammar doesnt bound; an OpenSSH private key, or a key of any other type or length, isnt proven
func sshKeyHeld(b []byte) (string, bool) {
	if proofFault != nil {
		proofFault()
	}
	ok := sshKeyFields(b)
	f := sshStrings(b)
	if !ok || !strings.HasPrefix(string(f[0]), "sk-") {
		return "", ok
	}
	return strings.TrimPrefix(string(f[len(f)-1]), "ssh:"), true
}

// sshKeyFields is sshKeyHeld without the application given back
func sshKeyFields(b []byte) bool {
	f := sshStrings(b)
	if len(f) == 0 || holdsPrivate(b) {
		return false
	}
	// the fields after the type, its numbers, point or key, hold no text, a curve's name and a security key's application are checked by name
	for _, x := range f[1:] {
		if len(x) > 16 && !noText(x) {
			return false
		}
	}
	typ := string(f[0])
	switch typ {
	case "ssh-rsa":
		return len(f) == 3 && rsaNumbers(sshMPInt(f[2]), sshMPInt(f[1]))
	case "ssh-dss":
		return len(f) == 5 && dsaGroup(sshMPInt(f[1]), sshMPInt(f[2]), sshMPInt(f[3]), sshMPInt(f[4]))
	case "ssh-ed25519":
		return len(f) == 2 && len(f[1]) == 32
	case "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521":
		return len(f) == 3 && "ecdsa-sha2-"+string(f[1]) == typ && ecPoint(f[2], sshCurves[string(f[1])])
	case "sk-ssh-ed25519" + openSSH:
		return len(f) == 3 && len(f[1]) == 32 && skApplication(f[2])
	case "sk-ecdsa-sha2-nistp256" + openSSH:
		return len(f) == 4 && string(f[1]) == "nistp256" && ecPoint(f[2], oidP256) && skApplication(f[3])
	}
	return false
}

// skApplication tells if b is a security key's application, ssh: and a short name
func skApplication(b []byte) bool {
	if !bytes.HasPrefix(b, []byte("ssh:")) || len(b) > 64 {
		return false
	}
	for _, c := range b {
		if c < 0x21 || c >= 0x7f {
			return false
		}
	}
	return true
}

// sshMPInt gives back the magnitude of a non-negative SSH mpint, its leading zero taken off, nil when b isnt one
func sshMPInt(b []byte) []byte {
	if len(b) == 0 || b[0]&0x80 != 0 || b[0] == 0 && (len(b) == 1 || b[1]&0x80 == 0) {
		return nil
	}
	if b[0] == 0 {
		return b[1:]
	}
	return b
}

// sshSignature tells if b is an SSH signature proven from its structure, as ssh-keygen -Y sign writes: SSHSIG, version 1, a public key sshKeyHeld proves, its application held,
// a short namespace, which is held for the judge, nothing reserved, sha256 or sha512, and a signature of the algorithm and length the key makes
func sshSignature(b []byte, p *proof) bool {
	rest, ok := bytes.CutPrefix(b, []byte("SSHSIG"))
	if !ok || len(rest) < 4 || binary.BigEndian.Uint32(rest) != 1 {
		return false
	}
	f := sshStrings(rest[4:])
	if len(f) != 5 {
		return false
	}
	app, ok := sshKeyHeld(f[0])
	if !ok || len(f[1]) == 0 || len(f[1]) > 64 || !utf8.Valid(f[1]) || len(f[2]) != 0 || string(f[3]) != "sha256" && string(f[3]) != "sha512" {
		return false
	}
	p.hold(string(f[1]))
	p.hold(app)
	sig := sshStrings(f[4])
	if len(sig) != 2 {
		return false
	}
	// the key sshKeyHeld proved, so its type and the fields that type has are there
	key, alg, s := sshStrings(f[0]), string(sig[0]), sig[1]
	if !noText(s) {
		return false
	}
	switch typ := string(key[0]); typ {
	case "ssh-ed25519":
		return alg == typ && len(s) == 64
	case "ssh-rsa":
		return (alg == "rsa-sha2-256" || alg == "rsa-sha2-512" || alg == typ) && len(s) == len(sshMPInt(key[2]))
	case "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521":
		rs := sshStrings(s)
		n := curveSizes[sshCurves[string(key[1])]]
		return alg == typ && len(rs) == 2 && len(sshMPInt(rs[0])) > 0 && len(sshMPInt(rs[0])) <= n && len(sshMPInt(rs[1])) > 0 && len(sshMPInt(rs[1])) <= n
	}
	return false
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

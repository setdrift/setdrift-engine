// the decode passes, a credential hidden by an encoding is judged once decoded, base64, base32, hex, gzip, URL encoding and JSON text
// each pass goes one level deep, the text it gives is matched by pattern and by assignment, never decoded again

package redact

import (
	"bytes"
	"compress/gzip"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net/url"
	"setdrift.io/setdrift-engine/internal/workcount"
	"slices"
	"strings"
	"unicode"
)

const (
	// minDecoded is the shortest encoded value thats decoded, shorter ones hold too little to be worth it
	minDecoded = 12
	// maxGunzip is the most a gzipped value is inflated to, so a small value cant be made to fill the memory
	maxGunzip = 1 << 20
	// maxJSON is the longest JSON text thats parsed, a longer one is still matched by pattern and line by line
	maxJSON = 4 << 20
)

var (
	// base32Shape matches a value in the base32 alphabet, upper-case letters and 2 to 7, with its padding
	base32Shape = workcount.MustCompile(`^[A-Z2-7]+=*$`)
	// hexShape matches a value of hex digits, an even number of them
	hexShape = workcount.MustCompile(`^(?:[0-9a-fA-F]{2})+$`)
	// percentEscape matches a URL-encoded byte, like %3D
	percentEscape = workcount.MustCompile(`%[0-9A-Fa-f]{2}`)
)

// notWhole gives back the text decodedText gives back for a gzipped value it couldnt inflate in full, why being tooLarge past maxGunzip, its defined in preview.go
// decodedWhyIn judges it as a value that couldnt be checked, as what wasnt inflated could hold anything, so only the first part of a value is never passed on
func notWhole(why string) string { return "\x00" + why + "\x00" }

// decodedText takes a value and gives back the text its base64, base32 or hex of, gzipped or not, and how it was encoded
// it gives back false when its none of those, or doesnt decode to readable text, and notWhole's text when its gzipped and couldnt be inflated in full
func decodedText(s string) (text, how string, ok bool) {
	return decodedTextWith(s, func(_, _ string, b []byte) ([]byte, string, bool) { return gunzip(b) })
}

// decodedTextWith is decodedText inflating with unzip, which takes the encoding's name, the word and its bytes and gives back what gunzip does, so a Reading inflates each word once
func decodedTextWith(s string, unzip func(how, word string, b []byte) ([]byte, string, bool)) (text, how string, ok bool) {
	// checking if its too short to be worth decoding, or not a single word of the characters encodings use
	// invoking encodedShape, the cheap check first, its defined below
	if len(s) < minDecoded || !encodedShape(s) {
		return "", "", false
	}
	// trying each encoding in turn, the first that decodes to text wins
	for _, d := range decoders {
		b, ok := d.decode(s)
		// checking if it didnt decode
		if !ok {
			continue
		}
		how := d.name
		// checking if its gzipped, if so its inflated first, invoking unzip, gunzip below for decodedText
		if g, short, ok := unzip(how, s, b); ok {
			// checking if it inflated in full, if not its notWhole's text, never its first part
			if short != "" {
				return notWhole(short), "gzipped " + how, true
			}
			b, how = g, "gzipped "+how
		}
		// checking if it decoded to readable text, invoking printable, its defined in patterns.go
		if len(b) >= 8 && printable(string(b)) {
			return string(b), how, true
		}
	}
	return "", "", false
}

// encodedShape tells in one pass over the bytes if s could be hex, base32, base64 or base64url: their alphabets then any padding,
// a value with a dot, a colon, a tilde, any other byte, or an equals sign before its end decodes in none of them, so its never decoded
func encodedShape(s string) bool {
	end := len(strings.TrimRight(s, "="))
	if end == 0 {
		return false
	}
	for i := 0; i < end; i++ {
		if c := s[i]; !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '+' || c == '/' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// decoder is one encoding decodedText tries, its name for the finding and how to undo it
type decoder struct {
	name   string
	decode func(string) ([]byte, bool)
}

// decoders are the encodings decodedText tries, in order
// hex comes before base64 since every hex value also reads as base64, base32 comes before base64 for the same reason
var decoders = []decoder{
	{"hex", func(s string) ([]byte, bool) {
		// checking if its hex at all
		if !hexShape.MatchString(s) {
			return nil, false
		}
		b, err := hex.DecodeString(s)
		return b, err == nil
	}},
	{"base32", func(s string) ([]byte, bool) {
		// checking if its in the base32 alphabet at all
		if !base32Shape.MatchString(s) {
			return nil, false
		}
		b, err := base32.StdEncoding.DecodeString(s)
		// checking if it didnt decode, if so trying it without padding
		if err != nil {
			b, err = base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.TrimRight(s, "="))
		}
		return b, err == nil
	}},
	{"base64", func(s string) ([]byte, bool) {
		trimmed := strings.TrimRight(s, "=")
		// trying the standard and the URL alphabets, without padding so either form decodes
		for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
			// checking if it decodes in this alphabet
			if b, err := enc.DecodeString(trimmed); err == nil {
				return b, true
			}
		}
		return nil, false
	}},
}

// gunzip takes bytes and, when they start like gzip, gives them back inflated, up to maxGunzip, and why not all of it was, empty when it was
// short is tooLarge when the stream runs past maxGunzip, then what came out is only its first part and mustnt be judged as the value
// a stream that ends early or holds a bad code gives back what came out before it did, as the gatekeeper reads it, nothing past that point can be read
// what it inflates is bounded for each object by judgeInflates in preview.go, which replaced every word that would gunzip past what one object may
func gunzip(b []byte) (out []byte, short string, ok bool) {
	// checking if they start with the gzip magic number
	if len(b) < 2 || b[0] != 0x1f || b[1] != 0x8b {
		return nil, "", false
	}
	r, err := gzip.NewReader(bytes.NewReader(b))
	// checking if the rest of its header is gzip's, if not its other bytes that start the same
	if err != nil {
		return nil, "", false
	}
	// reading one byte past the limit, so a stream that runs past it is told from one that ends at it
	out, err = io.ReadAll(io.LimitReader(r, maxGunzip+1))
	if len(out) > maxGunzip {
		return out, tooLarge, true
	}
	return out, "", true
}

// encodedWords takes a value and gives back its runs that could be base64, base64url, base32 or hex, at least 16 characters with up to 6 = after, every one of them
// each is decoded once, so the work grows with the value, and what it gunzips is bounded by judgeInflates in preview.go
// its a loop over the bytes rather than a regular expression, a large ConfigMap is mostly such runs
func encodedWords(s string) []string {
	workcount.Add(len(s))
	var out []string
	start := -1
	// going through each byte and one past the end, ending a run at any byte thats not in the alphabets
	for i := 0; i <= len(s); i++ {
		// checking if this byte is in a run
		if i < len(s) && encodedByte(s[i]) {
			// checking if its the first byte of a run
			if start < 0 {
				start = i
			}
			continue
		}
		// checking if a long enough run just ended, if so its kept with the padding after it
		if start >= 0 && i-start >= 16 {
			end := i
			// taking up to 6 = after the run
			for end < len(s) && end-i < 6 && s[end] == '=' {
				end++
			}
			out = append(out, s[start:end])
		}
		start = -1
	}
	return out
}

// encodedByte tells if c is in the base64, base64url, base32 or hex alphabets
func encodedByte(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '+' || c == '/' || c == '_' || c == '-'
}

// decodedWhyIn takes text decoded from a value and how it was encoded, and tells why the value is a secret, or empty when it isnt one
// it judges by one set of patterns, or both when ps is nil
func decodedWhyIn(ps *patternSet, text, how string) string {
	// checking if it couldnt be inflated in full, if so its a secret, what wasnt inflated could hold one
	if why, ok := strings.CutPrefix(text, "\x00"); ok && strings.HasSuffix(why, "\x00") {
		return strings.TrimSuffix(why, "\x00") + " in " + how
	}
	// invoking matchValueIn and assignedSecret to judge the text, theyre defined in patterns.go and assign.go
	if why := matchValueIn(ps, text); why != "" {
		return why + " in " + how
	}
	if assignedSecret(text) {
		return "a secret-like setting in " + how
	}
	// invoking credentialPair to check for user:password on its own, the text of basic auth without its header, its defined below
	if credentialPair(text) {
		return "a user and password in " + how
	}
	return ""
}

// pairShape matches a user and password and nothing else, like shop:Hunter2Hunter2, its second group is the password
var pairShape = workcount.MustCompile(`^([A-Za-z0-9._@+-]{1,64}):([^\s:]{8,128})$`)

// hashNames are the names of hash algorithms, sha256:<hex> is a digest, not a user and a password
var hashNames = map[string]bool{"md5": true, "sha1": true, "sha224": true, "sha256": true, "sha384": true, "sha512": true, "blake2b": true, "blake3": true}

// credentialPair takes decoded text and tells if its a user and a password, as basic auth encodes them
// the password must look random, upper and lower case and a digit, so an image and tag like nginx:1.25.3-alpine, a region, a namespace and name or a host and port isnt one
// a password of letters only, of digits only or with a colon in it is missed, theyre too like the values above to tell apart
func credentialPair(text string) bool {
	m := pairShape.FindStringSubmatch(strings.TrimRight(text, "\r\n"))
	// checking if its the shape and the user isnt a hash algorithm
	if m == nil || hashNames[strings.ToLower(m[1])] {
		return false
	}
	pass := m[2]
	// checking if the password is hex, if so its an ID or a digest
	if strings.Trim(pass, "0123456789abcdefABCDEF") == "" {
		return false
	}
	// invoking hasUpper, mixedCase and plausibleAssigned to check the password looks random and isnt a reference or stand-in, theyre defined below, in entropy.go and in patterns.go
	return hasUpper(pass) && strings.IndexFunc(pass, unicode.IsLower) >= 0 && strings.ContainsAny(pass, "0123456789") && plausibleAssigned(pass)
}

// hasUpper tells if s has an upper-case letter
func hasUpper(s string) bool { return strings.IndexFunc(s, unicode.IsUpper) >= 0 }

// decodePassesIn takes a value with no name to go on and tells why its a secret once decoded, or empty when it isnt one
// it decodes each encoded word in a longer value, a URL-encoded value, and JSON text one level deep
// it judges by one set of patterns, or both when ps is nil
func decodePassesIn(ps *patternSet, s string) string {
	// invoking decodeWordPassesIn for the passes before the JSON one, its defined below
	if why := decodeWordPassesIn(ps, s); why != "" {
		return why
	}
	// invoking jsonWhy to judge JSON text by its keys, its defined below
	return jsonWhy(s)
}

// decodeWordPassesIn is decodePassesIn without its JSON pass, for a value the config file judge reads as JSON, with its names at every depth (judgeJSON in payload.go)
func decodeWordPassesIn(ps *patternSet, s string) string {
	workcount.Add(len(s))
	// going through the words that could be encoded, when the value is more than that one word, invoking encodedWords, its defined below
	for _, w := range encodedWords(s) {
		// checking if its the whole value, decodedText saw that already
		if w == s {
			continue
		}
		// invoking decodedText and decodedWhyIn to judge the decoded word, theyre defined above
		if text, how, ok := decodedText(w); ok {
			if why := decodedWhyIn(ps, text, how); why != "" {
				return why
			}
		}
	}
	// checking if the value is URL-encoded, if so its judged decoded
	if percentEscape.MatchString(s) {
		// checking if it decodes and changes when decoded
		if text, err := url.QueryUnescape(s); err == nil && text != s {
			if why := decodedWhyIn(ps, text, "URL encoding"); why != "" {
				return why
			}
		}
	}
	return ""
}

// jsonWhy takes a value and, when its JSON text, tells why its a secret by the names in it, like {"dbPass":"x"}, or empty when it isnt one
// values in it are already matched by pattern as text, so only the names are checked, one level deep
func jsonWhy(s string) string {
	t := strings.TrimSpace(s)
	// checking if it could be a JSON object or list
	if len(t) < 2 || len(t) > maxJSON || (t[0] != '{' && t[0] != '[') {
		return ""
	}
	// checking if it holds a word a secret-like name has, if not no name in it is secret-like and its not parsed
	lower := strings.ToLower(t)
	if !slices.ContainsFunc(nameWords, func(w string) bool { return strings.Contains(lower, w) }) {
		return ""
	}
	var v any
	// checking if it parses as JSON
	if json.Unmarshal([]byte(t), &v) != nil {
		return ""
	}
	// invoking jsonNamed to look for a secret-like name with a value, its defined below
	// the name is shown only when its a plain name that doesnt look like a secret, as any other could be one, invoking secretLabel, its defined in label.go
	if name := jsonNamed(v); name != "" {
		// invoking jsonKeyWhy, its defined below
		return jsonKeyWhy(name)
	}
	return ""
}

// jsonKeyWhy is why a value under a secret-like key in JSON text is a secret, the name shown only when its a plain name that doesnt look like a secret, as any other could be one, invoking secretLabel, its defined in label.go
func jsonKeyWhy(name string) string {
	if !plainJSONName.MatchString(name) || secretLabel(name) {
		return "a secret-like key in JSON text"
	}
	return "secret-like key " + name + " in JSON text"
}

// plainJSONName matches a key in JSON text thats safe to show, letters, digits and a few separators, short enough to be a name
var plainJSONName = workcount.MustCompile(`^[A-Za-z_][A-Za-z0-9_.\-]{0,63}$`)

// nameWords are the words, in lower case, one of which every name secretName takes for secret-like holds, from the lists in names.go
// a test in keywords_test.go checks each list word holds one
var nameWords = []string{"pass", "pwd", "pw", "secret", "token", "key", "auth", "credential", "dsn", "sas", "cookie", "salt", "siphash"}

// jsonNamed takes decoded JSON and gives back the first secret-like name holding a plausible value, a key or a name/value pair's name, or empty
func jsonNamed(v any) string {
	// checking what kind of value it is, maps are searched by key and walked, lists are walked
	switch n := v.(type) {
	case map[string]any:
		// checking if its a name/value pair, like an env var written as JSON, invoking namedSecret, its defined in names.go
		if name, ok := n["name"].(string); ok {
			if val, ok := n["value"].(string); ok && namedSecret(name, val) {
				return name
			}
		}
		// going through the keys in sorted order, a string under a secret-like key is a secret, anything else is walked
		for _, k := range slices.Sorted(maps.Keys(n)) {
			e := n[k]
			// checking if its a string under a secret-like key
			if s, ok := e.(string); ok {
				if namedSecret(k, s) {
					return k
				}
				continue
			}
			if name := jsonNamed(e); name != "" {
				return name
			}
		}
	case []any:
		// walking each item
		for _, e := range n {
			if name := jsonNamed(e); name != "" {
				return name
			}
		}
	}
	return ""
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

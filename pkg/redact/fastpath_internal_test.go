// checks the fast paths the redactor takes before its slow checks never skip what the slow checks find:
// mayBeRandom before randomLookingIn's checks, encodedShape before the decoders, and the payloadBytes table against the test it replaced

package redact

import (
	"encoding/base64"
	"encoding/hex"
	"math/rand/v2"
	"strings"
	"testing"
)

// slowRandomLookingIn is randomLookingIn without mayBeRandom first, its checks as entropy.go writes them
func slowRandomLookingIn(ps *patternSet, v string) bool {
	if len(v) < minRandomLength || !tokenShape.MatchString(v) || hexOnly.MatchString(v) || integrity.MatchString(v) || uuid.MatchString(v) || detachedJWS.MatchString(v) ||
		strings.HasPrefix(v, "arn:") || strings.Contains(v, "://") || v == Placeholder {
		return false
	}
	if multiaddr.MatchString(v) || (hostPath.MatchString(v) && placeParts(strings.Split(v, "/")[1:])) {
		return false
	}
	if text, _, ok := decodedText(v); ok && readsAsText(text) || utf16Text(v) {
		return false
	}
	switch public, broken := publicBase64(v); {
	case broken:
		return true
	case public:
		return false
	}
	if m := flagValue.FindStringSubmatch(v); m != nil {
		switch public, broken := publicBase64(m[2]); {
		case broken:
			return true
		case public:
			return false
		}
		if text, how, ok := decodedText(m[2]); ok && decodedWhyIn(ps, text, how) == "" &&
			(strings.Contains(text, "-----BEGIN ") || strings.Count(strings.TrimSpace(text), "\n") >= 2 || cutPublic(text) != text) {
			return false
		}
	}
	seps := separators
	if strings.HasPrefix(v, "/") {
		seps = pathSeparators
	}
	if random(longestSegment(v, seps)) {
		return true
	}
	seg := longestSegment(v, dottedSeparators)
	return !strings.HasPrefix(v, "/") && mixedCase(seg) && random(seg) || drawnAtRandom(seg)
}

// tokenDecodes tells if a decoder reads s with the tokenShape gate encodedShape replaced
func tokenDecodes(s string) bool {
	if len(s) < minDecoded || !tokenShape.MatchString(s) {
		return false
	}
	for _, d := range decoders {
		if _, ok := d.decode(s); ok {
			return true
		}
	}
	return false
}

// rawDecodes tells if w is hex or unpadded base64, the raw decode decodedWord tried with no gate
func rawDecodes(w string) bool {
	if hexShape.MatchString(w) {
		if _, err := hex.DecodeString(w); err == nil {
			return true
		}
	}
	bare := strings.TrimRight(w, "=")
	if bare == "" {
		return false
	}
	for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		if _, err := enc.DecodeString(bare); err == nil {
			return true
		}
	}
	return false
}

// payloadWord tells if v is a word judgeWords hands decodedWord, payload bytes alone
func payloadWord(v string) bool {
	for i := 0; i < len(v); i++ {
		if !payloadByte(v[i]) {
			return false
		}
	}
	return v != ""
}

// FuzzFastPaths checks that mayBeRandom and encodedShape never skip a value the slow path reads
func FuzzFastPaths(f *testing.F) {
	r := rand.New(rand.NewPCG(7, 8))
	tok := randomToken(r, 32)
	for _, s := range []string{tok, "a.b.c." + tok[:24], "--token=" + tok[:28], "x:" + tok[:22] + "~y", "shop-api-6d4cf56db6-abcde", "/subscriptions/0000/resourceGroups/" + tok[:18],
		base64.StdEncoding.EncodeToString([]byte("hello world hello world")), "AbC=dEf=" + tok[:21], tok[:16] + "-" + tok[16:], tok[:16] + "_" + tok[16:], "=" + tok[:21],
		tok[:21] + "==", hex.EncodeToString([]byte("Hello World Hello")), "MFRGGZDFMZTWQ2LKNNWG23TPOBYXE===", "MFRGG ZDFMZTWQ2LKNNWG23TPOBYXE", tok[:21] + "\u00e9"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		slow := slowRandomLookingIn(nil, v)
		if !mayBeRandom(v, true) && slow {
			t.Fatalf("mayBeRandom skips a random-looking value of %d bytes", len(v))
		}
		if randomLookingIn(nil, v) != slow {
			t.Fatal("randomLookingIn differs from its checks without mayBeRandom")
		}
		if !encodedShape(v) && strings.TrimRight(v, "=") != "" {
			if tokenDecodes(v) {
				t.Fatalf("encodedShape skips a value of %d bytes a decoder reads", len(v))
			}
			if rawDecodes(v) && payloadWord(v) {
				t.Fatalf("encodedShape skips a word of %d bytes decodedWord read raw", len(v))
			}
		}
	})
}

// check that the payloadBytes table holds the bytes payloadByte tested for before: letters, digits and _+/=.~:-
func TestPayloadByteTable(t *testing.T) {
	for c := range 256 {
		want := c < 0x80 && ('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("_+/=.~:-", byte(c)) >= 0)
		if payloadByte(byte(c)) != want {
			t.Errorf("byte %#x: payloadByte says %v", c, !want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

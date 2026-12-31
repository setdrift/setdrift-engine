// checks that a random token is redacted whichever characters it happens to hold, a digit, a case or a symbol it lacks by chance, across the alphabets and lengths secrets are made in,
// and that words run together, names, ids and digests are kept

package redact

import (
	"encoding/base32"
	"encoding/base64"
	"math/rand/v2"
	"testing"
)

// drawnShapes are the alphabets random secrets are made in and the shortest length each is judged from, a secret of 128 bits or more, base62 of 22, base64 of 16 bytes, base32 of 16 bytes and base36 of 32
// a shorter one, and hex, which digests and commits are too, are judged by their name instead
var drawnShapes = []struct {
	name    string
	lengths []int
	make    func(r *rand.Rand, n int) string
}{
	{"base62", []int{22, 24, 32, 40}, alphabetDraw("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789")},
	{"lower-case letters and digits", []int{32, 40}, alphabetDraw("abcdefghijklmnopqrstuvwxyz0123456789")},
	{"capitals and digits", []int{32, 40}, alphabetDraw("ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789")},
	{"base64 of bytes", []int{16, 24, 32, 48}, bytesDraw(base64.StdEncoding.EncodeToString)},
	{"base64url of bytes", []int{16, 24, 32, 48}, bytesDraw(base64.RawURLEncoding.EncodeToString)},
	{"base32 of bytes", []int{16, 20, 32}, bytesDraw(base32.StdEncoding.EncodeToString)},
	{"base32 of bytes, unpadded", []int{16, 20, 32}, bytesDraw(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString)},
}

// alphabetDraw gives a maker of n characters drawn from the alphabet
func alphabetDraw(alphabet string) func(r *rand.Rand, n int) string {
	return func(r *rand.Rand, n int) string {
		b := make([]byte, n)
		// drawing each character
		for i := range b {
			b[i] = alphabet[r.IntN(len(alphabet))]
		}
		return string(b)
	}
}

// bytesDraw gives a maker of n random bytes in an encoding
func bytesDraw(encode func([]byte) string) func(r *rand.Rand, n int) string {
	return func(r *rand.Rand, n int) string {
		b := make([]byte, n)
		// drawing each byte
		for i := range b {
			b[i] = byte(r.IntN(256))
		}
		return encode(b)
	}
}

// check that every draw of every shape and length is judged a secret, 2,000 seeded draws a cell, the same each run
// main kept about 1 in 250 base64 tokens of 44, 1 in 40 base62 tokens of 22 and every base32 and one-case token, for a digit, a case or the entropy they lacked by chance
func TestDrawnTokensRedacted(t *testing.T) {
	const draws = 2000
	for _, s := range drawnShapes {
		for _, n := range s.lengths {
			r := rand.New(rand.NewPCG(uint64(n), 31))
			missed := 0
			// drawing each token and judging it as a value with no name to go on
			for range draws {
				if judge(s.make(r, n)) == "" {
					missed++
				}
			}
			if missed > 0 {
				t.Errorf("%s of %d: %d of %d draws kept", s.name, n, missed, draws)
			}
		}
	}
}

// check that a random token in a CA's certificate or CRL file name is judged, though it holds CA, Root or Cert by chance, as about 1 in 100 tokens of 40 does
// a file named for a CA, like AcmeRootCertAuth2026G2 or AcmeCodSigPCA2026_2026-01-08, is still public
func TestDrawnCAFileJudged(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 8))
	draw := alphabetDraw("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789")
	for _, word := range []string{"CA", "Root", "Cert"} {
		// putting the word at each place in a token
		for at := 0; at+len(word) <= 40; at += 2 {
			tok := draw(r, 40)
			tok = tok[:at] + word + tok[at+len(word):]
			for _, ext := range []string{".crt", ".crl"} {
				if heldWhy("https://pki.acme.example.com/"+tok+ext) == "" {
					t.Errorf("a token holding %s at %d in a %s locator is kept", word, at, ext)
				}
			}
		}
	}
	for _, name := range []string{"AcmeRootCertAuth2026G2", "AcmeCodSigPCA2026_2026-01-08", "DigiCertGlobalRootG2", "MicrosoftRSARootCertificateAuthority2017"} {
		if why := heldWhy("http://pki.acme.example.com/certs/" + name + ".crt"); why != "" {
			t.Errorf("a CA's file %s is judged %q", name, why)
		}
	}
}

// check that words run together, names, ids, digests and lists the word model doesnt know are kept, the ones a draw could be taken for
func TestDrawnWordsKept(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	hex := alphabetDraw("0123456789abcdef")
	ulid := "01" + alphabetDraw("0123456789ABCDEFGHJKMNPQRSTVWXYZ")(r, 24)
	for _, v := range []string{
		// words run together, the alert and resource names of popular charts
		"etcdhighfsyncdurations", "kubepdbnotenoughhealthypods", "etcdhighnumberoffailedgrpcrequests", "OrderProcessingWorkerConfiguration",
		"requiredDuringSchedulingIgnoredDuringExecution", "AmazonEKSWorkerNodePolicy", "beyondtrustworkloadcredentialsdynamicsecrets", "KubePdbNotEnoughHealthyPods",
		"ORDERSERVICECONFIGURATION", "TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256",
		// names and ids
		"shop-api-6d4cf56db6-x7v2k", "shop_orders_billing_service", ulid, "sha256" + hex(r, 64), "pvc-" + hex(r, 32),
		// a list of durations, an alphabet written out and a placeholder, which the word model finds unlikely
		"now10s30s1m5m15m30m1h2h1dutc", "abcdefghijklmnopqrstuvwxyz0123456789", "XXXXXXXXXXXXXXXXXXXXXXXX", "DNSgrDNSeuDNSeduDNSorg",
	} {
		if drawnAtRandom(v) || randomLooking(v) {
			t.Errorf("%s is taken for a random token", v)
		}
	}
	// a ULID after a prefix, which the mix of characters can still take for a token, isnt taken for a draw
	if drawnAtRandom("req_" + ulid) {
		t.Errorf("req_%s is taken for a random draw", ulid)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

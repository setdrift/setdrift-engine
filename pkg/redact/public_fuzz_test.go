// fuzzes each parser of public material, the DER kinds, OpenPGP packets, SSH keys and signatures, the armor and whole values, seeded with the real material in testdata/public,
// and checks every prefix of that material, so a short or cut-off value never panics a parser; a panic the proofs recover from counts in proofPanics, which must stay at zero

package redact

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// derKinds are the block types publicDER reads as DER
var derKinds = []string{"CERTIFICATE", "PUBLIC KEY", "RSA PUBLIC KEY", "CERTIFICATE REQUEST", "X509 CRL", "TRUSTED CERTIFICATE", "DH PARAMETERS",
	"X9.42 DH PARAMETERS", "PKCS7", "EC PARAMETERS"}

// publicSeed is the bytes of one piece of real public material and the block type it came under
type publicSeed struct {
	kind string
	b    []byte
}

// publicSeeds gives back the bytes of every block and SSH key in testdata/public, PEM blocks as pem decodes them, PGP and SSH2 armor as publicArmor reads it
func publicSeeds(tb testing.TB) []publicSeed {
	tb.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", "public", "*"))
	if err != nil || len(files) == 0 {
		tb.Fatalf("no public material in testdata/public: %v", err)
	}
	var seeds []publicSeed
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			tb.Fatal(err)
		}
		for rest := b; ; {
			var blk *pem.Block
			if blk, rest = pem.Decode(rest); blk == nil {
				break
			}
			seeds = append(seeds, publicSeed{blk.Type, blk.Bytes})
		}
		// armored blocks pem doesnt read, PGP's with a checksum and SSH2's with four dashes
		s := string(b)
		for {
			at := blockBegin.FindStringSubmatchIndex(s)
			if at == nil {
				break
			}
			begin, kind := s[at[0]:at[1]], s[at[2]:at[3]]
			body, rest, ok := strings.Cut(s[at[1]:], strings.Replace(begin, "BEGIN", "END", 1))
			s = rest
			if !ok || !strings.HasPrefix(kind, "PGP ") && !strings.HasPrefix(kind, "SSH2 ") {
				continue
			}
			if _, _, der := publicArmor(kind, body); len(der) > 0 {
				seeds = append(seeds, publicSeed{kind, der})
			}
		}
		// the keys in authorized_keys form, each line's second field
		if strings.Contains(f, "authorized_keys") {
			for _, line := range strings.Split(strings.TrimSpace(s), "\n") {
				if fields := strings.Fields(line); len(fields) > 1 {
					if k, err := base64.StdEncoding.DecodeString(fields[1]); err == nil {
						seeds = append(seeds, publicSeed{"SSH2 PUBLIC KEY", k})
					}
				}
			}
		}
	}
	return seeds
}

// parseAll runs every parser of public material over b, as the block type kind and as each other kind, without the recover the callers have
func parseAll(kind string, b []byte) {
	var p proof
	if publicDER(kind, b, &p) {
		proven(b, &p)
	}
	for _, k := range derKinds {
		var p proof
		if publicDER(k, b, &p) {
			proven(b, &p)
		}
	}
	derPublic(b)
	sshKeyHeld(b)
	sshSignature(b, &proof{})
	pgpPackets(b, false, &proof{})
	pgpPackets(b, true, &proof{})
	holdStrings(b, &proof{}, 0)
	hidesPrivateKey(b)
}

// noProofPanic fails the test when a proof recovered from a panic while f ran
func noProofPanic(t testing.TB, what string, f func()) {
	t.Helper()
	before := proofPanics.Load()
	f()
	if n := proofPanics.Load() - before; n != 0 {
		t.Fatalf("%s: %d proofs panicked", what, n)
	}
}

// check that every prefix of every piece of real public material, and the material with each of its last bytes cut, goes through every parser without a panic
func TestShortPublicInput(t *testing.T) {
	seeds := publicSeeds(t)
	// the short inputs that broke a parser before, an SSH signature cut after its version, and the headers of each kind with nothing after
	cut := append([]byte("SSHSIG"), 0, 0, 0, 1)
	short := [][]byte{nil, {}, {0x30}, {0x30, 0x80}, {0x30, 0x82, 0xff}, {0x99}, {0xc6, 0xff}, {0x04}, []byte("SSHSIG"), cut, append(cut, 0, 0, 0, 1), append(cut, 0, 0, 0, 0),
		binary.BigEndian.AppendUint32(append([]byte("SSHSIG"), 0, 0, 0, 1), 0xffffffff), {0, 0, 0, 7, 's', 's', 'h', '-', 'r', 's', 'a'}}
	for _, s := range short {
		noProofPanic(t, "a short input", func() { parseAll("SSH SIGNATURE", s) })
	}
	n := 0
	for _, s := range seeds {
		// every prefix of a small seed, and of a large one every prefix up to 256 bytes then every 7th, with the last 64 lengths each
		for i := 0; i <= len(s.b); i++ {
			if len(s.b) > 2048 && i > 256 && i < len(s.b)-64 && i%7 != 0 {
				continue
			}
			noProofPanic(t, s.kind, func() { parseAll(s.kind, s.b[:i]) })
			n++
		}
	}
	t.Logf("%d seeds, %d prefixes", len(seeds), n)
}

// check that a cut-off SSH signature, as a bad paste leaves one, isnt proven public, and doesnt panic the proof
func TestShortSSHSignatureNotProven(t *testing.T) {
	sig, err := os.ReadFile(filepath.Join("testdata", "public", "sshsig-ed25519.sig"))
	if err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(string(sig), "-----BEGIN SSH SIGNATURE-----")
	body, _, _ = strings.Cut(body, "-----END SSH SIGNATURE-----")
	der, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(body), ""))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{10, 14, 40, len(der) / 2, len(der) - 1} {
		v := "-----BEGIN SSH SIGNATURE-----\n" + base64.StdEncoding.EncodeToString(der[:n]) + "\n-----END SSH SIGNATURE-----\n"
		noProofPanic(t, "a cut SSH signature", func() {
			if cutPublic(v) != v {
				t.Errorf("an SSH signature cut to %d bytes was proven public", n)
			}
		})
	}
}

// fuzzSeeds adds each seed, and a prefix of each, to f, the kind as an index into derKinds and the other kinds
func fuzzSeeds(f *testing.F, keep func(publicSeed) bool) {
	for _, s := range publicSeeds(f) {
		if keep(s) {
			f.Add(s.b)
			f.Add(s.b[:len(s.b)/2])
		}
	}
}

// check that no DER kind's parser panics on any bytes
func FuzzPublicDER(f *testing.F) {
	fuzzSeeds(f, func(s publicSeed) bool {
		return !strings.HasPrefix(s.kind, "PGP ") && !strings.HasPrefix(s.kind, "SSH")
	})
	f.Fuzz(func(t *testing.T, b []byte) {
		noProofPanic(t, "DER", func() {
			for _, k := range derKinds {
				var p proof
				if publicDER(k, b, &p) {
					proven(b, &p)
				}
			}
			derPublic(b)
			holdStrings(b, &proof{}, 0)
			hidesPrivateKey(b)
		})
	})
}

// check that the OpenPGP packet parser doesnt panic on any bytes
func FuzzPGPPackets(f *testing.F) {
	fuzzSeeds(f, func(s publicSeed) bool { return strings.HasPrefix(s.kind, "PGP ") })
	f.Fuzz(func(t *testing.T, b []byte) {
		noProofPanic(t, "PGP", func() {
			var p proof
			if pgpPackets(b, false, &p) {
				proven(b, &p)
			}
			pgpPackets(b, true, &proof{})
		})
	})
}

// check that the SSH public key parser doesnt panic on any bytes
func FuzzSSHKey(f *testing.F) {
	fuzzSeeds(f, func(s publicSeed) bool { return s.kind == "SSH2 PUBLIC KEY" })
	f.Fuzz(func(t *testing.T, b []byte) {
		noProofPanic(t, "SSH key", func() {
			sshKeyHeld(b)
			sshStrings(b)
		})
	})
}

// check that the SSH signature parser doesnt panic on any bytes
func FuzzSSHSignature(f *testing.F) {
	fuzzSeeds(f, func(s publicSeed) bool { return s.kind == "SSH SIGNATURE" })
	f.Add(append([]byte("SSHSIG"), 0, 0, 0, 1))
	f.Fuzz(func(t *testing.T, b []byte) {
		noProofPanic(t, "SSH signature", func() {
			var p proof
			if sshSignature(b, &p) {
				proven(b, &p)
			}
		})
	})
}

// check that the armor reader and every proof under it dont panic on any block body of any kind
func FuzzPublicArmor(f *testing.F) {
	kinds := append(append([]string{}, derKinds...), "PGP PUBLIC KEY BLOCK", "PGP SIGNATURE", "SSH2 PUBLIC KEY", "SSH SIGNATURE")
	for _, s := range publicSeeds(f) {
		for i, k := range kinds {
			if k == s.kind {
				f.Add(uint8(i), "\n"+base64.StdEncoding.EncodeToString(s.b)+"\n")
			}
		}
	}
	f.Add(uint8(len(kinds)-1), "\nU1NIU0lHAAAAAQ==\n")
	f.Fuzz(func(t *testing.T, k uint8, body string) {
		noProofPanic(t, "armor", func() { publicArmor(kinds[int(k)%len(kinds)], body) })
	})
}

// check that a whole value, blocks, bare DER and SSH keys among any text, never panics the proofs it goes through
func FuzzCutPublic(f *testing.F) {
	files, _ := filepath.Glob(filepath.Join("testdata", "public", "*"))
	for _, file := range files {
		if b, err := os.ReadFile(file); err == nil && len(b) < 8192 {
			f.Add(string(b))
		}
	}
	f.Add("-----BEGIN SSH SIGNATURE-----\nU1NIU0lHAAAAAQ==\n-----END SSH SIGNATURE-----\n")
	f.Fuzz(func(t *testing.T, s string) {
		noProofPanic(t, "a value", func() {
			cutPublicOf(s)
			publicBase64(strings.TrimSpace(s))
		})
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

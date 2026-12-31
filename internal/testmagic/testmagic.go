// Package testmagic holds bytes that start with a compressed format's magic number, which the collector's and the gatekeeper's deep must both judge alike
// pkg/redact's tests and the gatekeeper contract's share them, no detection code is here
package testmagic

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/hex"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// the verdicts deep gives with no layer left: the bytes pass, theyre still encoded, or theyd inflate past the budget
const (
	Pass    = "pass"
	Deep    = "deep"
	Inflate = "inflate"
)

// Case is bytes deep reads with no layer left and the verdict both checkers give them
type Case struct {
	Name string
	Raw  []byte
	Want string
}

// heads are the magic numbers the checkers know, gzip's with its deflate method, bzip2's with its first block's, zstd's with a frame header asking for a 1 KiB window, and xz's
var heads = []struct {
	name string
	head []byte
}{
	{"gzip", []byte{0x1f, 0x8b, 0x08}},
	{"bzip2", []byte("BZh91AY&SY")},
	{"zstd", []byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0x00}},
	{"xz", []byte("\xfd7zXZ\x00")},
}

// text is what the real streams hold, ordinary settings
const text = "region: us-east-1\nowner: team-web\n"

// Cases gives back the magic numbers with nothing behind them, real streams whole and cut short, and the run that made TestRandomRunsDontStop flake
// a magic number alone holds nothing, so it passes, but for xz, which isnt read, a stream that ends cleanly or inflates to text is still encoded
func Cases() []Case {
	gz := gzipped(text)
	zs := zstded(text)
	// bzip2 of text, made by bzip2 -9, the standard library has no writer
	bz, _ := hex.DecodeString("425a68393141592653597739cbec00000d598000104002201032a39e80200022206d40d3688534c8c4c4c4b85425b45da8312aaaef0208ac8f4a36fe2ee48a70a120ee7397d8")
	// the run from seed 1798667831579025191 at 101866, it starts 1f 8b 08 and nothing inflates
	// bzip2 of nothing, made by bzip2 -9
	bzEmpty, _ := hex.DecodeString("425a683917724538509000000000")
	b64 := base64.StdEncoding.EncodeToString([]byte(text))
	// cut takes off a gzip stream's trailer, its checksum and length
	cut := func(b []byte) []byte { return b[:len(b)-8] }
	flake, _ := hex.DecodeString("1f8b0881694dfdb557306e3c717469ac75af0096896a59e0076f9bf998d497904e3e012beb371c2fed2d4e5502b5a967")
	return []Case{
		{"the flake's run", flake, Pass},
		{"gzip's header alone", gz[:10], Pass},
		{"gzip's header and a byte", gz[:11], Pass},
		{"bzip2's header and a zero byte", append([]byte("BZh91AY&SY"), 0), Pass},
		{"zstd's frame header alone", zs[:6], Pass},
		{"xz's header alone", []byte("\xfd7zXZ\x00\x00\x04"), Deep},
		{"gzip whole", gz, Deep},
		{"gzip without its trailer", gz[:len(gz)-8], Deep},
		{"bzip2 whole", bz, Deep},
		{"bzip2 cut in half", bz[:len(bz)/2], Pass},
		{"zstd whole", zs, Deep},
		// a member that ends, with bytes after it that arent another, is still encoded, what follows is never read
		{"an empty gzip member and text after", append(gzipped(""), text...), Deep},
		{"an empty zstd frame and text after", append(zstded(""), text...), Deep},
		{"an empty gzip member and a short tail", append(gzipped(""), "a: b=c"...), Deep},
		{"an empty gzip member, a gzip header with a bad body, and text", append(append(gzipped(""), gzipped(text)[:12]...), text...), Deep},
		{"an empty bzip2 stream and text after", append(slices.Clone(bzEmpty), text...), Deep},
		{"an empty bzip2 stream, a bzip2 header with a bad body, and text", append(append(slices.Clone(bzEmpty), "BZh91AY&SY\x00\x01"...), text...), Deep},
		// a cut stream whose text has a control byte or ends inside a rune is still text, the base64 in it unread
		{"cut gzip of base64 with an escape", cut(gzipped(b64 + "\x1b" + b64)), Deep},
		{"cut gzip of base64 ending in a split rune", cut(gzipped(b64 + "\xc3")), Deep},
		{"zstd asking for a 1 GiB window", append([]byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0xa0}, make([]byte, 16)...), Inflate},
	}
}

// Bodies gives back 1,000 random bodies behind each magic number, 48 bytes in all like TestRandomRunsDontStop's runs, the same every time
func Bodies() []Case {
	var out []Case
	r := rand.New(rand.NewPCG(13, 17))
	for _, h := range heads {
		for range 1000 {
			raw := make([]byte, 48)
			for j := range raw {
				raw[j] = byte(r.Uint32())
			}
			copy(raw, h.head)
			out = append(out, Case{Name: h.name, Raw: raw})
		}
	}
	return out
}

// BodyAnswers gives back how many of Bodies a checker's verdict sends each way, by magic number and verdict, and a hash of every verdict in order
// each checker's test compares its own answers to BodyCounts and BodyHash, so the two answer alike
func BodyAnswers(verdict func([]byte) string) (counts map[string]int, hash uint64) {
	counts = map[string]int{}
	hash = 14695981039346656037
	for _, c := range Bodies() {
		v := verdict(c.Raw)
		counts[c.Name+" "+v]++
		for i := range len(v) {
			hash = (hash ^ uint64(v[i])) * 1099511628211
		}
		hash = (hash ^ '\n') * 1099511628211
	}
	return counts, hash
}

// BodyCounts and BodyHash are BodyAnswers for the deep both checkers have, a change to one must change these and the other together
// no gzip or bzip2 body stops, every xz body does, as xz isnt read, and a zstd body stops when a block is larger than its frame's window,
// the decoder gives the error it gives a frame asking for more than the budget, so its refused, a later frame past the budget can't be told from it
var BodyCounts = map[string]int{
	"gzip pass":    1000,
	"bzip2 pass":   1000,
	"zstd pass":    499,
	"zstd inflate": 501,
	"xz deep":      1000,
}

// BodyHash is the hash of BodyAnswers' verdicts, see BodyCounts
const BodyHash uint64 = 2145024729299476451

// gzipped gives back gzip of s
func gzipped(s string) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.Bytes()
}

// zstded gives back zstd of s, with a 1 KiB window
func zstded(s string) []byte {
	e, _ := zstd.NewWriter(nil, zstd.WithWindowSize(1<<10), zstd.WithEncoderCRC(false))
	defer e.Close()
	return e.EncodeAll([]byte(strings.Clone(s)), nil)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

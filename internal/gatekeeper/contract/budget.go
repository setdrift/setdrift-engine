// what one check may spend: the bytes the strings of a manifest and of the whole snapshot may inflate, and the bytes a snapshot's check may read
// a string can be base64 of gzip of more base64, so a small manifest could make the check inflate gigabytes, each manifest has one budget for all of its strings and the manifests share one for the snapshot
// the budgets are bytes, not time, so the same snapshot always passes or stops the same way whatever the load, and the collector reads each value as this does and replaces what wouldnt fit, see pkg/redact/preview.go
// running out of what may be inflated is a violation, what wasnt inflated could hold anything, so the snapshot isnt forwarded
// running out of what may be read is a backstop the inflate budgets keep out of reach, the gatekeeper answers it with try again later, never a lockdown

package contract

import (
	"bytes"
	"compress/bzip2"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"setdrift.io/setdrift-engine/internal/workcount"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/klauspost/compress/zstd"
)

const (
	// maxPeel is how many layers of base64, base32 or hex, each compressed or not, detect and secretCopy look under, a value still encoded past them stops the snapshot
	maxPeel = 4
	// MaxInflate is the most bytes one manifest's strings may inflate, over every layer and every string, and the same for all the strings outside the manifests
	// the collector inflates at most half this for one object, so what it judged and kept is never past it
	MaxInflate = 8 << 20
	// MaxSnapshotInflate is the most bytes the strings of all the manifests of one snapshot may inflate together
	// the collector inflates at most half this for all the objects of a snapshot, and replaces each value past it
	MaxSnapshotInflate = 32 << 20
	// MaxCheckRead is the most bytes of text one snapshot's check may read, over every string, every layer and every way a string is read, a backstop the byte budgets keep far out of reach
	// its counted, not timed, so a busy node never makes a snapshot fail that an idle one passes, and running out is answered with try again later, never a lockdown
	// the largest real-looking snapshot, 64 ConfigMaps of the 1 MiB of data Kubernetes allows, base64 of base64 of base64 text, reads about 174 MiB, and the costliest crafted shape found, base32 three deep wrapped with its lines read alone, in annotations, with \/ and %41, 744 to 766 MiB,
	// see TestCheckReadBound in checkread_test.go, the prescan refuses a snapshot guessed past 256 MiB before its check, see prescan.go
	MaxCheckRead = 2 << 30
)

// the rule codes for running out
const (
	// ruleInflate is a string that would inflate past what its manifest or the snapshot has left
	ruleInflate = "inflate-limit"
	// ruleDeep is a value still encoded after maxPeel layers were taken off, what is under it wasnt looked at
	ruleDeep = "encoded-too-deep"
	// RuleSlow is a check that read past MaxCheckRead, the gatekeeper answers it with try again later
	RuleSlow = "check-too-slow"
	// RuleCancelled is a check stopped because its context was done, it ran past its time, the gatekeeper answers it with try again later
	RuleCancelled = "check-timed-out"
	// RuleCostly is a snapshot the prescan found would cost a check more than it may read, refused before its check, see prescan.go
	RuleCostly = "check-too-costly"
)

// ctxEvery is how many bytes a check reads between looks at its context, a look costs a lock, so its taken once a mebibyte
const ctxEvery = 1 << 20

// checkRead is MaxCheckRead, a test makes it smaller
var checkRead = MaxCheckRead

// SetCheckRead sets what a snapshot's check may read, for a test of what the gatekeeper does when a check reads all it may, and gives back a func that puts it back
func SetCheckRead(n int) (restore func()) {
	was := checkRead
	checkRead = n
	return func() { checkRead = was }
}

// checker is what one check has left: the bytes the strings being checked may still inflate and when the check must end
type checker struct {
	// inflate is the bytes left for the manifest being checked, reset for each manifest
	inflate int
	// total is the bytes left for the snapshot's manifests together, it has no limit until the first manifest
	total int
	// over is set once a string would have inflated past what was left
	over bool
	// sealed is set once a layer was in a format that isnt read, xz, so what is under it wasnt looked at
	sealed bool
	// read is the bytes of text the check may still read, it has no limit for a check of one string
	read int
	// ctx ends the check when its done, nil for a check of one string, sinceCtx is what was read since it was last looked at, and cancelled is set once it was done
	ctx       context.Context
	sinceCtx  int
	cancelled bool
}

// newChecker gives back a checker with a full budget and nothing to stop what it reads
func newChecker() *checker {
	return &checker{inflate: MaxInflate, total: math.MaxInt, read: math.MaxInt}
}

// fresh gives the checker a full budget again, for the next manifest, what the snapshot has left stays as it is
func (c *checker) fresh() {
	c.inflate, c.over, c.sealed = MaxInflate, false, false
}

// stopped gives back the rule for what stopped the check of a string, the budget ran out, a layer wasnt readable or the check read all it may, empty when none did
func (c *checker) stopped() string {
	switch {
	case c.cancelled:
		return RuleCancelled
	case c.read < 0:
		return RuleSlow
	case c.over:
		return ruleInflate
	case c.sealed:
		return ruleDeep
	}
	return ""
}

// spend counts n bytes of text read against what the check may read, and once every ctxEvery bytes looks at the context, ending the check when its done
func (c *checker) spend(n int) {
	if c.read != math.MaxInt {
		c.read -= n
	}
	if c.ctx == nil {
		return
	}
	if c.sinceCtx += n; c.sinceCtx >= ctxEvery {
		c.sinceCtx = 0
		// ending the check, each loop of it looks at stopped and goes no further
		c.cancelled = c.ctx.Err() != nil
	}
}

// unpack takes bytes and, when theyre compressed, gzip, bzip2, zlib, zstd or raw deflate, gives them back inflated, taking what it inflates from the checker's budgets
// gzip, bzip2 and zstd are told by their magic numbers and zlib by its header, raw deflate has none, so its tried on any bytes that arent text
// xz, told by its magic number, isnt read, it sets sealed, so a value under it stops the snapshot as encoded-too-deep, brotli has no magic number and reads as any other bytes
// a stream that ends early or holds a bad code gives back what came out before it did, which is looked at like the rest, text or not, nothing past that point can be read
// false means nothing came out, or the stream would inflate past what is left, which sets over
// the collector's unpack has the same rules, so what it keeps never stops the gatekeeper
func (c *checker) unpack(b []byte) ([]byte, bool) {
	s := c.stream(b)
	return s.out, len(s.out) > 0
}

// inflated is what stream got from some bytes: what came out, whether they started like gzip or zstd, and whether the stream ended cleanly at their end
type inflated struct {
	out           []byte
	strong, whole bool
	// follows tells that a gzip member, zstd frame or bzip2 stream ended and the bytes after it arent another, which the decoder never reads
	follows bool
}

// stream is unpack, telling too how the bytes started and whether the stream ended cleanly at their end, a stream that did is compressed beyond doubt
func (c *checker) stream(b []byte) inflated {
	left := min(c.inflate, c.total)
	var r io.Reader
	in := bytes.NewReader(b)
	var s inflated
	var members *gzipMembers
	// checking how it starts
	switch {
	case len(b) >= 2 && b[0] == 0x1f && b[1] == 0x8b:
		g, err := gzip.NewReader(in)
		// checking if the rest of its header is gzip's, if not its other bytes that start the same
		if err != nil {
			return s
		}
		// read a member at a time, invoking gzipMembers, its defined below
		g.Multistream(false)
		members = &gzipMembers{g: g, in: in}
		r, s.strong = members, true
	case bzip2Start(b):
		r, s.strong = bzip2.NewReader(in), true
	case len(b) >= 6 && string(b[:6]) == "\xfd7zXZ\x00":
		c.sealed = true
		return s
	case len(b) >= 4 && b[0] == 0x28 && b[1] == 0xb5 && b[2] == 0x2f && b[3] == 0xfd:
		s.strong = true
		z, err := zstd.NewReader(in, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(uint64(max(left, 1))))
		// checking if the decoder refused it already, invoking overflow, its defined below
		if err != nil {
			c.over = c.over || overflow(err)
			return s
		}
		defer z.Close()
		r = z
	case len(b) >= 2 && b[0]&0x0f == 8 && (uint16(b[0])<<8|uint16(b[1]))%31 == 0:
		z, err := zlib.NewReader(in)
		if err != nil {
			return s
		}
		r = z
	case len(b) >= 2 && !readable(b):
		r = flate.NewReader(in)
	default:
		return s
	}
	// reading one byte past what is left, so a stream that runs past it is told from one that ends at it
	out, err := io.ReadAll(io.LimitReader(r, int64(left)+1))
	// checking if it ran past what is left, or zstd said it would, if so it couldnt all be looked at
	if len(out) > left || (err != nil && overflow(err)) {
		c.over = true
		return inflated{strong: s.strong}
	}
	c.inflate -= len(out)
	c.total -= len(out)
	s.out, s.whole = out, err == nil && in.Len() == 0
	s.follows = s.strong && (memberEnded(err) || members != nil && members.follows)
	// checking if bzip2 that failed ended a stream first, invoking bzip2Ended, its defined below
	if s.strong && err != nil && !s.follows && bzip2Start(b) {
		s.follows = bzip2Ended(b, len(out))
	}
	return s
}

// bzip2Ended tells if bzip2 bytes hold a whole stream before a later one's start, BZh and a block size, so what fails after it follows a stream that ended
// the decoder reads the streams one after another without saying where one ended, so the bytes before each of the first 3 later starts are decoded alone, each at most limit bytes, what came out of all of them
func bzip2Ended(b []byte, limit int) bool {
	tries := 0
	for i := 4; tries < 3 && i < len(b); {
		j := bytes.Index(b[i:], []byte("BZh"))
		if j < 0 {
			return false
		}
		k := i + j
		if k+3 < len(b) && '1' <= b[k+3] && b[k+3] <= '9' {
			tries++
			n, err := io.Copy(io.Discard, io.LimitReader(bzip2.NewReader(bytes.NewReader(b[:k])), int64(limit)+1))
			if err == nil && n <= int64(limit) {
				return true
			}
		}
		i = k + 1
	}
	return false
}

// gzipMembers reads gzip one member at a time, so the bytes after a member that ended are told apart from a member cut short
// follows is set when bytes after an ended member end early, dont start another member or dont decode, none of which the check reads past
type gzipMembers struct {
	g              *gzip.Reader
	in             *bytes.Reader
	ended, follows bool
}

// Read gives what the members inflate to, one after another, going on to the next member when one ends and bytes are left
func (m *gzipMembers) Read(p []byte) (int, error) {
	for {
		n, err := m.g.Read(p)
		if err == io.EOF {
			m.ended = true
			if m.in.Len() == 0 {
				return n, io.EOF
			}
			// checking if the bytes after it start another member, if not they follow it unread
			if rerr := m.g.Reset(m.in); rerr != nil {
				m.follows = true
				return n, rerr
			}
			m.g.Multistream(false)
			if n > 0 {
				return n, nil
			}
			continue
		}
		// a member after one that ended that doesnt decode follows it unread too
		if err != nil && m.ended {
			m.follows = true
		}
		return n, err
	}
}

// memberEnded tells if a strong decoder's error says a gzip member, zstd frame or bzip2 stream ended whole and what follows it doesnt start another
// the first one's start was checked before decoding, so a bad start can only be a later one's
func memberEnded(err error) bool {
	var bz bzip2.StructuralError
	return errors.Is(err, gzip.ErrHeader) || errors.Is(err, zstd.ErrMagicMismatch) || errors.As(err, &bz) && string(bz) == "bad magic value in continuation file"
}

// textCutShort tells if what a strong stream cut short gave is text, as readable does, but for a rune split by the cut at its end and a stray control byte or bad rune, up to one byte in 16
// a stream cut short holds what came out before the cut, so its last rune can be split, and a byte put among text mustnt hide the text from the check
func textCutShort(b []byte) bool {
	// taking off a rune the cut split at the end
	for k := 1; k <= 3 && k <= len(b); k++ {
		if utf8.RuneStart(b[len(b)-k]) {
			if !utf8.FullRune(b[len(b)-k:]) {
				b = b[:len(b)-k]
			}
			break
		}
	}
	if len(b) < 8 {
		return false
	}
	bad := 0
	for i := 0; i < len(b); {
		r, n := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && n == 1 || unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			bad += n
		}
		i += n
	}
	return bad*16 <= len(b)
}

// bzip2Start tells if bytes start like bzip2, its magic number, a block size from 1 to 9, then the magic of its first block or of the stream's end
func bzip2Start(b []byte) bool {
	return len(b) >= 10 && string(b[:3]) == "BZh" && '1' <= b[3] && b[3] <= '9' &&
		(string(b[4:10]) == "\x31\x41\x59\x26\x53\x59" || string(b[4:10]) == "\x17\x72\x45\x38\x50\x90")
}

// overflow tells if a decoder's error is zstd saying the stream needs more memory or would inflate past its limit
func overflow(err error) bool {
	return errors.Is(err, zstd.ErrDecoderSizeExceeded) || errors.Is(err, zstd.ErrWindowSizeExceeded) || errors.Is(err, zstd.ErrFrameSizeExceeded)
}

// piece is a stretch of a string that can be encoded: a run of base64 characters, or a block of lines wrapped at one width, its text with the line breaks and indentation taken out
type piece struct {
	start, end int
	text       string
}

// minRun is the shortest run of base64 characters thats decoded, as the collector reads it
const minRun = 40

// pieces finds the stretches of s that can be encoded: each block of wrapped lines, and each run of at least minRun base64 characters, with up to two = after, outside the blocks
// a block is two or more lines of base64 characters alone, all as long as the first, 16 or more, but the last, which can be shorter and end in =, like base64 wrapped at 64 or 76 columns inside an indented YAML block
// a block is read joined, so a value split across a line break is read whole, and its lines are read alone too when their width isnt a multiple of 4, as they can be values of their own
// there is no limit on how many, each is decoded once, so the work grows with the string and what is inflated, which the budgets bound
// the collector finds the same pieces, see piecesIn in pkg/redact/preview.go
func pieces(s string) []piece {
	workcount.Add(len(s))
	var out []piece
	// blocks are found first, a run inside one is taken alone only when the block's width isnt a multiple of 4
	blocks := wrappedBlocks(s)
	next := 0
	for i := 0; i < len(s); {
		// checking if a block starts here, if so its added, and the runs inside it skipped unless theyre to be read alone
		if next < len(blocks) && i >= blocks[next].start {
			b := blocks[next]
			out = append(out, b.piece)
			next++
			if !b.alone {
				i = max(i, b.end)
				continue
			}
		}
		if !runByte(s[i]) {
			i++
			continue
		}
		j := i
		for j < len(s) && runByte(s[j]) {
			j++
		}
		// checking if its long enough, if so the padding after it is part of it
		if j-i >= minRun {
			end := j
			for end < len(s) && end-j < 2 && s[end] == '=' {
				end++
			}
			out = append(out, piece{i, end, s[i:end]})
			j = end
		}
		i = j
	}
	return out
}

// block is one block of wrapped lines, alone says its lines are read on their own too
type block struct {
	piece
	alone bool
}

// wrappedBlocks finds the blocks of wrapped lines in s, in order, as pieces describes them
func wrappedBlocks(s string) []block {
	workcount.Add(len(s))
	var out []block
	// lines are the lines that are base64 characters alone, as their start, end and whether they end in =
	type line struct {
		start, end int
		padded     bool
	}
	var run []line
	// flush ends a run of such lines, taking the blocks out of it
	flush := func() {
		for i := 0; i < len(run); {
			width := run[i].end - run[i].start
			// checking if the line is padded, if so it can only end a block
			if run[i].padded {
				i++
				continue
			}
			// the lines as long as the first, unpadded, then one that can be shorter or padded
			j := i + 1
			for j < len(run) && !run[j].padded && run[j].end-run[j].start == width {
				j++
			}
			if j < len(run) && run[j].end-run[j].start <= width {
				j++
			}
			// checking if its two lines where the second starts a block of its own, if so the first is a line alone
			if j == i+2 && j < len(run) && !run[i+1].padded && run[j].end-run[j].start == run[i+1].end-run[i+1].start {
				i++
				continue
			}
			var text strings.Builder
			for _, l := range run[i:j] {
				text.WriteString(s[l.start:l.end])
			}
			// checking if its a block, two lines or more, each 16 or more but the last, and minRun characters or more in all
			if j-i >= 2 && width >= 16 && text.Len() >= minRun {
				t := text.String()
				out = append(out, block{piece{run[i].start, run[j-1].end, t}, width%4 != 0 || len(strings.TrimRight(t, "="))%4 == 1})
				i = j
				continue
			}
			i++
		}
		run = run[:0]
	}
	for start := 0; start < len(s); {
		end := strings.IndexByte(s[start:], '\n')
		if end < 0 {
			end = len(s)
		} else {
			end += start
		}
		// taking off the indentation and the spaces and carriage return at the end
		a, z := start, end
		for a < z && (s[a] == ' ' || s[a] == '\t') {
			a++
		}
		for z > a && (s[z-1] == ' ' || s[z-1] == '\t' || s[z-1] == '\r') {
			z--
		}
		// checking if the line is base64 characters alone, with up to two = at its end
		k := z
		for k > a && z-k < 2 && s[k-1] == '=' {
			k--
		}
		ok := k > a
		for p := a; p < k && ok; p++ {
			ok = runByte(s[p])
		}
		if ok {
			run = append(run, line{a, z, k < z})
		} else {
			flush()
		}
		start = end + 1
	}
	flush()
	return out
}

// runByte tells if c is a base64 character, a letter, a digit, + or /
func runByte(c byte) bool {
	return 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '+' || c == '/'
}

var (
	// hexRun matches text thats all hex digits, an even number of them
	hexRun = workcount.MustCompile(`^(?:[0-9a-fA-F]{2})+$`)
	// base32Run matches text in the base32 alphabet, upper-case letters and 2 to 7, with up to six = after
	base32Run = workcount.MustCompile(`^[A-Z2-7]+=*$`)
)

// decodings takes a piece's text and gives back the bytes under each encoding its shape fits: hex when its hex, base32 and base64 when its in the base32 alphabet, base64 otherwise, padded or not
// hex digits alone are never base64 of a credential's text, so hex is the one decoding of them, text in the base32 alphabet can be either
// the collector decodes the same, see decodingsOf in pkg/redact/preview.go
func decodings(t string) [][]byte {
	if hexRun.MatchString(t) {
		if b, err := hex.DecodeString(t); err == nil {
			return [][]byte{b}
		}
	}
	var out [][]byte
	trimmed := strings.TrimRight(t, "=")
	if base32Run.MatchString(t) {
		if b, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(trimmed); err == nil {
			out = append(out, b)
		}
	}
	if b, err := base64.RawStdEncoding.DecodeString(trimmed); err == nil {
		out = append(out, b)
	}
	return out
}

// deep tells if bytes decoded with no layer left are still encoded, and gives back the rule, ruleDeep, a credential found in what they inflate to, or empty
// still encoded is text, gzip, bzip2 or zstd that ends cleanly at the bytes' end or ends a member with other bytes after it, a stream of any kind that inflates to text, or one that ends cleanly in bytes that inflate again, which random bytes almost never do
// a magic number alone is never still encoded: random bytes start like gzip about once in 16.8 million, and a header with nothing behind it and nothing after holds nothing, so a strong stream cut short is judged by what came out, as a weak one is, text with a split rune or a stray byte still text
// what they inflate to is looked at for a credential, whole or not, as it is in the layers before
// the collector's rule is the same, see deep in pkg/redact/preview.go
func (c *checker) deep(raw []byte) string {
	if len(raw) >= 8 && readable(raw) {
		return ruleDeep
	}
	// a weak stream that ends cleanly in bytes that arent text is inflated again, as raw deflate of random bytes ends cleanly about once in 1.6 million, twice in a row almost never
	// a strong stream cut short is too, its header is all thats sure of it, one that still does after maxPeel+1 rounds stops
	for range maxPeel + 1 {
		s := c.stream(raw)
		if rule := detectPlain(string(s.out)); rule != "" {
			return rule
		}
		// a strong stream that ends cleanly, or whose member ends with bytes after it that arent another, is still encoded
		if s.strong && (s.whole || s.follows) {
			return ruleDeep
		}
		if len(s.out) < 8 || !s.strong && !s.whole {
			return ""
		}
		// a strong stream cut short is text with a rune split at its end or a stray byte in it, invoking textCutShort, its defined above
		if readable(s.out) || s.strong && textCutShort(s.out) {
			return ruleDeep
		}
		raw = s.out
	}
	return ruleDeep
}

// secretCopy tells if an annotation's value is a copy of a Secret, as JSON or YAML, a list or a List holding one, JSON text of one, or base64 or hex of any of those, compressed or not, up to layers deep
// kubectl, kapp and wrangler keep the object they applied in an annotation, and the collector drops every such copy, so a Secret's left in means it didnt
// what it inflates comes from the checker's budget, and it sets over when that ran out
func (c *checker) secretCopy(s string, layers int) bool {
	t := strings.TrimSpace(s)
	if len(t) < 2 {
		return false
	}
	c.spend(len(t))
	if c.read < 0 {
		return false
	}
	// checking if its JSON, if so whats in it is looked at, invoking holdsSecret, its defined below
	if t[0] == '{' || t[0] == '[' || t[0] == '"' {
		var v any
		if json.Unmarshal([]byte(t), &v) == nil {
			return c.holdsSecret(v, layers)
		}
	}
	// invoking yamlSecret and checking if its YAML of a Secret, its defined below
	if yamlSecret(t) {
		return true
	}
	if layers <= 0 {
		return false
	}
	// invoking decodeRun to take off one encoding, its defined below
	raw, ok := decodeRun(t)
	if !ok {
		return false
	}
	if out, ok := c.unpack(raw); ok {
		raw = out
	}
	if c.stopped() != "" {
		return false
	}
	return c.secretCopy(string(raw), layers-1)
}

// holdsSecret tells if decoded JSON is a copy of a Secret, a List one of whose items is, a list holding one, or a string that holds one under more encodings
func (c *checker) holdsSecret(v any, layers int) bool {
	switch n := v.(type) {
	case string:
		return layers > 0 && c.secretCopy(n, layers-1)
	case []any:
		for _, e := range n {
			if c.holdsSecret(e, layers) {
				return true
			}
		}
	case map[string]any:
		// invoking secretShaped, its defined below
		if secretShaped(n) {
			return true
		}
		items, _ := n["items"].([]any)
		for _, e := range items {
			if m, ok := e.(map[string]any); ok && c.holdsSecret(m, layers) {
				return true
			}
		}
	}
	return false
}

// secretShaped tells if a map is a Secret: its kind is Secret, whatever its apiVersion, or it names no kind and holds stringData, or data beside a type, as only a Secret does
// a map with the Secret kind and a name beside it and no values is a reference to one, like a HelmRelease's valuesFrom, not a copy
// the collector's rule is the same
func secretShaped(m map[string]any) bool {
	kind, hasKind := m["kind"]
	_, stringData := m["stringData"].(map[string]any)
	_, data := m["data"].(map[string]any)
	// checking if its kind is Secret, if so its a Secret unless its a reference to one, which names it beside its kind and holds no values
	if kind == "Secret" {
		_, named := m["name"]
		return !named || data || stringData
	}
	if hasKind {
		return false
	}
	_, typed := m["type"].(string)
	return stringData || (data && typed)
}

var (
	// yamlDocEnd splits YAML into its documents
	yamlDocEnd = workcount.MustCompile(`(?m)^---[ \t]*(?:#.*)?\r?$`)
	// yamlKeyLine matches a line of YAML that sets a key, its groups the indentation, the dash when it starts a list item and its spaces, the key and the rest of the line
	yamlKeyLine = workcount.MustCompile(`^( *)(- +)?([A-Za-z][A-Za-z0-9_.-]*):(?:[ \t]+(.*?))?[ \t]*\r?$`)
	// yamlItemLine matches a line that starts a list item, its group the indentation
	yamlItemLine = workcount.MustCompile(`^( *)- `)
	// secretValue matches a key's value when its Secret, quoted or not, with a comment after or not
	secretValue = workcount.MustCompile(`^["']?Secret["']?(?:[ \t]+#.*)?$`)
)

// yamlBlock is the keys of one object in YAML: a document, or an item of its items or of the list it is, and whether its kind is Secret
type yamlBlock struct{ secret, named, values bool }

// yamlSecret tells if text is YAML of a Secret: a document, an item of a document's items, or an item of a document that is a list, whose kind is Secret, unless its a reference, a name beside its kind and no values
// its read line by line, not parsed, so only those shapes count, the collector parses the YAML and drops each of them
// the two read YAML differently, known and left as they are: this reads block style indented with spaces only, so a Secret in flow style ({kind: Secret}), indented with tabs,
// under a quoted key ("kind": Secret), an anchor or alias, a tag (!!str Secret) or a key over two lines isnt seen here, the collector's parser reads those,
// and a line that only looks like a key, inside a block scalar (|) or a multi-line string, is read here as one, the parser reads it as text
// the collector also takes YAML that doesnt parse for a Secret when a line names one, and reads only documents with a line that starts an object, see yamlDoc in pkg/redact/copies.go
func yamlSecret(t string) bool {
	workcount.Add(len(t))
	// checking if it could be, without splitting
	if !strings.Contains(t, "Secret") {
		return false
	}
	// going through each document
	for _, doc := range yamlDocEnd.Split(t, -1) {
		if yamlDocSecret(doc) {
			return true
		}
	}
	return false
}

// yamlDocSecret is yamlSecret for one document
func yamlDocSecret(doc string) bool {
	workcount.Add(len(doc))
	var top, item yamlBlock
	// itemIndent is where an item's own keys start, -1 outside a list
	itemIndent := -1
	inItems, first, isList := false, true, false
	// done tells if the item just ended was a Secret
	done := func() bool {
		b := item
		item = yamlBlock{}
		return b.secret && (!b.named || b.values)
	}
	for _, line := range strings.Split(doc, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		// checking if its the document's first line, a list item there makes the document a list
		if first {
			first = false
			isList = strings.HasPrefix(line, "- ")
			inItems = isList
		}
		m := yamlKeyLine.FindStringSubmatch(line)
		// checking if its a key of the document itself, at the start of the line
		if !isList && line[0] != ' ' && line[0] != '-' {
			if done() {
				return true
			}
			itemIndent = -1
			inItems = m != nil && m[3] == "items"
			if m != nil {
				top.secret = top.secret || (m[3] == "kind" && secretValue.MatchString(m[4]))
				top.named = top.named || m[3] == "name"
				top.values = top.values || m[3] == "data" || m[3] == "stringData"
			}
			continue
		}
		if !inItems {
			continue
		}
		// checking if it starts an item, the first one says where items start
		if s := yamlItemLine.FindStringSubmatch(line); s != nil && (itemIndent < 0 || len(s[1]) == itemIndent-2) {
			if done() {
				return true
			}
			itemIndent = len(s[1]) + 2
		}
		// checking if its one of the item's own keys, on the line it starts on or at its keys' indentation
		if m == nil || itemIndent < 0 || len(m[1])+len(m[2]) != itemIndent {
			continue
		}
		item.secret = item.secret || (m[3] == "kind" && secretValue.MatchString(m[4]))
		item.named = item.named || m[3] == "name"
		item.values = item.values || m[3] == "data" || m[3] == "stringData"
	}
	return done() || (top.secret && (!top.named || top.values))
}

// readable tells if b is text, valid UTF-8 with no control character but a tab or line break, as the collector's printable does
func readable(b []byte) bool {
	if !utf8.Valid(b) {
		return false
	}
	for _, r := range string(b) {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return false
		}
	}
	return true
}

// decodeRun takes text and gives back the bytes its hex or base64 of, standard or URL, padded or not, wrapped or spaced, false when its neither
// wrapped can be with line breaks written as JSON escapes, \n, and a slash can be written \/, as base64 is when put in JSON text by hand, those are taken out first
// hex comes first, as the collector reads it, every hex value also reads as base64
func decodeRun(t string) ([]byte, bool) {
	t = strings.NewReplacer(`\n`, "", `\r`, "", `\t`, "", `\/`, "/").Replace(t)
	w := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, t)
	if len(w) < 12 {
		return nil, false
	}
	if hexRun.MatchString(w) {
		if b, err := hex.DecodeString(w); err == nil {
			return b, true
		}
	}
	trimmed := strings.TrimRight(w, "=")
	for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(trimmed); err == nil {
			return b, true
		}
	}
	return nil, false
}

// maxUnescape is how many times unescapedAll takes escapes out, so an escape escaped again, \\u0041 for \u0041, is read as what it writes, three is past what JSON inside JSON inside YAML writes
const maxUnescape = 3

// unescapedAll gives back a string with its escapes taken out, as unescaped does without percent, again and again until none is left or maxUnescape times, true when that changed it
func unescapedAll(s string) (string, bool) {
	changed := false
	for range maxUnescape {
		next, ok := unescaped(s, false)
		if !ok {
			break
		}
		s, changed = next, true
	}
	return s, changed
}

// unescaped gives back a string with its escapes taken out, or with percent its percent escapes, %2F and the like, true when that changed it
// the escapes are JSON's, \n, \r, \t, \/, \", \\ and \uXXXX, YAML's and C's \xXX and \UXXXXXXXX, and HTML's character references, &#65; and &#x41;, every way a value's text can write a character another way
// a value can hold JSON text written by hand, base64 wrapped at 76 columns with \n as base64 | jq -Rs writes it, or a slash escaped as \/, which would split it into runs read alone, or base64 percent-encoded for a URL
// detect reads a string as it is and then these ways too, the collector reads it the same, see unescaped in pkg/redact/preview.go
func unescaped(s string, percent bool) (string, bool) {
	workcount.Add(len(s))
	if percent && !strings.Contains(s, "%") || !percent && !strings.Contains(s, `\`) && !strings.Contains(s, "&#") {
		return s, false
	}
	var b strings.Builder
	b.Grow(len(s))
	changed := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case !percent && c == '\\' && i+1 < len(s):
			switch e := s[i+1]; e {
			case 'n', 'r', 't', '/', '"', '\\':
				switch e {
				case 'n':
					e = '\n'
				case 'r':
					e = '\r'
				case 't':
					e = '\t'
				}
				b.WriteByte(e)
				i++
				changed = true
				continue
			case 'u':
				// invoking hex4, its defined below, a high surrogate takes the low one after it
				if r, ok := hex4(s, i+2); ok {
					i += 5
					if utf16.IsSurrogate(r) {
						if lo, ok := hex4(s, i+3); ok && s[i+1] == '\\' && s[i+2] == 'u' && utf16.DecodeRune(r, lo) != unicode.ReplacementChar {
							r = utf16.DecodeRune(r, lo)
							i += 6
						}
					}
					b.WriteRune(r)
					changed = true
					continue
				}
			case 'x':
				// two hex digits, a byte
				if i+4 <= len(s) {
					if v, err := strconv.ParseUint(s[i+2:i+4], 16, 8); err == nil {
						b.WriteByte(byte(v))
						i += 3
						changed = true
						continue
					}
				}
			case 'U':
				// eight hex digits, a character
				if i+10 <= len(s) {
					if v, err := strconv.ParseUint(s[i+2:i+10], 16, 32); err == nil && v <= unicode.MaxRune {
						b.WriteRune(rune(v))
						i += 9
						changed = true
						continue
					}
				}
			}
		case !percent && c == '&' && i+3 < len(s) && s[i+1] == '#':
			// invoking charRef, its defined below
			if r, n, ok := charRef(s[i+2:]); ok {
				b.WriteRune(r)
				i += 1 + n
				changed = true
				continue
			}
		case percent && c == '%' && i+2 < len(s):
			if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b.WriteByte(byte(v))
				i += 2
				changed = true
				continue
			}
		}
		b.WriteByte(c)
	}
	return b.String(), changed
}

// charRef reads an HTML character reference after its &#, decimal or x then hex, up to 8 digits, then ;, and gives back the character and how many bytes it took
func charRef(s string) (rune, int, bool) {
	base, start := 10, 0
	if s != "" && (s[0] == 'x' || s[0] == 'X') {
		base, start = 16, 1
	}
	end := start
	for end < len(s) && end-start < 8 && (s[end] >= '0' && s[end] <= '9' || base == 16 && (s[end]|0x20 >= 'a' && s[end]|0x20 <= 'f')) {
		end++
	}
	if end == start || end >= len(s) || s[end] != ';' {
		return 0, 0, false
	}
	v, err := strconv.ParseUint(s[start:end], base, 32)
	if err != nil || v > unicode.MaxRune {
		return 0, 0, false
	}
	return rune(v), end + 1, true
}

// hex4 reads the four hex digits at s[i:], as a \u escape holds them
func hex4(s string, i int) (rune, bool) {
	if i+4 > len(s) {
		return 0, false
	}
	v, err := strconv.ParseUint(s[i:i+4], 16, 16)
	return rune(v), err == nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

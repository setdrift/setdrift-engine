// what one check may spend: the bytes a manifest's strings may inflate and how long a snapshot's check may take
// a string can be base64 of gzip of more base64, so a small manifest could make the check inflate gigabytes, each manifest shares one budget for all of its strings
// running out is a violation, what wasnt inflated or checked could hold anything, so the snapshot isnt forwarded

package contract

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/klauspost/compress/zstd"
)

const (
	// maxPeel is how many layers of base64, each compressed or not, detect and secretCopy look under
	maxPeel = 4
	// MaxInflate is the most bytes one manifest's strings may inflate, over every layer and every string, and the same for all the strings outside the manifests
	// the collector decodes at most half this for one object's annotations, so what it judged and kept is never past it
	MaxInflate = 8 << 20
	// MaxCheckTime is the longest checking one snapshot may take
	MaxCheckTime = 2 * time.Minute
)

// the rule codes for running out
const (
	// ruleInflate is a string that would inflate past what its manifest has left
	ruleInflate = "inflate-limit"
	// ruleIncomplete is a compressed string cut short, only its first part could be inflated and checked
	ruleIncomplete = "inflate-incomplete"
	// ruleSlow is a check that ran past MaxCheckTime
	ruleSlow = "check-too-slow"
)

// checkTime is MaxCheckTime, a test makes it shorter
var checkTime = MaxCheckTime

// checker is what one check has left: the bytes the strings being checked may still inflate and when the check must end
type checker struct {
	// inflate is the bytes left, reset for each manifest
	inflate int
	// over is set once a string would have inflated past what was left
	over bool
	// cut is set once a compressed string ended before its stream did
	cut bool
	// deadline is when the check must end, zero for a check of one string
	deadline time.Time
	// ticks counts the strings checked, the clock is read every 64
	ticks int
}

// newChecker gives back a checker with a full budget and no deadline
func newChecker() *checker { return &checker{inflate: MaxInflate} }

// fresh gives the checker a full budget again, for the next manifest
func (c *checker) fresh() {
	c.inflate, c.over, c.cut = MaxInflate, false, false
}

// stopped gives back the rule for what stopped the check of a string, the budget ran out or a stream was cut short, empty when neither did
func (c *checker) stopped() string {
	switch {
	case c.over:
		return ruleInflate
	case c.cut:
		return ruleIncomplete
	}
	return ""
}

// late tells if the check ran past its deadline, it reads the clock every 64 calls
func (c *checker) late() bool {
	c.ticks++
	return !c.deadline.IsZero() && c.ticks%64 == 0 && time.Now().After(c.deadline)
}

// unpack takes bytes and, when theyre compressed, gzip, zlib or zstd, gives them back inflated, taking what it inflates from the checker's budget
// a stream that would inflate past what is left gives false and sets over, one cut short gives false and sets cut, as only its first part could be checked
// a zlib header is two bytes random ones can have, so a cut zlib stream counts only when what came out reads as text, as the collector judges it
func (c *checker) unpack(b []byte) ([]byte, bool) {
	var r io.Reader
	weak := false
	// checking how it starts
	switch {
	case len(b) >= 2 && b[0] == 0x1f && b[1] == 0x8b:
		g, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, false
		}
		r = g
	case len(b) >= 4 && b[0] == 0x28 && b[1] == 0xb5 && b[2] == 0x2f && b[3] == 0xfd:
		z, err := zstd.NewReader(bytes.NewReader(b), zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(uint64(max(c.inflate, 1))))
		if err != nil {
			return nil, false
		}
		defer z.Close()
		r = z
	case len(b) >= 2 && b[0]&0x0f == 8 && (uint16(b[0])<<8|uint16(b[1]))%31 == 0:
		z, err := zlib.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, false
		}
		r, weak = z, true
	default:
		return nil, false
	}
	// reading one byte past what is left, so a stream that runs past it is told from one that ends at it
	out, err := io.ReadAll(io.LimitReader(r, int64(c.inflate)+1))
	if len(out) > c.inflate {
		c.over = true
		return nil, false
	}
	// checking if nothing inflated, if so its not compressed
	if err != nil && len(out) == 0 {
		return nil, false
	}
	// checking if the stream was cut short, if so its first part isnt passed on as all of it, invoking readable, its defined below
	if err != nil {
		if !weak || readable(out) {
			c.cut = true
		}
		return nil, false
	}
	c.inflate -= len(out)
	return out, true
}

// secretCopy tells if an annotation's value is a copy of a Secret, as JSON or YAML, a list or a List holding one, JSON text of one, or base64 or hex of any of those, compressed or not, up to layers deep
// kubectl, kapp and wrangler keep the object they applied in an annotation, and the collector drops every such copy, so a Secret's left in means it didnt
// what it inflates comes from the checker's budget, and it sets over when that ran out
func (c *checker) secretCopy(s string, layers int) bool {
	t := strings.TrimSpace(s)
	if len(t) < 2 {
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
	yamlDocEnd = regexp.MustCompile(`(?m)^---[ \t]*(?:#.*)?\r?$`)
	// yamlKeyLine matches a line of YAML that sets a key, its groups the indentation, the dash when it starts a list item and its spaces, the key and the rest of the line
	yamlKeyLine = regexp.MustCompile(`^( *)(- +)?([A-Za-z][A-Za-z0-9_.-]*):(?:[ \t]+(.*?))?[ \t]*\r?$`)
	// yamlItemLine matches a line that starts a list item, its group the indentation
	yamlItemLine = regexp.MustCompile(`^( *)- `)
	// secretValue matches a key's value when its Secret, quoted or not, with a comment after or not
	secretValue = regexp.MustCompile(`^["']?Secret["']?(?:[ \t]+#.*)?$`)
)

// yamlBlock is the keys of one object in YAML: a document, or an item of its items or of the list it is, and whether its kind is Secret
type yamlBlock struct{ secret, named, values bool }

// yamlSecret tells if text is YAML of a Secret: a document, an item of a document's items, or an item of a document that is a list, whose kind is Secret, unless its a reference, a name beside its kind and no values
// its read line by line, not parsed, so only those shapes count, the collector parses the YAML and drops each of them
func yamlSecret(t string) bool {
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

// hexRun matches text thats all hex digits, an even number of them
var hexRun = regexp.MustCompile(`^(?:[0-9a-fA-F]{2})+$`)

// decodeRun takes text and gives back the bytes its hex or base64 of, standard or URL, padded or not, wrapped or spaced, false when its neither
// hex comes first, as the collector reads it, every hex value also reads as base64
func decodeRun(t string) ([]byte, bool) {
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

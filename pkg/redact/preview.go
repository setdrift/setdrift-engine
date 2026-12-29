// replaces, before an object is judged, each value the gatekeeper would stop on as it inflates, so the collector never sends a snapshot the gatekeeper locks down on
// the gatekeeper inflates the base64 under every key and string of a manifest, from one budget of 8 MiB for the manifest (its MaxInflate), and stops on a stream that would run past it or is cut short
// the collector reads each value the same way, by the same rules (unpack in copies.go), from a budget half as large for the whole object, data, binaryData and annotations alike, so what it keeps never runs the gatekeeper's budget out
// it reads at least all the gatekeeper does, so it counts at least as much, and a value it stops on couldnt be judged in full, so its replaced and never kept as it is
// the gatekeeper's code is its own, it shares nothing with the collector, internal/redactparity checks the two agree

package redact

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

const (
	// maxFieldInflate is the most one object's strings may inflate as the gatekeeper reads them, half the gatekeeper's limit for a manifest
	maxFieldInflate = 4 << 20
	// previewLayers is how many layers of base64 the gatekeeper looks under, its maxPeel
	previewLayers = 4
	// previewRuns is the most base64 runs the gatekeeper looks under in one string, its maxRuns
	previewRuns = 256
)

// the reasons a value that couldnt be judged in full is replaced, each starts what redactEmbedded tells apart from a secret by notChecked
const (
	// tooLarge is a compressed value that would inflate past what may be inflated for it
	tooLarge = "too large to check once inflated"
	// cutShort is a compressed value whose stream ends before it should, only its first part could be read
	cutShort = "compressed and cut short"
)

// previewRuns finds the runs the gatekeeper decodes as base64, what its encoded, [A-Za-z0-9+/]{40,}={0,2}, matches, each as its start and end, up to n of them, every one when n is negative
// it scans by hand, a regular expression took half the redactor's time on a large cluster
func previewRunsIn(s string, n int) [][2]int {
	var out [][2]int
	for i := 0; i < len(s) && n != 0; {
		// checking if a run of base64 characters starts here
		if !runByte(s[i]) {
			i++
			continue
		}
		j := i
		for j < len(s) && runByte(s[j]) {
			j++
		}
		// checking if its long enough, if so the padding after it is part of it
		if j-i >= 40 {
			end := j
			for end < len(s) && end-j < 2 && s[end] == '=' {
				end++
			}
			out = append(out, [2]int{i, end})
			n--
			j = end
		}
		i = j
	}
	return out
}

// runByte tells if c is a character of a run the gatekeeper decodes, a letter, a digit, + or /
func runByte(c byte) bool {
	return 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '+' || c == '/'
}

// previewInflate takes an object about to be judged and replaces each base64 run the gatekeeper would stop on as it inflates, in every key and string of it, and an annotation the gatekeeper would stop on as it reads it for a Secret's copy
// it calls redact with each path and why, and goes in sorted order, so the same object gives the same redactions every run
// a key the gatekeeper would stop on is dropped with what it holds
func previewInflate(obj map[string]any, redact func(path, why string)) {
	b := &budget{bytes: maxFieldInflate}
	// read runs f with what b has left and tells why it stopped, empty when it didnt, what f inflated is given back to b when it stopped
	read := func(f func()) string {
		left := b.bytes
		b.refused, b.ranOut = 0, false
		f()
		if b.refused == 0 {
			return ""
		}
		b.bytes = left
		if b.ranOut {
			return tooLarge
		}
		return cutShort
	}
	// stops takes a string and gives it back with each base64 run the gatekeeper would stop on replaced, and why, empty when it would pass it all, invoking previewString and previewCopy, theyre defined below
	// an annotation's value the gatekeeper would stop on as it reads it for a Secret's copy is replaced whole, as that reads all of it
	// the string as its given back is read once more, so a run that only forms once another is replaced is read too, and when that stops its replaced whole
	stops := func(s string, annotation bool) (string, string) {
		// checking if its an annotation's value the gatekeeper would stop on read whole
		if annotation {
			if why := read(func() { previewCopy(s, previewLayers, b) }); why != "" {
				return Placeholder, why
			}
		}
		// checking if its too short to hold a run
		if len(s) < 40 {
			return s, ""
		}
		left := b.bytes
		var out strings.Builder
		why, last, kept := "", 0, 0
		// going over each run, until as many as the gatekeeper reads are kept
		for _, at := range previewRunsIn(s, -1) {
			if kept == previewRuns {
				break
			}
			w := read(func() { previewString(s[at[0]:at[1]], previewLayers, b) })
			if w == "" {
				kept++
				continue
			}
			if why == "" {
				why = w
			}
			out.WriteString(s[last:at[0]])
			out.WriteString(Placeholder)
			last = at[1]
		}
		// checking if a run was replaced, if not what was read is what the gatekeeper reads
		if why == "" {
			return s, ""
		}
		out.WriteString(s[last:])
		s = out.String()
		// reading what is given back as the gatekeeper will, from the budget as it was
		b.bytes = left
		if w := read(func() {
			previewString(s, previewLayers, b)
			if annotation && b.refused == 0 {
				previewCopy(s, previewLayers, b)
			}
		}); w != "" {
			return Placeholder, w
		}
		return s, why
	}
	// annotation says v is an annotation's value
	var each func(v any, path string, annotation bool) any
	each = func(v any, path string, annotation bool) any {
		switch n := v.(type) {
		case map[string]any:
			// going through the keys in sorted order
			for _, k := range slices.Sorted(maps.Keys(n)) {
				p := k
				if path != "" {
					p = path + "." + k
				}
				// checking if the key would stop the gatekeeper, if so its dropped with what it holds
				if _, why := stops(k, false); why != "" {
					delete(n, k)
					redact(p, why)
					continue
				}
				n[k] = each(n[k], p, path == "metadata.annotations")
			}
		case []any:
			for i := range n {
				n[i] = each(n[i], fmt.Sprintf("%s[%d]", path, i), false)
			}
		case string:
			// checking if the string would stop the gatekeeper, if so whats replaced is recorded
			if out, why := stops(n, annotation); why != "" {
				redact(path, why)
				// checking if its a value of binaryData, if so its replaced with the placeholder in base64, as binaryData holds only base64
				if strings.HasPrefix(path, "binaryData.") {
					return base64.StdEncoding.EncodeToString([]byte(Placeholder))
				}
				return out
			}
		}
		return v
	}
	each(obj, "", false)
}

// previewString reads one string as the gatekeeper's detect does, each base64 run in it decoded, inflated when its compressed, and read again, up to layers deep, taking what it inflates from b
// the gatekeeper stops at a credential it finds, this reads on, so it never counts less
func previewString(s string, layers int, b *budget) {
	if layers <= 0 {
		return
	}
	// going over each run, as many as the gatekeeper does
	for _, at := range previewRunsIn(s, previewRuns) {
		run := s[at[0]:at[1]]
		raw, err := base64.StdEncoding.DecodeString(run)
		if err != nil {
			raw, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(run, "="))
		}
		if err != nil {
			continue
		}
		// invoking unpack to inflate it when its compressed, and headed and readable, theyre defined in copies.go
		// raw deflate that isnt text is read on as the bytes it was, as the gatekeeper does
		if out, ok := unpack(raw, b); ok && (headed(raw) || readable(out)) {
			raw = out
		}
		// checking if it stopped, if so theres no use reading further
		if b.refused > 0 {
			return
		}
		previewString(string(raw), layers-1, b)
	}
}

// previewCopy reads an annotation's value as the gatekeeper's secretCopy does, JSON for the strings in it, or the whole value as hex or base64, inflated when its compressed, and read again, up to layers deep, taking what it inflates from b
// the gatekeeper reads only some of a JSON document's strings, this reads all of them, so it never counts less
func previewCopy(s string, layers int, b *budget) {
	t := strings.TrimSpace(s)
	if len(t) < 2 {
		return
	}
	// checking if its JSON, if so every string in it is read
	if t[0] == '{' || t[0] == '[' || t[0] == '"' {
		var v any
		if json.Unmarshal([]byte(t), &v) == nil {
			if layers > 0 {
				previewStrings(v, layers-1, b)
			}
			return
		}
	}
	if layers <= 0 {
		return
	}
	// invoking previewRunDecode to take off one encoding as the gatekeeper does, its defined below
	raw, ok := previewRunDecode(t)
	if !ok {
		return
	}
	if out, ok := unpack(raw, b); ok && (headed(raw) || readable(out)) {
		raw = out
	}
	if b.refused > 0 {
		return
	}
	previewCopy(string(raw), layers-1, b)
}

// previewStrings reads every string in decoded JSON with previewCopy
func previewStrings(v any, layers int, b *budget) {
	switch n := v.(type) {
	case string:
		previewCopy(n, layers, b)
	case []any:
		for _, e := range n {
			previewStrings(e, layers, b)
		}
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(n)) {
			previewStrings(n[k], layers, b)
		}
	}
}

// previewRunDecode takes text and gives back the bytes its hex or base64 of, standard or URL, padded or not, wrapped or spaced, as the gatekeeper's decodeRun does, false when its neither
func previewRunDecode(t string) ([]byte, bool) {
	w := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, t)
	if len(w) < 12 {
		return nil, false
	}
	// hex comes first, every hex value also reads as base64, invoking hexShape, its defined in decode.go
	if hexShape.MatchString(w) {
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

// notChecked tells if why says a value was replaced because it couldnt be judged in full, not because it looked like a secret
func notChecked(why string) bool {
	return strings.HasPrefix(why, notJudged) || strings.HasPrefix(why, tooLarge) || strings.HasPrefix(why, cutShort)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

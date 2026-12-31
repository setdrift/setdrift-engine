// a Reading is what reading one object, or one block of text, may inflate, maxJudgeInflate, and every look at it takes from it, Unread, Scan and ScanValues
// each word that starts like gzip is inflated once for the object and what came out is kept, so many encoded words in one place cant make the reading inflate without end
// a word past what is left is replaced before any look reads it, and said as a fixed reason, never shown

package redact

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"io"
	"maps"
	"net/url"
	"setdrift.io/setdrift-engine/internal/workcount"
	"slices"
	"strconv"
	"strings"
)

// budgetOut is why Unread says a value wasnt read, the object's encoded values together inflate past what one object may, fixed words that name no part of it
var budgetOut = "encoded values that together inflate past " + strconv.Itoa(maxJudgeInflate>>20) + " MiB"

// inflation is what inflating one word's gzip under one encoding gave, up to the limit it was read to
// header is false when the rest of the header wasnt gzip's, spent is true when the object's budget ran out before the stream ended
type inflation struct {
	out    []byte
	err    error
	header bool
	spent  bool
}

// wordReads is what a Reading inflated, by encoding and word, and how many times it inflated anything
// a word is inflated once however often it comes, but each place it comes is charged, as the detector inflates each, charged keeps the places already charged, so a second look at the object charges none again
// at is the path of the string being judged, a place is its path, where in the string the word starts and the encoding
type wordReads struct {
	words    map[string]*inflation
	charged  map[string]bool
	at       string
	inflates int
}

// place gives back the key of a word at start of the string being judged, under an encoding
func (w *wordReads) place(start int, how string) string {
	return w.at + "\x00" + strconv.Itoa(start) + "\x00" + how
}

// keptRead is one word's inflation, kept once the word fits
type keptRead struct {
	key string
	in  *inflation
}

// wordKey is the key a word under an encoding is kept by
func wordKey(how, word string) string { return how + "\x00" + word }

// inflate takes gzip bytes and gives back what they inflate to, up to limit bytes, counting it
func (w *wordReads) inflate(raw []byte, limit int) *inflation {
	w.inflates++
	r, err := gzip.NewReader(bytes.NewReader(raw))
	// checking if the rest of its header is gzip's, if not its other bytes that start the same
	if err != nil {
		return &inflation{}
	}
	out, err := io.ReadAll(io.LimitReader(r, int64(limit)))
	// counting what came out, for the tests that bound how work grows, invoking workcount.Add, it does nothing unless a test counts
	workcount.Add(len(out))
	return &inflation{out: out, err: err, header: true}
}

// Reading is what reading one object or one block of text may inflate, shared by each look at it, make one with NewReading for each
type Reading struct {
	judging *budget
	// refused counts the words gunzip had no room left for
	refused int
}

// NewReading gives back a full Reading, for one object
func NewReading() *Reading {
	return &Reading{judging: &budget{bytes: maxJudgeInflate, read: &wordReads{words: map[string]*inflation{}, charged: map[string]bool{}}}}
}

// gunzip takes a word, the encoding it was decoded from and its bytes, and gives back what they inflate to, as kept for the object or inflated now and taken from what is left
// nil means they dont start like gzip
func (r *Reading) gunzip(how, word string, b []byte) *inflation {
	if len(b) < 2 || b[0] != 0x1f || b[1] != 0x8b {
		return nil
	}
	key := wordKey(how, word)
	// checking if the object inflated it already, if so whats kept is read
	if in := r.judging.read.words[key]; in != nil {
		return in
	}
	// reading one byte past what may be inflated, so a stream that runs past it is told from one that ends at it
	limit := min(r.judging.bytes, maxGunzip)
	in := r.judging.read.inflate(b, limit+1)
	// checking if it ran past what the object had left, if so its spent and the object has nothing left
	if len(in.out) > limit && limit < maxGunzip {
		in.out, in.spent = nil, true
		r.judging.bytes = 0
		r.refused++
	} else {
		r.judging.bytes = max(0, r.judging.bytes-len(in.out))
	}
	r.judging.read.words[key] = in
	return in
}

// decodedText is decodedText in decode.go with each gzipped word inflated once for the object
func (r *Reading) decodedText(s string) (string, string, bool) {
	return decodedTextWith(s, func(how, word string, b []byte) ([]byte, string, bool) {
		in := r.gunzip(how, word, b)
		switch {
		case in == nil || !in.header:
			return nil, "", false
		// a stream the object had no room left for, or past maxGunzip, is notWhole's text, never its first part
		case in.spent || len(in.out) > maxGunzip:
			return nil, tooLarge, true
		}
		return in.out, "", true
	})
}

// judged takes a value and gives back a copy of it with each gzipped word that doesnt fit what the object has left replaced, keys renamed to a stand-in, and a hit, too large to check, for each string or key that held one
// each word that fits is inflated once and kept, invoking judgeInflates, its defined in preview.go
func (r *Reading) judged(v any) (any, []Hit) {
	var hits []Hit
	var labels Labeler
	out := r.judge(deepCopy(v), "", nil, func(_ string, steps []pathStep) {
		hits = append(hits, Hit{Path: stepsShown(&labels, steps), Why: tooLarge})
	})
	return out, hits
}

// stepsShown gives back the keys and list items a path goes through for showing, each judged whole by Key, as PathIn in label.go gives them, without looking through the object again
func stepsShown(l *Labeler, steps []pathStep) string {
	var b strings.Builder
	for _, p := range steps {
		switch {
		case p.item:
			b.WriteString("[" + l.Key(p.name) + "]")
		case p.top:
			b.WriteString(l.Key(p.name))
		default:
			b.WriteString("." + l.Key(p.name))
		}
	}
	return b.String()
}

// judge goes through every key and string of v, in sorted order, as previewWalk in preview.go does, replacing in place each gzipped word past what the object has left
// steps are the keys and list items path goes through, hidden is given both
func (r *Reading) judge(v any, path string, steps []pathStep, hidden func(path string, steps []pathStep)) any {
	switch n := v.(type) {
	case map[string]any:
		// next is the first stand-in that could be free, so renaming many keys looks at each stand-in once
		next := 1
		for _, k := range slices.Sorted(maps.Keys(n)) {
			// checking if the key holds a word past what is left, if so its renamed to the first free stand-in, invoking standInFor, its defined in label.go
			r.judging.read.at = joinPath(path, k) + "\x00key"
			renamed := false
			if _, why := judgeInflates(k, r.judging); why != "" {
				for _, taken := n[standInFor(next)]; taken; _, taken = n[standInFor(next)] {
					next++
				}
				name := standInFor(next)
				n[name] = n[k]
				delete(n, k)
				k, renamed = name, true
			}
			at := append(slices.Clip(steps), pathStep{name: k, top: len(steps) == 0})
			if renamed {
				hidden(joinPath(path, k), at)
			}
			n[k] = r.judge(n[k], joinPath(path, k), at, hidden)
		}
	case []any:
		for i := range n {
			n[i] = r.judge(n[i], fmt.Sprintf("%s[%d]", path, i), append(slices.Clip(steps), pathStep{name: strconv.Itoa(i), item: true}), hidden)
		}
	case string:
		r.judging.read.at = path
		out, why := judgeInflates(n, r.judging)
		// checking if a word its escapes form doesnt fit, if so the string is hidden whole, invoking judgeUnescaped, its defined below
		if why == "" {
			if why = r.judgeUnescaped(n, path); why != "" {
				out = Placeholder
			}
		}
		if why != "" {
			hidden(path, steps)
			// checking if its a value of binaryData, if so its replaced with the placeholder in base64, as binaryData holds only base64
			if strings.HasPrefix(path, "binaryData.") {
				return base64.StdEncoding.EncodeToString([]byte(Placeholder))
			}
			return out
		}
	}
	return v
}

// judgeUnescaped takes a string and its path, and charges each word its URL, JSON or HTML escapes undone form that the string doesnt hold as it is, and tells why one didnt fit, empty when all did
// the detector reads a string with its escapes undone too, and inflates the words that form, where one sits in the string isnt known, so the caller hides the string whole
// each form is charged on its own, as the detector reads each, and a form the same as the string or one before it isnt charged again
func (r *Reading) judgeUnescaped(s, path string) string {
	workcount.Add(len(s))
	if !strings.ContainsAny(s, `\%&`) {
		return ""
	}
	held := map[string]bool{}
	for _, w := range wordsIn(s) {
		held[s[w[0]:w[1]]] = true
	}
	// invoking unescapedLayer, its defined in unescape.go, and unescapedAll, its defined in preview.go
	forms := []string{s, unescapedLayer(s)}
	if t, err := url.QueryUnescape(s); err == nil {
		forms = append(forms, t)
	}
	if t, ok := unescapedAll(s); ok {
		forms = append(forms, t)
	}
	var formed []string
	for i, f := range forms {
		if slices.Contains(forms[:i], f) {
			continue
		}
		for _, w := range wordsIn(f) {
			if word := f[w[0]:w[1]]; !held[word] {
				formed = append(formed, word)
			}
		}
	}
	if len(formed) == 0 {
		return ""
	}
	r.judging.read.at = path + "\x00unescaped"
	_, why := judgeInflates(strings.Join(formed, " "), r.judging)
	return why
}

// Unread is Unread taking what it inflates from r
// a value with a word past what r has left is hidden and said as budgetOut
func (r *Reading) Unread(v any) []string {
	why := map[string]bool{}
	c, hidden := r.judged(v)
	refused := r.refused
	r.unread(c, why)
	// checking if a word was hidden, or one found inside a decoded value had no room left, if so its said, the reasons the walk gave for it never name it
	if len(hidden) > 0 || r.refused > refused {
		why[budgetOut] = true
	}
	return slices.Sorted(maps.Keys(why))
}

// Scan is Scan taking what it inflates from r, each value with a word past what r has left is a hit, too large to check
func (r *Reading) Scan(obj map[string]any) []Hit {
	c, hidden := r.judged(obj)
	m, _ := c.(map[string]any)
	return slices.Concat(hidden, Scan(m))
}

// ScanValues is ScanValues taking what it inflates from r, each value with a word past what r has left is a hit, too large to check
func (r *Reading) ScanValues(v any) []Hit {
	c, hidden := r.judged(v)
	return slices.Concat(hidden, scanValues(c))
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

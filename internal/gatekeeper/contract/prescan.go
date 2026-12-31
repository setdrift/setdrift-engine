// the glance before the check: one pass over a snapshot's manifests that guesses what their check would read, without decoding any value in full
// what a check reads grows with how a value is written, not with how large it is: base64 of base64 of base64 is read once for each layer and each way it can be read, base32 twice per layer, an annotation once more for a Secret's copy, and \u escapes and %XX once more each
// the prescan looks at each value's size, the runs in it that could be encoded and the first few KiB of each run decoded, again for each layer that still looks encoded, and adds up what the check would read
// a snapshot it guesses past prescanBudget is refused before its check, RuleCostly, and nothing is read in full, a crafted snapshot that would read gigabytes is turned away in a second, not in the hours a check of it would take at the gatekeeper's CPU request
// the guess is a glance and can be wrong, a snapshot it lets through is still checked in full, with MaxCheckRead and the check's time limit behind it

package contract

import (
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"setdrift.io/setdrift-engine/internal/workcount"
	"strconv"
	"strings"

	"google.golang.org/protobuf/reflect/protoreflect"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the cost model, every number the prescan judges by, in one place
// what a check reads was measured by TestCheckReadBound and TestPrescanGuess, and the CPU time by TestCheckCPU on one core of an Apple M-series Mac (GOMAXPROCS 1), on 2026-12-29:
//   - a typical 10 MB snapshot of ConfigMaps and Deployments: 3.4 s of CPU
//   - the largest real-looking snapshot, as many ConfigMaps of the 1 MiB of data Kubernetes allows as fit the contract, 64, of base64 of base64 of base64 text: reads 174 MiB, 30.4 s of CPU (34.9 s on a busy machine, 12-30)
//   - the costliest crafted one, as large of base32 of base32 of base32, wrapped at 64 with lines read alone, in annotations past the 256 KiB Kubernetes allows, with \/ and %41: reads 744 to 766 MiB, 140 s of CPU, its tests never check it in full, see memguard_test.go
//
// so a check reads about 5.5 MiB of text a second on one core, whatever the shape, and a CPU request of 20m gives it a fiftieth of a core when the node is busy, under the gatekeeper's 50m
const (
	// prescanBudget is the most a snapshot's check may be guessed to read, 256 MiB, about 47 s of CPU on one core and 39 minutes at 20m on a busy node, under the collector's wait for the gatekeeper, gateSendTimeout in internal/agent
	// the largest real-looking snapshot, guessed at about 180 MiB, passes, the crafted one, guessed at about 750 MiB, is refused
	prescanBudget = 256 << 20
	// peekLen is how much of a run the prescan decodes, at each layer, to tell what is under it, 4 KiB
	peekLen = 4 << 10
	// inflateGuess is how many times a compressed run is guessed to inflate, gzip of text is most often 4 to 10 times smaller, what is inflated is read about twice
	// a snapshot inflates at most MaxSnapshotInflate, so this never adds more than twice that
	inflateGuess = 10
)

// prescanLimit is prescanBudget, a test makes it smaller
var prescanLimit float64 = prescanBudget

// SetPrescanBudget sets what a snapshot's check may be guessed to read, for a test of what the gatekeeper does with a snapshot the prescan refuses, and gives back a func that puts it back
func SetPrescanBudget(n int) (restore func()) {
	was := prescanLimit
	prescanLimit = float64(n)
	return func() { prescanLimit = was }
}

// Prescan is prescan for the collector, which runs the same glance before it sends a snapshot to the gatekeeper, so it never sends one the gatekeeper would refuse, one implementation for both so they cant drift apart
func Prescan(s *snapshotv1alpha1.Snapshot) *Violation { return prescan(s) }

// prescan guesses what checking a snapshot's manifests would read and gives back RuleCostly when its past prescanBudget, naming the costliest value's place and why, never the value
// it stops guessing once the guess is past the budget, so a crafted snapshot is turned away after reading part of it once
func prescan(s *snapshotv1alpha1.Snapshot) *Violation {
	// invoking prescanSeen, its defined below
	v, _ := prescanSeen(s)
	return v
}

// prescanSeen is prescan, giving back too the bytes of the snapshot's strings it went over, which a test bounds, so how soon a crafted snapshot is turned away is told by the work done, not by the time it took
func prescanSeen(s *snapshotv1alpha1.Snapshot) (*Violation, int) {
	g := &guess{inflate: MaxSnapshotInflate}
	var worst struct {
		cost  float64
		depth int
		where string
	}
	// the strings outside the manifests first, like findings' messages, each is short but a snapshot can hold many, invoking messageStrings, its defined below
	messageStrings(s.ProtoReflect(), "snapshot", func(v, where string) {
		g.seen += len(v)
		cost, depth := g.value(v)
		g.total += cost
		if cost > worst.cost {
			worst.cost, worst.depth, worst.where = cost, depth, where
		}
	})
	for i, r := range s.GetResources() {
		if g.total > prescanLimit {
			break
		}
		// invoking scanStrings to go over every key and string of the manifest, its defined below
		scanStrings(r.GetManifestJson(), func(v string, annotation bool, where func() string) bool {
			g.seen += len(v)
			cost, depth := g.field(v, annotation)
			g.total += cost
			if cost > worst.cost {
				worst.cost, worst.depth, worst.where = cost, depth, fmt.Sprintf("resources[%d] %s: %s", i, ref(r), where())
			}
			return g.total <= prescanLimit
		})
		if g.total > prescanLimit {
			break
		}
	}
	if g.total <= prescanLimit {
		return nil, g.seen
	}
	why := "its values would take about " + strconv.Itoa(int(g.total)>>20) + " MiB of reading to check, past the " + strconv.Itoa(int(prescanLimit)>>20) + " MiB a check may take"
	if worst.depth >= 2 {
		why = "a value looks encoded " + strconv.Itoa(worst.depth) + " layers deep, and " + why
	}
	return &Violation{RuleCostly, worst.where + costlyWhy + why + ")"}, g.seen
}

// costlyWhy starts why in a RuleCostly violation's Where, after the place, Reason takes what follows it
const costlyWhy = " (refused before its check: "

// messageStrings gives f every string of a message and the messages under it, keys of maps too, but a manifest, which scanStrings reads, with the field's path, in the order the schema lists the fields
func messageStrings(m protoreflect.Message, path string, f func(s, where string)) {
	fields := m.Descriptor().Fields()
	for i := range fields.Len() {
		fd := fields.Get(i)
		if !m.Has(fd) || fd.Name() == "manifest_json" {
			continue
		}
		p := path + "." + string(fd.Name())
		one := func(fd protoreflect.FieldDescriptor, v protoreflect.Value, p string) {
			switch fd.Kind() {
			case protoreflect.MessageKind, protoreflect.GroupKind:
				messageStrings(v.Message(), p, f)
			case protoreflect.StringKind:
				f(v.String(), p)
			}
		}
		v := m.Get(fd)
		switch {
		case fd.IsMap():
			v.Map().Range(func(k protoreflect.MapKey, mv protoreflect.Value) bool {
				f(k.String(), p)
				one(fd.MapValue(), mv, p)
				return true
			})
		case fd.IsList():
			for j := range v.List().Len() {
				one(fd, v.List().Get(j), fmt.Sprintf("%s[%d]", p, j))
			}
		default:
			one(fd, v, p)
		}
	}
}

// guess is what the prescan has added up for a snapshot: the bytes its check is guessed to read, what it may still inflate, and the bytes of strings it went over
type guess struct {
	total   float64
	inflate float64
	seen    int
}

// field guesses what checking one string of a manifest reads, and for an annotation's value what reading it for a Secret's copy reads too
func (g *guess) field(v string, annotation bool) (float64, int) {
	cost, depth := g.value(v)
	if annotation {
		// invoking copyCost for what reading it for a Secret's copy costs, its defined below
		cost += g.copyCost(v, maxPeel)
	}
	return cost, depth
}

// value guesses what checking one string reads, as detect reads it, invoking text, its defined below
// it gives back too how many layers deep it looks encoded, the most layers a run in it decodes to text through
func (g *guess) value(s string) (float64, int) { return g.text(s, maxPeel) }

// text guesses what detectText reads of a string with layers left: as it is, with its escapes taken out, then that with its percent escapes taken out
func (g *guess) text(s string, layers int) (float64, int) {
	cost, depth := g.in(s, layers)
	if !textual(s) {
		return cost, depth
	}
	u, ok := unescapedAll(s)
	if ok {
		c, d := g.in(u, layers)
		cost, depth = cost+c, max(depth, d)
	}
	if p, ok := unescaped(u, true); ok {
		c, d := g.pieces(p, layers)
		cost, depth = cost+float64(len(p))+c, max(depth, d)
	}
	return cost, depth
}

// in guesses what detectIn reads of a string with layers left: the string, then each piece of it
func (g *guess) in(s string, layers int) (float64, int) {
	if len(s) < 16 && !strings.Contains(s, "@") && !strings.Contains(s, "%40") {
		return 0, 0
	}
	cost, depth := g.pieces(s, layers)
	return float64(len(s)) + cost, depth
}

// pieces guesses what reading each encoded piece of a string costs, each decoding of it read with a layer less, by decoding the first peekLen of it and scaling what that reads to the piece's length
func (g *guess) pieces(s string, layers int) (float64, int) {
	if layers <= 0 {
		return 0, 0
	}
	var cost float64
	depth := 0
	// invoking pieces and peeks, theyre defined in budget.go and below
	for _, p := range pieces(s) {
		for _, raw := range peeks(p.text) {
			if len(raw) == 0 {
				continue
			}
			// the piece decodes to about its length times what the peek decoded to over what the peek read
			scale := float64(decodedLen(p.text, raw)) / float64(len(raw))
			// checking if its compressed, if so what it inflates to is guessed, at most what the snapshot may inflate
			if compressedStart(raw) {
				n := min(float64(decodedLen(p.text, raw))*inflateGuess, g.inflate)
				g.inflate -= n
				cost += 2 * n
				continue
			}
			sub, d := g.text(string(raw), layers-1)
			cost += sub * scale
			// checking if it decoded to text, if so its a layer
			if readable(raw) {
				depth = max(depth, d+1)
			}
		}
	}
	return cost, depth
}

// copyCost guesses what reading an annotation for a Secret's copy costs, as secretCopy reads it: the value, then what it decodes to whole, a layer at a time
func (g *guess) copyCost(s string, layers int) float64 {
	t := strings.TrimSpace(s)
	if len(t) < 2 {
		return 0
	}
	cost := float64(len(t))
	if layers <= 0 || t[0] == '{' || t[0] == '[' || t[0] == '"' {
		return cost
	}
	// decoding the first peekLen of it as decodeRun would decode all of it
	head := t[:min(len(t), peekLen)]
	raw, ok := decodeRun(head[:len(head)-len(head)%4])
	if !ok || len(raw) == 0 {
		return cost
	}
	return cost + g.copyCost(string(raw), layers-1)*float64(len(t))/float64(len(head))
}

// peeks decodes the start of a piece's text under each encoding its shape fits, as decodings does all of it, at most peekLen of it, cut to a whole number of each encoding's blocks
func peeks(t string) [][]byte {
	head := t[:min(len(t), peekLen)]
	if hexRun.MatchString(t) {
		if b, err := hex.DecodeString(head[:len(head)-len(head)%2]); err == nil {
			return [][]byte{b}
		}
	}
	var out [][]byte
	trimmed := strings.TrimRight(head, "=")
	if base32Run.MatchString(t) {
		if b, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(trimmed[:len(trimmed)-len(trimmed)%8]); err == nil {
			out = append(out, b)
		}
	}
	if b, err := base64.RawStdEncoding.DecodeString(trimmed[:len(trimmed)-len(trimmed)%4]); err == nil {
		out = append(out, b)
	}
	return out
}

// decodedLen gives back about how long a piece decodes to in full, from how long its peek is and what the peek decoded to
func decodedLen(t string, peek []byte) int {
	head := min(len(t), peekLen)
	return len(t) * len(peek) / max(head, 1)
}

// compressedStart tells if bytes start like gzip, zstd or bzip2 as stream tells them, the streams the check inflates for certain
// gzip is its magic number and deflate method, the one method gzip has, bzip2 is bzip2Start, so bytes the check wont inflate arent guessed to
func compressedStart(b []byte) bool {
	return len(b) >= 3 && b[0] == 0x1f && b[1] == 0x8b && b[2] == 0x08 ||
		len(b) >= 4 && b[0] == 0x28 && b[1] == 0xb5 && b[2] == 0x2f && b[3] == 0xfd ||
		bzip2Start(b)
}

// scanStrings goes over every key and string of a manifest's JSON text, in the order its written, without decoding the manifest, and gives each to f, with whether its an annotation's value and a func that gives its place
// a string with no escapes is given as it is in the text, one with escapes is unquoted alone, so the pass costs about the manifest's length and holds one string at a time
// f gives back false to stop, a manifest that isnt JSON is gone over as far as it reads, its check refuses it anyway
func scanStrings(text string, f func(s string, annotation bool, where func() string) bool) {
	workcount.Add(len(text))
	// path holds, for each object or array the scan is in, its key under its parent, the key being read in an object, and whether its an array
	type level struct {
		key   string
		array bool
	}
	var path []level
	where := func() string {
		var b strings.Builder
		// the top object has no key, each level under it adds its key, and an array [] after it
		for _, l := range path[min(len(path), 1):] {
			if l.key != "" {
				if b.Len() > 0 {
					b.WriteByte('.')
				}
				b.WriteString(shownKey(l.key))
			}
			if l.array {
				b.WriteString("[]")
			}
		}
		return b.String()
	}
	// key is the last key read in the object the scan is in, until its value starts
	var key string
	for i := 0; i < len(text); i++ {
		switch c := text[i]; c {
		case '{', '[':
			path = append(path, level{key: key, array: c == '['})
			key = ""
		case '}', ']':
			if len(path) > 0 {
				path = path[:len(path)-1]
			}
		case '"':
			// finding where the string ends, past each escape
			j, escaped := i+1, false
			for j < len(text) && text[j] != '"' {
				if text[j] == '\\' {
					escaped = true
					j++
				}
				j++
			}
			if j >= len(text) {
				return
			}
			s := text[i+1 : j]
			if escaped {
				var u string
				if json.Unmarshal([]byte(text[i:j+1]), &u) != nil {
					return
				}
				s = u
			}
			i = j
			// checking if its a key, a colon after it
			k := j + 1
			for k < len(text) && (text[k] == ' ' || text[k] == '\n' || text[k] == '\t' || text[k] == '\r') {
				k++
			}
			isKey := k < len(text) && text[k] == ':' && len(path) > 0 && !path[len(path)-1].array
			if isKey {
				key = s
			}
			// an annotation's value is a string under metadata.annotations of the manifest's top object
			annotation := !isKey && len(path) == 3 && path[1].key == "metadata" && path[2].key == "annotations"
			var place func() string
			if isKey {
				place = func() string { return where() + ": a key" }
			} else {
				place = func() string {
					w := where()
					if len(path) > 0 && !path[len(path)-1].array {
						w = strings.TrimPrefix(w+"."+shownKey(key), ".")
					}
					return w
				}
			}
			if !f(s, annotation, place) {
				return
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

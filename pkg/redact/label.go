// renders list item names and map keys safely in paths and messages, a name or key that looks like a secret itself is shown as a fixed stand-in
// the stand-in is redacted-key, then redacted-key-2 and on for the next ones in the same object or map, it holds nothing derived from the name
// a diff numbers side B's names first (PairLabels), the side a report is made against
// ordinary names, like web or DB_PASSWORD, are shown as they are
// lookups never use the stand-in, redaction paths and diff steps keep the names as written, except a reported value's steps, which reported.go resolves

package redact

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// standIn is what a secret-looking name is shown as, the first one in an object or map
const standIn = "redacted-key"

// minLabelJudged is the length below which a name without = : or @ is never judged, no credential pattern or random token is that short
const minLabelJudged = 16

// standInShape matches a stand-in, redacted-key or redacted-key-N
var standInShape = regexp.MustCompile(`^redacted-key(?:-([2-9]|[1-9][0-9]+))?$`)

// standInFor gives the stand-in for the nth secret-looking name, counted from 1
func standInFor(n int) string {
	// checking if its the first, if so it has no number
	if n <= 1 {
		return standIn
	}
	return standIn + "-" + strconv.Itoa(n)
}

// secretLabel tells if a name or key looks like a secret itself, by the same checks judge makes on a value, its defined in assign.go
func secretLabel(s string) bool {
	// checking if its short and assigns nothing, if so its never a credential, which keeps a diff of a large object fast
	if len(s) < minLabelJudged && !strings.ContainsAny(s, "=:@") {
		return false
	}
	return s != Placeholder && judge(s) != ""
}

// Label takes one list item name or map key and gives it back as it can be shown, the stand-in when it looks like a secret
// use a Labeler, or SiblingLabels, when more than one such name can be shown together, so two of them dont look the same
func Label(s string) string {
	// invoking secretLabel to check if the name looks like a secret, its defined above
	if secretLabel(s) {
		return standIn
	}
	return s
}

// Labeler numbers the secret-looking names shown for one object, the first seen is redacted-key, the next redacted-key-2, the same name the same stand-in
// the zero value is ready to use
type Labeler struct {
	seen map[string]int
}

// Label takes a name and gives it back as it can be shown, numbering a secret-looking one in the order theyre first seen
func (l *Labeler) Label(s string) string {
	// invoking secretLabel to check if the name looks like a secret, its defined above
	if !secretLabel(s) {
		return s
	}
	// checking if its been seen, if so it keeps its number
	if n, ok := l.seen[s]; ok {
		return standInFor(n)
	}
	// checking if the map is there
	if l.seen == nil {
		l.seen = map[string]int{}
	}
	l.seen[s] = len(l.seen) + 1
	return standInFor(l.seen[s])
}

// pathPart matches one name or key in a path, the text between dots, brackets, quotes and slashes
var pathPart = regexp.MustCompile(`[^.\[\]"/]+`)

// Path takes a path as the redactor writes them, like data.app.env or spec.containers[web].env[DB_PASS].value, and gives it back for showing
// each part that looks like a secret is replaced with its stand-in, the rest is kept as it is
func (l *Labeler) Path(path string) string {
	return pathPart.ReplaceAllStringFunc(path, l.Label)
}

// SafePath takes one path and gives it back for showing, as a new Labeler's Path does
// redaction paths keep their keys as written, so lookups in the manifest still find them, and SafePath is applied only where a path is shown
func SafePath(path string) string {
	var l Labeler
	return l.Path(path)
}

// SiblingLabels takes the keys of one map, or the names of one list's items, and gives back the stand-in for each that looks like a secret
// theyre numbered in sorted order, so the same keys give the same stand-ins wherever theyre read, a diff, a report or the agent blanking it
// a name that doesnt look like a secret isnt in the result
func SiblingLabels(names []string) map[string]string {
	var out map[string]string
	n := 0
	// going through the names sorted, and each once
	for _, s := range sortedUnique(names) {
		// invoking secretLabel to check if the name looks like a secret, its defined above
		if !secretLabel(s) {
			continue
		}
		// checking if the map is there
		if out == nil {
			out = map[string]string{}
		}
		n++
		out[s] = standInFor(n)
	}
	return out
}

// PairLabels takes the keys, or item names, of one map or list on side A and side B of a diff, and gives back the stand-in for each that looks like a secret
// side B's are numbered among side B's alone, as SiblingLabels does, so a row reads as the report steps ReportedKeys gives against side B
// the ones only side A has are numbered after them, so no two rows of one map look the same
func PairLabels(a, b []string) map[string]string {
	// invoking SiblingLabels to number side B's names, its defined below
	out := SiblingLabels(b)
	n := len(out)
	// going through the names only side A has, sorted
	for _, s := range sortedUnique(a) {
		// checking if it doesnt look like a secret or side B has it, if so its done
		if !secretLabel(s) || slices.Contains(b, s) {
			continue
		}
		// checking if the map is there
		if out == nil {
			out = map[string]string{}
		}
		n++
		out[s] = standInFor(n)
	}
	return out
}

// sortedUnique gives back names sorted, each once, without changing names
func sortedUnique(names []string) []string {
	out := append([]string(nil), names...)
	slices.Sort(out)
	n := 0
	// keeping each name once
	for i, s := range out {
		if i == 0 || s != out[n-1] {
			out[n] = s
			n++
		}
	}
	return out[:n]
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// reads the manifests of snapshot resources, decoding each one only once, plus small helpers that make text safe for RESTORE.md and README.md

package kustomize

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// manifests decodes snapshot resources' manifests, each once, for the playbook's checks, callers must not change what of gives back
// a manifest that doesnt parse means the snapshot wasnt one an export wrote (snapshot.Build marshals every manifest)
type manifests struct {
	// each resource's decoded manifest, nil for one that doesnt parse
	decoded map[*snapshotv1alpha1.Resource]map[string]any
	// the first parse error, kept for writeRestore to give back
	err error
}

// of gives back r's manifest decoded, or nil if it doesnt parse
func (m *manifests) of(r *snapshotv1alpha1.Resource) map[string]any {
	// checking if r was decoded before, if so thats the answer
	if v, ok := m.decoded[r]; ok {
		return v
	}
	var v map[string]any
	// decoding the manifest, checking if it doesnt parse and its the first one, if so the error is kept
	if err := json.Unmarshal([]byte(r.ManifestJson), &v); err != nil && m.err == nil {
		m.err = fmt.Errorf("%s %s/%s: the snapshot's manifest does not parse: %w", r.Kind, r.Namespace, r.Name, err)
	}
	// checking if the cache isnt made yet, if so its made here, the zero manifests has none
	if m.decoded == nil {
		m.decoded = map[*snapshotv1alpha1.Resource]map[string]any{}
	}
	m.decoded[r] = v
	return v
}

// check records the error of r's manifest not parsing, as of would, without decoding and keeping it, for manifests only read to be checked
func (m *manifests) check(r *snapshotv1alpha1.Resource) {
	// checking if r was decoded before or an error is kept already, if so theres nothing to add
	if _, ok := m.decoded[r]; ok || m.err != nil {
		return
	}
	b := bytes.TrimLeft([]byte(r.ManifestJson), " \t\r\n")
	// checking if its valid json that decodes as a map, an object or null, if so of would keep no error
	if json.Valid(b) && (bytes.HasPrefix(b, []byte("{")) || bytes.Equal(bytes.TrimRight(b, " \t\r\n"), []byte("null"))) {
		return
	}
	// invoking of for the error it keeps, its defined above
	m.of(r)
}

// str gives back the string at path in a decoded manifest, or ""
func str(m map[string]any, path ...string) string {
	v, _, _ := unstructured.NestedString(m, path...)
	return v
}

// strSlice gives back the strings at path in a decoded manifest, or nil
func strSlice(m map[string]any, path ...string) []string {
	v, _, _ := unstructured.NestedStringSlice(m, path...)
	return v
}

// labels gives back a decoded manifest's labels
func labels(m map[string]any) map[string]string {
	v, _, _ := unstructured.NestedStringMap(m, "metadata", "labels")
	return v
}

// annotation gives back one annotation of a decoded manifest
func annotation(m map[string]any, key string) string {
	// invoking str to read it, its defined above
	return str(m, "metadata", "annotations", key)
}

// comment makes s safe after "#" on a command line, control and format characters become spaces
// a newline would end the comment and start a command, and a bidi or zero-width character would reorder or hide the rest of the line
func comment(s string) string {
	// mapping every rune of s, hidden ones to a space
	return strings.Map(func(r rune) rune {
		// invoking hidden to check if r is a control or format character or a line separator, if so it becomes a space, its defined in restore.go
		if hidden(r) {
			return ' '
		}
		return r
	}, s)
}

// cell makes s safe inside a code span in a markdown table cell
// no "|" ends the cell, no backtick ends the code span, no line break ends the row, no control character like ESC gets through
// a backslash before a | would escape the backslash that escapes the |, so x\| written as x\\| would end the cell, the backslashes before a | are doubled first
// GFM and remark split the row before they read the code span, a \\ or \| there keeps the cell going, then in the span only \| becomes |
// a \| in s shows one backslash too many on GitHub, which keeps \\| in the span, accepted so remark cant split the cell
func cell(s string) string {
	// invoking oneLine for the line breaks and control characters, its defined below
	return cellText(pipeEscapes.ReplaceAllString(oneLine(s), `${1}${1}|`))
}

// pipeEscapes matches a run of backslashes right before a |
var pipeEscapes = regexp.MustCompile(`(\\+)\|`)

// cellText makes s safe in a table cell outside a code span, with its backslashes escaped already, as mdEscaper does
// shellWord's private marks become spaces, so a value can't fake an escape note
func cellText(s string) string {
	return strings.NewReplacer("|", `\|`, "`", "'", "\uE001", " ", "\uE000", " ", "\uE002", " ", "\uE003", " ").Replace(oneLine(s))
}

// textCell makes s safe in a table cell or a line of prose outside a code span, cell's escapes and also markdown's link and HTML syntax, so a value from the snapshot never renders as a link, an image or HTML
// a word GFM would make a link of by itself, a web or email address, goes in a code span, where no renderer links it, escaping alone doesnt stop renderers that find them in the text after escapes
// hidden characters become spaces, comment is defined above
func textCell(s string) string {
	return textWord.ReplaceAllStringFunc(comment(s), func(w string) string {
		// checking if GFM could read the word as an address, if so its a code span, cell takes its backticks out so none ends the span
		if autolinked(w) {
			return "`" + cell(w) + "`"
		}
		// invoking cellText, mdEscaper escaped the backslashes already, so none before a | escapes it, its defined above
		return cellText(mdEscaper.Replace(w))
	})
}

// textPath is textCell for parts joined by /, like a namespace and a name, checked as one text, so two parts can't make an address between them, like https: and /evil.example/phish
func textPath(parts ...string) string {
	return textCell(strings.Join(parts, "/"))
}

// textWord matches a word of prose, a run of anything but ASCII spaces, which is where a GFM autolink ends
var textWord = regexp.MustCompile(`[^ \t\r\n\f\v]+`)

// autolinked reports if GFM, on GitHub or in remark, could make a link of w by itself, a web address (www. or a scheme with ://), an email address, or mailto: and xmpp:
func autolinked(w string) bool {
	lower := strings.ToLower(w)
	return strings.Contains(lower, "://") || strings.Contains(lower, "www.") || strings.Contains(lower, "@") ||
		strings.Contains(lower, "mailto:") || strings.Contains(lower, "xmpp:")
}

// mdEscaper backslash-escapes the ASCII punctuation markdown reads as a link, an image, HTML or an entity, an escaped [ starts no link or image
var mdEscaper = strings.NewReplacer(`\`, `\\`, "[", `\[`, "]", `\]`, "<", `\<`, ">", `\>`, "&", `\&`)

// oneLine gives s back on one line, a line break or tab as a space and any other control character, ESC among them, as U+FFFD
// so nothing read from the cluster ends a markdown line or reaches a terminal as an escape sequence
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		// checking if r is a line break or tab, if so it becomes a space
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		// checking if r is any other C0 or C1 control character or DEL, if so it becomes U+FFFD
		if unicode.IsControl(r) {
			return unicode.ReplacementChar
		}
		return r
	}, s)
}

// code puts s in a markdown code span outside a table, as it was read, on one line
// the span is fenced by one more backtick than s's longest run, so nothing in s ends it, and markdown links nothing inside it
func code(s string) string {
	// invoking oneLine for the line breaks and control characters, its defined above
	s = oneLine(s)
	longest, run := 0, 0
	// going through s to find its longest run of backticks
	for _, r := range s {
		run++
		// checking if r isnt a backtick, if so the run starts over
		if r != '`' {
			run = 0
		}
		longest = max(longest, run)
	}
	fence := strings.Repeat("`", longest+1)
	// checking if s starts or ends with a backtick or space, if so its padded, markdown takes one space off each side
	if s == "" || strings.ContainsAny(s[:1], "` ") || strings.ContainsAny(s[len(s)-1:], "` ") {
		s = " " + s + " "
	}
	return fence + s + fence
}

// prose makes s safe as plain markdown text, in a table cell or a list item, trimmed and on one line
// a backslash goes before each character that starts a link, an autolink, html, emphasis or a code span, or ends a cell
// and before what would start a heading, list or ordered list at the front
// an underscore inside a word starts nothing, so ops_viewer is left as it is, and a colon only links with // after it, so ops:viewer is too
func prose(s string) string {
	var b strings.Builder
	// invoking oneLine for the line breaks and control characters, its defined above, trimmed so no leading space makes a code block or nests a list
	rs := []rune(strings.TrimSpace(oneLine(s)))
	// counting the digits at the front, a "." or ")" right after them would start an ordered list
	digits := 0
	for digits < len(rs) && rs[digits] >= '0' && rs[digits] <= '9' {
		digits++
	}
	// going through s's runes to escape the ones that start markup
	for i, r := range rs {
		// checking if r is an underscore between two letters or digits, if so it stays as it is
		if r == '_' && i > 0 && i < len(rs)-1 && wordRune(rs[i-1]) && wordRune(rs[i+1]) {
			b.WriteRune(r)
			continue
		}
		// checking if r starts markup, ends a cell, starts an email or URL autolink, or starts a block at the front, if so a backslash goes before it
		if strings.ContainsRune("\\`*_[]<>|~!&@", r) ||
			(r == ':' && strings.HasPrefix(string(rs[i+1:]), "//")) ||
			(r == '.' && wwwBefore(rs, i)) ||
			(i == 0 && strings.ContainsRune("#+-=", r)) ||
			(i == digits && digits > 0 && (r == '.' || r == ')')) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// wwwBefore tells if the runes just before rs[i] are a "www" that starts a word, which markdown links with the "." after it
func wwwBefore(rs []rune, i int) bool {
	return i >= 3 && strings.EqualFold(string(rs[i-3:i]), "www") && (i == 3 || !wordRune(rs[i-4]))
}

// wordRune tells if r is a letter or digit
func wordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// replaces only the secret parts of a value of more than one line, like one password line in a 400-line grafana.ini, so the rest still diffs and reads as it was
// a value of one line, or one that cant be split safely, is replaced whole

package redact

import (
	"regexp"
	"strings"
)

// maxScrubs is the most replacements made in one line before the whole line is replaced
const maxScrubs = 8

// privateKeyBlock matches a PEM private key from its BEGIN line to its END line, which spans lines and is replaced as one
var privateKeyBlock = regexp.MustCompile(`-----BEGIN[ A-Z0-9]*PRIVATE KEY(?: BLOCK)?-----[\s\S]*?-----END[ A-Z0-9]*PRIVATE KEY(?: BLOCK)?-----`)

// scrub takes a value judge found a secret in and gives it back with the secret parts replaced with Placeholder
// a value of one line is replaced whole, a longer one line by line, keeping each line that holds no secret
// when the value still holds a secret once its lines are done, a secret that spans lines, its replaced whole
// a value that could hold a webhook URL is scrubbed by the narrow patterns first, then what they left by the current ones, so every line or value they replaced whole still is (narrowSet in patterns.go)
func scrub(s string) string {
	// checking if its one line, if so its replaced whole
	if !strings.Contains(s, "\n") {
		return Placeholder
	}
	// checking if it could hold a webhook URL, if so the narrow patterns scrub it first, invoking holdsHook and scrubIn, theyre defined below
	if holdsHook(s) {
		var first *scrubPass
		if s, first = scrubIn(narrowSet, s, nil); s == Placeholder {
			return s
		}
		// the current patterns scrub what the narrow ones left, not making again the checks they share on a line or value the narrow ones judged clean
		s, _ = scrubIn(currentSet, s, first)
		return s
	}
	s, _ = scrubIn(currentSet, s, nil)
	return s
}

// holdsHook tells if s holds hook once in lower case, as strings.Contains(strings.ToLower(s), "hook") does, without making the lower-case copy unless s is beyond ASCII
func holdsHook(s string) bool {
	ascii := true
	// going through each byte, looking for hook in any case
	for k := 0; k < len(s); k++ {
		c := s[k]
		// checking if its beyond ASCII, which lower case can turn into a letter of hook, like a Kelvin sign into k
		if c >= 0x80 {
			ascii = false
			continue
		}
		if (c == 'h' || c == 'H') && k+4 <= len(s) && strings.EqualFold(s[k:k+4], "hook") {
			return true
		}
	}
	// checking if its all ASCII, if so theres none, if not lower case decides
	return !ascii && strings.Contains(strings.ToLower(s), "hook")
}

// scrubPass is what one set's scrub found about the checks both sets share, for each of its lines once scrubbed and for the value they make
type scrubPass struct {
	known   []sharedVerdict
	out     string
	outKnow sharedVerdict
}

// scrubIn takes a set of patterns and a value of more than one line judge found a secret in, and gives it back with the secret lines scrubbed by them, or replaced whole
// prev is an earlier pass by the other set, a line or value the same as one it judged clean has its shared checks taken from it, nil when theres none
// it also gives back its own pass, for a later one
func scrubIn(ps *patternSet, s string, prev *scrubPass) (string, *scrubPass) {
	out := s
	// checking if it could hold a private key, every one starts with -----BEGIN, if so its replaced as one
	if strings.Contains(s, "-----BEGIN") {
		out = privateKeyBlock.ReplaceAllString(s, Placeholder)
	}
	lines := strings.Split(out, "\n")
	pass := &scrubPass{known: make([]sharedVerdict, len(lines))}
	// checking if the lines are the earlier pass's, if not what it found isnt used for them
	// they are when the value is the one it gave back and no private key was replaced in it, scrubbing a line never puts a line break in it, so the lines it joined split back the same
	if prev != nil && (out != s || s != prev.out || len(prev.known) != len(lines)) {
		prev.known = nil
	}
	// clean tells for each line if its known to assign no secret, and own if the set's own patterns, those it doesnt share, are known to find nothing in it, a line judged clean
	clean, own := make([]bool, len(lines)), make([]bool, len(lines))
	changed := false
	// buf holds the keywords each line holds, made once for all of them
	buf := make([]bool, len(allKeywords))
	// going through the lines, replacing the secret in each one that holds one
	for i, l := range lines {
		why := ""
		// checking if the earlier pass judged the same line clean, if so judgeKnown makes only this set's own checks, its defined in assign.go
		if prev != nil && prev.known != nil && prev.known[i] != sharedUnknown {
			why = judgeKnown(ps, l, prev.known[i], buf)
			clean[i] = why == "" && prev.known[i] == sharedClean
		} else {
			// invoking judgeShared to check the line on its own, its defined in assign.go
			why, pass.known[i] = judgeShared(ps, l, false, buf)
			clean[i] = pass.known[i] == sharedClean
		}
		own[i] = clean[i]
		if why != "" {
			// invoking scrubLine to replace the secret in the line, its defined below
			lines[i] = scrubLine(ps, l)
			changed = true
		}
	}
	// checking if a line was scrubbed, if not the lines join back into the same value
	if changed {
		out = strings.Join(lines, "\n")
	}
	why := ""
	// checking if the value is the one the earlier pass judged clean, if so only this set's own checks are made
	if prev != nil && prev.outKnow != sharedUnknown && prev.out == out {
		// checking if its the current set and none of its own patterns finds anything in a line, invoking ownNone, its defined below
		if ps.current && prev.outKnow == sharedClean && ownNone(ps, out, lines, own, buf) {
			// invoking judgeAfterAssign for the rest, its defined in assign.go
			why = judgeAfterAssign(ps, out)
		} else {
			why = judgeKnown(ps, out, prev.outKnow, buf)
		}
	} else {
		// invoking noAssignment to check if no line assigns a secret, if so neither does the value, its defined below
		why, pass.outKnow = judgeShared(ps, out, noAssignment(lines, clean), buf)
	}
	// checking if the value as a whole still holds a secret, if so its replaced whole
	if why != "" {
		return Placeholder, pass
	}
	pass.out = out
	return out, pass
}

// noAssignment takes the lines of a value, each with whether its known to assign no secret, and tells if the value they make assigns none, as assignedSecret would
// assignment matches within one line, so a value assigns a secret only where one of its lines does on its own, the other checks of a line only rule more out
func noAssignment(lines []string, clean []bool) bool {
	// going through the lines not known, invoking assignedSecret to check each, its defined in assign.go
	for i, l := range lines {
		if !clean[i] && assignedSecret(l) {
			return false
		}
	}
	return true
}

// ownNone takes the current set, a value, its lines and whether each is known to hold nothing its own patterns find, and tells if they find nothing in the value
// its own patterns are the webhook patterns, each match of them is within one line, and the webhook URL token patterns are searched run by run between spaces, so they find something in the value only where they do in a line
// a line beyond ASCII can match a pattern its keywords dont show, like hookſ for hooks, which the value's keywords could let run, so a value beyond ASCII isnt judged this way
func ownNone(ps *patternSet, s string, lines []string, own, buf []bool) bool {
	// checking if the set's own patterns are only those, if not a match could span lines
	if !ownWithinLines {
		return false
	}
	// checking if the value is beyond ASCII
	for k := 0; k < len(s); k++ {
		if s[k] >= 0x80 {
			return false
		}
	}
	// going through the lines not known, invoking matchSpanFrom to run the set's own patterns on each, its defined in patterns.go
	for i, l := range lines {
		if own[i] {
			continue
		}
		lower := strings.ToLower(l)
		if why, _, _ := matchSpanFrom(ps, l, lower, presentKeywordsInto(buf, lower), true); why != "" {
			return false
		}
	}
	return true
}

// ownWithinLines tells if the patterns the current set doesnt share are only the webhook patterns ownNone knows match within one line
var ownWithinLines = func() bool {
	// going through the places, checking the kind of each pattern not shared
	for i, p := range currentSet.patterns {
		if !sharedPatterns[i] && p.what != "a Slack webhook URL" && p.what != "a webhook URL token" {
			return false
		}
	}
	return true
}()

// scrubLine takes one line that holds a secret and gives it back with the secret replaced, the credential itself, an assigned value, or the whole line after its indent
func scrubLine(ps *patternSet, l string) string {
	cur := l
	// replacing each credential the patterns find, by its own span, up to maxScrubs of them
	for range maxScrubs {
		// invoking matchSpan to find a credential and where it is, its defined in patterns.go
		why, start, end := matchSpan(ps, cur)
		// checking if theres none left
		if why == "" {
			break
		}
		cur = cur[:start] + Placeholder + cur[end:]
	}
	// checking if the line is clean now and no password is left after a replaced one, invoking leftUserinfo, its defined below
	left := leftUserinfo(cur)
	if !left && judgeIn(ps, cur) == "" {
		return cur
	}
	// checking if the line assigns a value, like admin_password = x, if so only the value is replaced, keeping its quotes
	// a URL's scheme isnt a key, like the postgres of postgres://app%3A<password>%40db, so a line that starts with a URL is replaced whole
	if m := assignment.FindStringSubmatchIndex(cur); m != nil && m[4] >= 0 && m[5] > m[4] && !(cur[m[4]-1] == ':' && strings.HasPrefix(cur[m[4]:], "//")) {
		v := cur[m[4]:m[5]]
		start, end := m[4], m[5]
		// checking if the value is quoted, if so the quotes stay
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			start, end = start+1, end-1
		}
		candidate := cur[:start] + Placeholder + cur[end:]
		// checking if its code, if so only the plausible values it holds are replaced, like the default of os.environ.get("X", "<password>"), invoking readCode, its defined in code.go
		// a quoted value is read so only when its a template, like "${X:-<password>}"
		if r := readCode(cur[start:end]); r.code && (start == m[4] || strings.Contains(v, "${") || strings.Contains(v, "{{")) {
			candidate = cur
			for k := len(r.literals) - 1; k >= 0; k-- {
				l := r.literals[k]
				if lit := cur[start+l[0] : start+l[1]]; lit != Placeholder && plausibleLiteral(lit) {
					candidate = candidate[:start+l[0]] + Placeholder + candidate[start+l[1]:]
				}
			}
			// checking if that leaves the line clean, if not the value is replaced whole
			if candidate == cur || leftUserinfo(candidate) || judgeIn(ps, candidate) != "" {
				candidate = cur[:start] + Placeholder + cur[end:]
			}
		}
		// checking if thats enough to make the line clean
		if !leftUserinfo(candidate) && judgeIn(ps, candidate) == "" {
			return candidate
		}
	}
	indent := l[:len(l)-len(strings.TrimLeft(l, " \t"))]
	return indent + Placeholder
}

// leftUserinfo tells if a line holds a placeholder right before a URL's @, plain or encoded once or twice, with another @ after it in the same host, before a plain slash, ?, # or what ends the URL, or right before an encoded @ with another @ after it before the URL ends (urlEnd in patterns.go)
// thats a password holding an encoded @ that was replaced only to that @, like the -'0'<rest>@db after app%3ASETDRIFT_REDACTED%40, so the rest of the password is still there and the value is replaced whole
// the last @ of a URL is found once, so a line of many placeholders is gone through once
func leftUserinfo(l string) bool {
	// at is the last @ of the URL found last and end where it ends, so a placeholder before end is in it
	at, end := -1, -1
	// going through each placeholder
	for from := 0; ; {
		i := strings.Index(l[from:], Placeholder)
		if i < 0 {
			return false
		}
		k := from + i + len(Placeholder)
		from = k
		// checking if an @ follows it, if not its no URL's password
		n := atLen(l[k:])
		if n == 0 {
			continue
		}
		// checking if the @ is encoded and another @ follows before the URL ends, if so the password went on past a space, slash, quote or other stop to that @, like the ' mK2 in app%3ASETDRIFT_REDACTED%40ab' mK2@db
		// invoking lastAt to find the URL's last @ when the placeholder is past the URL found last, its defined in patterns.go
		if n > 1 {
			if k >= end {
				// invoking encodedWhole to check if its a URL encoded whole, which a space ends, its defined below
				at, end = lastAt(l, k, encodedWhole(l, max(end, 0), k))
			}
			if at > k {
				return true
			}
		}
		// going through the rest of the host, checking if it holds another @
		for k += n; k < len(l); k++ {
			c := l[k]
			if c == '/' || c == '?' || c == '#' || c == '"' || c == '<' || c == '>' || c == '`' || c == ' ' || c == '\t' {
				break
			}
			if atLen(l[k:]) > 0 {
				return true
			}
		}
	}
}

// encodedWhole tells if the URL a place is in is encoded whole, its :// written %3A%2F%2F or %253A%252F%252F in any case, looking back from the place to a space or a place before it
// like the next: https%3A%2F%2Fapp%3A<placeholder>%40db.acme.io%2Fshop and mail ops of a URL encoded whole, whose URL ends at the space
func encodedWhole(l string, from, k int) bool {
	// going back from the place, checking what starts the URL
	for j := k - 1; j >= from && !spaceByte(l[j]); j-- {
		switch {
		case strings.HasPrefix(l[j:], "://"):
			return false
		case l[j] == '%' && (len(l)-j >= 9 && strings.EqualFold(l[j:j+9], "%3A%2F%2F") || len(l)-j >= 15 && strings.EqualFold(l[j:j+15], "%253A%252F%252F")):
			return true
		}
	}
	return false
}

// atLen gives back the length of the @ a string starts with, plain, %40 or %2540 in any case, or 0 when it starts with none
func atLen(s string) int {
	switch {
	case strings.HasPrefix(s, "@"):
		return 1
	case len(s) >= 3 && s[0] == '%' && s[1:3] == "40":
		return 3
	case len(s) >= 5 && strings.EqualFold(s[:5], "%2540"):
		return 5
	}
	return 0
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

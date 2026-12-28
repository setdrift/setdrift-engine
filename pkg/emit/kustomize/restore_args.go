// checks every snapshot value a playbook passes to aws, az, gcloud, kubectl or helm, a value the tool could read as something else keeps its command out of the block, and the command is listed to run by hand
// aws reads a value starting with file:// or fileb:// as a file, or http:// and https:// as a page to fetch, az reads @path as a file, also after an = as in key=@path, a value starting with - is an option, [ or { parse as JSON or a list

package kustomize

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// refusedStart and refusedMark go before and after a value argWord refused, private-use runes block finds, so the command is left out and listed
// they count as hidden, so a value holding one is itself refused and written escaped, never read as a mark
const (
	refusedStart = '\uE002'
	refusedMark  = '\uE003'
)

// argPrefixes are the starts of a value a cloud CLI, kubectl or helm reads as something other than the value
var argPrefixes = []string{"-", "@", "[", "{", "file://", "fileb://", "http://", "https://"}

// argRefused reports if s cant be passed to a CLI as it is, it starts with an option, a file or a web address, JSON, or it has a hidden character
// url says a web address is what the flag takes, as for a helm repository, so http:// and https:// are kept
func argRefused(s string, url bool) bool {
	// checking if s cant go on one line, a line break or another hidden character, fitsLine is defined in restore.go
	if !fitsLine(s) {
		return true
	}
	lower := strings.ToLower(s)
	// aws takes spaces off before it looks for [ or {, Python's strip, which takes off a no-break or ideographic space too, so a prefix after any leading space counts
	trimmed := strings.TrimLeftFunc(lower, unicode.IsSpace)
	// az reads the text after an = as a file when it starts with @, as in api=@~/.azure/msal_token_cache.json, so an @ after any = is refused too
	for _, after := range strings.Split(lower, "=")[1:] {
		// checking if the text after this = starts with @, spaces aside, if so its refused
		if strings.HasPrefix(strings.TrimLeftFunc(after, unicode.IsSpace), "@") {
			return true
		}
	}
	// going through the prefixes a tool reads as something else
	for _, p := range argPrefixes {
		// checking if a web address is expected, if so its prefixes are fine
		if url && (p == "http://" || p == "https://") {
			continue
		}
		if strings.HasPrefix(lower, p) || strings.HasPrefix(trimmed, p) {
			return true
		}
	}
	return false
}

// listFlagArg is flagArg for a flag aws reads as a list, like create-tags' --resources, where a comma splits the value into two items and spaces around it are taken off
// a value with a comma or a leading or trailing space is refused, so vol-0aaa,i-0victim never tags the instance too
func listFlagArg(flag, value string) string {
	// checking if the value would be read as more than one item, or differently than written, if so its refused
	if strings.Contains(value, ",") || strings.TrimSpace(value) != value {
		return flag + "=" + refused(value)
	}
	return flagArg(flag, value)
}

// ebsVolumeID matches an EBS volume id, vol- and hex digits, the only form a handle the EBS commands use can have
var ebsVolumeID = regexp.MustCompile(`^vol-[0-9a-f]+$`)

// ebsFlagArg is flagArg for an EBS volume id, a handle that isnt one is refused, so the command is left out and listed
// list says the flag is a list, as create-tags' --resources is, listFlagArg is defined above
func ebsFlagArg(flag, id string, list bool) string {
	// checking if its not an EBS volume id, if so its refused
	if !ebsVolumeID.MatchString(id) {
		return flag + "=" + refused(id)
	}
	// checking if the flag is a list, if so its checked as one
	if list {
		return listFlagArg(flag, id)
	}
	return flagArg(flag, id)
}

// argWord gives back s quoted as one CLI argument, a positional or a flag's value, or marked as refused when argRefused refuses it
// block leaves a command with a refused value out of its block and lists it to run by hand
func argWord(s string) string {
	// checking if s is refused, if so its marked
	if argRefused(s, false) {
		return refused(s)
	}
	return shellWord(s)
}

// urlWord is argWord for a flag that takes a web address, like helm's --repo
func urlWord(s string) string {
	// checking if s is refused, if so its marked
	if argRefused(s, true) {
		return refused(s)
	}
	return shellWord(s)
}

// flagArg gives back --flag=value, the one-word form, with value checked by argWord
// the one-word form keeps a value from ever being read as the next option
func flagArg(flag, value string) string {
	return flag + "=" + argWord(value)
}

// partWord quotes s for the end of a word that starts with a prefix of the playbook's, like crd/, where only a hidden character can make it read as something else
func partWord(s string) string {
	// checking if s cant go on one line, if so its refused
	if !fitsLine(s) {
		return refused(s)
	}
	return shellWord(s)
}

// refused gives back s between the refusal marks, written with its hidden characters escaped, so no mark inside it is real
func refused(s string) string {
	return string(refusedStart) + shown(s) + string(refusedMark)
}

// shown gives back s as a reader can see it, as it is when fitsLine takes it, otherwise with each hidden rune and backslash written as an escape (\n, \u202e, \\) and broken UTF-8 as \xHH
func shown(s string) string {
	// checking if s can be shown as it is
	if fitsLine(s) {
		return s
	}
	var b strings.Builder
	// going through s rune by rune, escaping broken UTF-8, backslashes and hidden runes
	for i := 0; i < len(s); {
		r, w := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && w == 1:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case r == '\\':
			b.WriteString(`\\`)
		case hidden(r):
			// strconv.QuoteRune writes it as an escape in single quotes, which are taken off
			q := strings.Trim(strconv.QuoteRune(r), "'")
			// checking if QuoteRune left it as it is, as it does for a variation selector, which it counts as printable, if so its written as a code point escape
			if !strings.HasPrefix(q, `\`) {
				q = fmt.Sprintf(`\u%04x`, r)
				if r > 0xFFFF {
					q = fmt.Sprintf(`\U%08x`, r)
				}
			}
			b.WriteString(q)
		default:
			b.WriteRune(r)
		}
		i += w
	}
	return b.String()
}

// hasRefused reports if s holds a value argWord refused
func hasRefused(s string) bool {
	return strings.ContainsRune(s, refusedStart)
}

// byHand is a command left out for a refused value, as the reader sees it, its comment lines as a label, its other lines with '<value N>' for each refused value, and the values
type byHand struct {
	label    string
	commands []string
	values   []string
}

// continued matches a backslash that ends a line and the next line's indent, where a command goes on in the next line
var continued = regexp.MustCompile(`\\\n[ \t]*`)

// takeRefused gives back cmd's comment lines, its other lines with each refused value as '<value N>', and the values, as written by shown
func takeRefused(cmd string) byHand {
	var h byHand
	var labels []string
	// going through the lines, a line ending in a backslash goes on in the next
	// every line is listed, not only those with a refused value, the lines of one command depend on each other, like SNAP=$(cat ...) before the create and the perl swap after it
	for _, l := range strings.Split(continued.ReplaceAllString(cmd, " "), "\n") {
		// taking off shellWord's marks, the escapes stay
		l, _ = unmark(l)
		l = strings.TrimSpace(l)
		// checking if its a comment line, if so it labels the command
		if strings.HasPrefix(l, "#") {
			labels = append(labels, strings.TrimSpace(strings.TrimPrefix(l, "#")))
			continue
		}
		// checking if the line is empty, if so theres nothing to list
		if l == "" {
			continue
		}
		var b strings.Builder
		// going through the refused values, each from its start mark to its end mark
		for rest := l; ; {
			before, after, ok := strings.Cut(rest, string(refusedStart))
			b.WriteString(before)
			// checking if theres no value left
			if !ok {
				break
			}
			value, next, _ := strings.Cut(after, string(refusedMark))
			h.values = append(h.values, value)
			// the placeholder is quoted, so pasted unfilled its never read as a redirection, -n <value 1> get svc would write a file named get
			fmt.Fprintf(&b, "'<value %d>'", len(h.values))
			rest = next
		}
		h.commands = append(h.commands, b.String())
	}
	h.label = strings.Join(labels, ", ")
	return h
}

// byHandNote gives back the list of commands left out for a refused value, empty when there are none
func byHandNote(cmds []byHand) string {
	// checking if no command was left out
	if len(cmds) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Left out to run by hand: a value from the snapshot starts with `-`, `@`,\n" +
		"`[`, `{`, a file or web address, has a hidden character, a comma or space\n" +
		"that splits a list, or isn't an EBS volume ID (`vol-` and hex), which the\n" +
		"command could read as an option, a file to send, a page to fetch or another\n" +
		"item. Check each on the source and run it with the real value:\n\n")
	// writing each command and its values as code spans, codeSpan is defined in restore_controllers.go
	for _, c := range cmds {
		spans := make([]string, len(c.commands))
		for i, l := range c.commands {
			spans[i] = codeSpan(l)
		}
		vals := make([]string, len(c.values))
		for i, v := range c.values {
			vals[i] = fmt.Sprintf("value %d %s", i+1, codeSpan(v))
		}
		label := ""
		// checking if the command had a comment, if so it names what the command is for, as a code span since it can come from the snapshot
		if c.label != "" {
			label = codeSpan(c.label) + ": "
		}
		fmt.Fprintf(&b, "- %s%s, with %s\n", label, strings.Join(spans, " then "), strings.Join(vals, ", "))
	}
	b.WriteString("\n")
	return b.String()
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

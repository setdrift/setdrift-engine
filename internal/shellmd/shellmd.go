// quotes and checks snapshot values for the commands and prose of a RESTORE.md, the export's and the translation's
// a value a CLI could read as an option, a file or a web address is refused, so its command is left out of the block and listed to run by hand
// aws reads a value starting with file:// or fileb:// as a file, or http:// and https:// as a page to fetch, az reads @path as a file, also after an = as in key=@path, a value starting with - is an option, [ or { parse as JSON or a list

// Package shellmd quotes and checks the snapshot values a RESTORE.md puts in commands and prose
package shellmd

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// Block gives back lines as one fenced block of lang, followed by the notes it needs
// its fence is longer than any fence a line starts with, a value from a crafted snapshot can hold a line break and one, which would end the block early
// when a line has a word ShellWord escaped, EscapeNote follows the block, so the reader knows the command needs the real value
// a line with a value ArgWord refused is left out, and listed after the block by ByHandNote to run by hand
// each of lines is one command, with its lines joined by line breaks when they depend on each other, so a command is never left out with the ones that need it kept
func Block(lang string, lines []string) string {
	return BlockWhy(lang, lines, ByHandWhy)
}

// BlockWhy is Block with why leading the list of commands left out, for a playbook whose commands refuse more than ArgWord does, like kustomize's EBS volume IDs
func BlockWhy(lang string, lines []string, why string) string {
	var kept []string
	var left []ByHand
	// going through the commands, leaving out those with a refused value
	for _, l := range lines {
		// checking if the command has a refused value, if so its listed instead
		if HasRefused(l) {
			left = append(left, TakeRefused(l))
			continue
		}
		kept = append(kept, l)
	}
	// checking if no command is left, if so theres no block, only the list
	if len(kept) == 0 {
		return ByHandNote(left, why)
	}
	// invoking Unmark to take off ShellWord's marks, its defined below
	body, escaped := Unmark(strings.Join(kept, "\n"))
	fence := "```"
	// going through the lines for one that starts with a fence as long
	for _, l := range strings.Split(body, "\n") {
		l = strings.TrimLeft(l, " ")
		// checking if its backticks run is as long as the fence, if so the fence takes one more
		if n := len(l) - len(strings.TrimLeft(l, "`")); n >= len(fence) {
			fence = strings.Repeat("`", n+1)
		}
	}
	return fmt.Sprintf("%s%s\n%s\n%s\n\n", fence, lang, body, fence) + EscapeNote(escaped) + ByHandNote(left, why)
}

// Clean takes off any mark of ShellWord's that reached the text outside a block, and makes a refused value there a placeholder, it has nowhere to be listed, none should reach here
func Clean(s string) string {
	out, _ := Unmark(s)
	// going through the refused values left, each from its start mark to its end mark
	for HasRefused(out) {
		before, after, _ := strings.Cut(out, string(RefusedStart))
		_, rest, _ := strings.Cut(after, string(RefusedMark))
		out = before + "<value>" + rest
	}
	return out
}

// EscapeNote gives back the note that follows a block or table with words ShellWord escaped, naming each, empty when there are none
// the escapes look like part of the value but the command takes them as they are, and only the words named have them, a backslash in any other word is real
func EscapeNote(words []string) string {
	// checking if no word was escaped, if so theres no note
	if len(words) == 0 {
		return ""
	}
	spans := make([]string, len(words))
	// writing each word as a code span, CodeSpan is defined below
	for i, w := range words {
		spans[i] = CodeSpan(w)
	}
	// checking if its one word, if so the note speaks of one value
	if len(words) == 1 {
		return "This value has a line break or another hidden character, so it's shown\n" +
			"escaped (`\\n`, `\\u202e`, and `\\\\` for a backslash): " + spans[0] + ".\n" +
			"Put in the real value before running it.\n\n"
	}
	return "These values have a line break or another hidden character, so they're\n" +
		"shown escaped (`\\n`, `\\u202e`, and `\\\\` for a backslash): " + strings.Join(spans, ", ") + ".\n" +
		"Put in the real values before running them.\n\n"
}

// FitsLine reports if s can be shown on a command line as it is
// it has no line break, which would make a line copied alone run something else, no other control character, no invisible format character (bidi, zero-width) that reorders or hides text, and no broken UTF-8
func FitsLine(s string) bool {
	// invoking Hidden for each rune, its defined below
	return utf8.ValidString(s) && strings.IndexFunc(s, Hidden) < 0
}

// Hidden reports if r is a rune a reader can't see as written, a control character, a format character (bidi, zero-width), a line or paragraph separator, a blank letter, or any other default ignorable code point (variation selectors, the combining grapheme joiner, tags)
// EscapedStart and EscapedMark count as hidden, so a value that holds one is escaped and never reads as ShellWord's mark
func Hidden(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point) ||
		slices.Contains(blank, r) || r == EscapedStart || r == EscapedMark || r == RefusedStart || r == RefusedMark
}

// blank holds the runes that are letters or symbols but show as nothing, the Hangul fillers and the blank Braille pattern
var blank = []rune{'\u115F', '\u1160', '\u2800', '\u3164', '\uFFA0'}

// EscapedStart and EscapedMark go before and after each word ShellWord escaped, private-use runes that block and render take off again
const (
	EscapedStart = '\uE001'
	EscapedMark  = '\uE000'
)

// Unmark gives back s without ShellWord's marks, and the words they were around, each once, in the order they first appear
func Unmark(s string) (string, []string) {
	// checking if s has no mark, if so it stays as it is
	if !strings.ContainsRune(s, EscapedMark) {
		return s, nil
	}
	var words []string
	// going through the marked words, each from its start mark to its end mark
	for rest := s; ; {
		_, after, ok := strings.Cut(rest, string(EscapedStart))
		// checking if theres no word left, if so the words are all found
		if !ok {
			break
		}
		word, next, ok := strings.Cut(after, string(EscapedMark))
		// checking if the word has no end mark, if so its not one of ShellWord's
		if !ok {
			break
		}
		// checking if the word is new, if so its kept
		if !slices.Contains(words, word) {
			words = append(words, word)
		}
		rest = next
	}
	return strings.NewReplacer(string(EscapedStart), "", string(EscapedMark), "").Replace(s), words
}

// ShellWord quotes s as one shell word, text.ShellQuote is defined in internal/text/text.go
// a value from the snapshot that FitsLine refuses has each hidden rune and each backslash written as an escape (\n, \u202e, \\), so the command stays on one line, shows what is odd about it, and a real backslash before an n never reads as a line break
// an escaped word is between EscapedStart and EscapedMark, which Block takes off when it adds EscapeNote
func ShellWord(s string) string {
	// checking if s can be shown as it is, if so its only quoted, text.ShellQuote quotes a word starting with = too
	if FitsLine(s) {
		return text.ShellQuote(s)
	}
	// invoking Shown for s with its hidden runes and backslashes escaped, its defined below
	return string(EscapedStart) + text.ShellQuote(Shown(s)) + string(EscapedMark)
}

// RefusedStart and RefusedMark go before and after a value ArgWord refused, private-use runes Block finds, so the command is left out and listed
// they count as hidden, so a value holding one is itself refused and written escaped, never read as a mark
const (
	RefusedStart = '\uE002'
	RefusedMark  = '\uE003'
)

// ArgPrefixes are the starts of a value a cloud CLI, kubectl or helm reads as something other than the value
var ArgPrefixes = []string{"-", "@", "[", "{", "file://", "fileb://", "http://", "https://"}

// ArgRefused reports if s cant be passed to a CLI as it is, it starts with an option, a file or a web address, JSON, or it has a hidden character
// url says a web address is what the flag takes, as for a helm repository, so http:// and https:// are kept
func ArgRefused(s string, url bool) bool {
	// checking if s cant go on one line, a line break or another hidden character, FitsLine is defined above
	if !FitsLine(s) {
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
	for _, p := range ArgPrefixes {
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

// ListFlagArg is FlagArg for a flag aws reads as a list, like create-tags' --resources, where a comma splits the value into two items and spaces around it are taken off
// a value with a comma or a leading or trailing space is refused, so vol-0aaa,i-0victim never tags the instance too
func ListFlagArg(flag, value string) string {
	// checking if the value would be read as more than one item, or differently than written, if so its refused
	if strings.Contains(value, ",") || strings.TrimSpace(value) != value {
		return flag + "=" + Refused(value)
	}
	return FlagArg(flag, value)
}

// ArgWord gives back s quoted as one CLI argument, a positional or a flag's value, or marked as refused when ArgRefused refuses it
// Block leaves a command with a refused value out of its block and lists it to run by hand
func ArgWord(s string) string {
	// checking if s is refused, if so its marked
	if ArgRefused(s, false) {
		return Refused(s)
	}
	return ShellWord(s)
}

// URLWord is ArgWord for a flag that takes a web address, like helm's --repo
func URLWord(s string) string {
	// checking if s is refused, if so its marked
	if ArgRefused(s, true) {
		return Refused(s)
	}
	return ShellWord(s)
}

// FlagArg gives back --flag=value, the one-word form, with value checked by ArgWord
// the one-word form keeps a value from ever being read as the next option
func FlagArg(flag, value string) string {
	return flag + "=" + ArgWord(value)
}

// PartWord quotes s for the end of a word that starts with a prefix of the playbook's, like crd/, where only a hidden character can make it read as something else
func PartWord(s string) string {
	// checking if s cant go on one line, if so its refused
	if !FitsLine(s) {
		return Refused(s)
	}
	return ShellWord(s)
}

// Refused gives back s between the refusal marks, written with its hidden characters escaped, so no mark inside it is real
func Refused(s string) string {
	return string(RefusedStart) + Shown(s) + string(RefusedMark)
}

// Shown gives back s as a reader can see it, as it is when FitsLine takes it, otherwise with each hidden rune and backslash written as an escape (\n, \u202e, \\) and broken UTF-8 as \xHH
func Shown(s string) string {
	// checking if s can be shown as it is
	if FitsLine(s) {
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
		case Hidden(r):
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

// HasRefused reports if s holds a value ArgWord refused
func HasRefused(s string) bool {
	return strings.ContainsRune(s, RefusedStart)
}

// ByHand is a command left out for a refused value, as the reader sees it, its comment lines as a label, its other lines with '<value N>' for each refused value, and the values
type ByHand struct {
	Label    string
	Commands []string
	Values   []string
}

// continued matches a backslash that ends a line and the next line's indent, where a command goes on in the next line
var continued = regexp.MustCompile(`\\\n[ \t]*`)

// TakeRefused gives back cmd's comment lines, its other lines with each refused value as '<value N>', and the values, as written by shown
func TakeRefused(cmd string) ByHand {
	var h ByHand
	var labels []string
	// going through the lines, a line ending in a backslash goes on in the next
	// every line is listed, not only those with a refused value, the lines of one command depend on each other, like SNAP=$(cat ...) before the create and the perl swap after it
	for _, l := range strings.Split(continued.ReplaceAllString(cmd, " "), "\n") {
		// taking off ShellWord's marks, the escapes stay
		l, _ = Unmark(l)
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
			before, after, ok := strings.Cut(rest, string(RefusedStart))
			b.WriteString(before)
			// checking if theres no value left
			if !ok {
				break
			}
			value, next, _ := strings.Cut(after, string(RefusedMark))
			h.Values = append(h.Values, value)
			// the placeholder is quoted, so pasted unfilled its never read as a redirection, -n <value 1> get svc would write a file named get
			fmt.Fprintf(&b, "'<value %d>'", len(h.Values))
			rest = next
		}
		h.Commands = append(h.Commands, b.String())
	}
	h.Label = strings.Join(labels, ", ")
	return h
}

// ByHandWhy leads the list of commands left out, for the values ArgWord, URLWord and ListFlagArg refuse
const ByHandWhy = "Left out to run by hand: a value from the snapshot starts with `-`, `@`,\n" +
	"`[`, `{`, a file or web address, has a hidden character, or a comma or space\n" +
	"that splits a list, which the command could read as an option, a file to\n" +
	"send, a page to fetch or another item. Check each on the source and run it\n" +
	"with the real value:\n\n"

// ByHandNote gives back the list of commands left out for a refused value, led by why, empty when there are none
func ByHandNote(cmds []ByHand, why string) string {
	// checking if no command was left out
	if len(cmds) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(why)
	// writing each command and its values as code spans, CodeSpan is defined below
	for _, c := range cmds {
		spans := make([]string, len(c.Commands))
		for i, l := range c.Commands {
			spans[i] = CodeSpan(l)
		}
		vals := make([]string, len(c.Values))
		for i, v := range c.Values {
			vals[i] = fmt.Sprintf("value %d %s", i+1, CodeSpan(v))
		}
		label := ""
		// checking if the command had a comment, if so it names what the command is for, as a code span since it can come from the snapshot
		if c.Label != "" {
			label = CodeSpan(c.Label) + ": "
		}
		fmt.Fprintf(&b, "- %s%s, with %s\n", label, strings.Join(spans, " then "), strings.Join(vals, ", "))
	}
	b.WriteString("\n")
	return b.String()
}

// Comment makes s safe after "#" on a command line, control and format characters become spaces
// a newline would end the comment and start a command, and a bidi or zero-width character would reorder or hide the rest of the line
func Comment(s string) string {
	// mapping every rune of s, hidden ones to a space
	return strings.Map(func(r rune) rune {
		// invoking Hidden to check if r is a control or format character or a line separator, if so it becomes a space, its defined above
		if Hidden(r) {
			return ' '
		}
		return r
	}, s)
}

// Cell makes s safe inside a code span in a markdown table cell
// no "|" ends the cell, no backtick ends the code span, no line break ends the row, no control character like ESC gets through
// a backslash before a | would escape the backslash that escapes the |, so x\| written as x\\| would end the cell, the backslashes before a | are doubled first
// GFM and remark split the row before they read the code span, a \\ or \| there keeps the cell going, then in the span only \| becomes |
// a \| in s shows one backslash too many on GitHub, which keeps \\| in the span, accepted so remark cant split the cell
func Cell(s string) string {
	// invoking OneLine for the line breaks and control characters, its defined below
	return CellText(pipeEscapes.ReplaceAllString(OneLine(s), `${1}${1}|`))
}

// pipeEscapes matches a run of backslashes right before a |
var pipeEscapes = regexp.MustCompile(`(\\+)\|`)

// CellText makes s safe in a table cell outside a code span, with its backslashes escaped already, as MDEscaper does
// ShellWord's private marks become spaces, so a value can't fake an escape note
func CellText(s string) string {
	return strings.NewReplacer("|", `\|`, "`", "'", "\uE001", " ", "\uE000", " ", "\uE002", " ", "\uE003", " ").Replace(OneLine(s))
}

// registering TextCell with redact, so a KeyHider hides a key in the form a table cell shows it, redact.KeyForms is defined in pkg/redact/keyhider.go
func init() { redact.KeyForms = append(redact.KeyForms, TextCell) }

// TextCell makes s safe in a table cell or a line of prose outside a code span, cell's escapes and also markdown's link and HTML syntax, so a value from the snapshot never renders as a link, an image or HTML
// a word GFM would make a link of by itself, a web or email address, goes in a code span, where no renderer links it, escaping alone doesnt stop renderers that find them in the text after escapes
// hidden characters become spaces, Comment is defined above
func TextCell(s string) string {
	return textWord.ReplaceAllStringFunc(Comment(s), func(w string) string {
		// checking if GFM could read the word as an address, if so its a code span, cell takes its backticks out so none ends the span
		if Autolinked(w) {
			return "`" + Cell(w) + "`"
		}
		// invoking CellText, MDEscaper escaped the backslashes already, so none before a | escapes it, its defined above
		return CellText(MDEscaper.Replace(w))
	})
}

// Prose makes s safe as a line of prose that keeps the code spans written in it, like a README note naming `--enable-acns`, TextCell on the text between them
// a span is a run of backticks closed by a run as long, as CommonMark reads it, its text is shown as written and renders as nothing else, a run with no close is text
// backslashes in the text are doubled by TextCell, so none escapes a backtick and the spans found here are the spans a renderer finds
// a value from the snapshot with backticks can only make a span of its own, or of the text up to the next backtick, which renders as code, never a link or HTML
func Prose(s string) string {
	// invoking Comment and OneLine so no hidden character, control character or line break gets in, theyre defined in this file
	s = OneLine(Comment(s))
	var b strings.Builder
	// write adds a piece, a space before it when it starts with a backtick right after one, so TextCell's span around an address never joins a kept span's run into a longer one, which would pair the spans differently
	write := func(piece string) {
		if strings.HasSuffix(b.String(), "`") && strings.HasPrefix(piece, "`") {
			b.WriteString(" ")
		}
		b.WriteString(piece)
	}
	// going through s, from each run of backticks to the run that closes it
	for s != "" {
		i := strings.IndexByte(s, '`')
		// checking if theres no backtick left, if so the rest is text
		if i < 0 {
			write(TextCell(s))
			break
		}
		n := len(s[i:]) - len(strings.TrimLeft(s[i:], "`"))
		end := closingRun(s[i+n:], n)
		// checking if the run isnt closed, if so its backticks are text, which TextCell writes as quotes
		if end < 0 {
			write(TextCell(s[:i+n]))
			s = s[i+n:]
			continue
		}
		end += i + n
		write(TextCell(s[:i]))
		write(s[i : end+n])
		s = s[end+n:]
	}
	return b.String()
}

// closingRun gives back where in s a run of exactly n backticks starts, -1 when there's none
func closingRun(s string, n int) int {
	for j := 0; j < len(s); {
		k := strings.IndexByte(s[j:], '`')
		// checking if theres no backtick left
		if k < 0 {
			return -1
		}
		k += j
		m := len(s[k:]) - len(strings.TrimLeft(s[k:], "`"))
		// checking if the run is exactly n long, if so it closes the span
		if m == n {
			return k
		}
		j = k + m
	}
	return -1
}

// TextPath is TextCell for parts joined by /, like a namespace and a name, checked as one text, so two parts can't make an address between them, like https: and /evil.example/phish
func TextPath(parts ...string) string {
	return TextCell(strings.Join(parts, "/"))
}

// textWord matches a word of prose, a run of anything but ASCII spaces, which is where a GFM autolink ends
var textWord = regexp.MustCompile(`[^ \t\r\n\f\v]+`)

// Autolinked reports if GFM, on GitHub or in remark, could make a link of w by itself, a web address (www. or a scheme with ://), an email address, or mailto: and xmpp:
func Autolinked(w string) bool {
	lower := strings.ToLower(w)
	return strings.Contains(lower, "://") || strings.Contains(lower, "www.") || strings.Contains(lower, "@") ||
		strings.Contains(lower, "mailto:") || strings.Contains(lower, "xmpp:")
}

// MDEscaper backslash-escapes the ASCII punctuation markdown reads as a link, an image, HTML or an entity, an escaped [ starts no link or image
var MDEscaper = strings.NewReplacer(`\`, `\\`, "[", `\[`, "]", `\]`, "<", `\<`, ">", `\>`, "&", `\&`)

// OneLine gives s back on one line, a line break or tab as a space and any other control character, ESC among them, as U+FFFD
// so nothing read from the cluster ends a markdown line or reaches a terminal as an escape sequence
func OneLine(s string) string {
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

// InlineCode gives back s as a markdown code span nothing in s can end, so a value from the snapshot reads as text, never a link, HTML or a code fence
// its fence is a run of backticks longer than any run in s, and Comment turns line breaks, other control characters and bidi or zero-width characters into spaces, its defined above
// TODO merge with code() in pkg/emit/kustomize/manifest.go once #469 lands
func InlineCode(s string) string {
	// invoking CodeSpan on s with its hidden characters made spaces, Comment is defined above
	return CodeSpan(Comment(s))
}

// CodeSpan gives back s, on one line already, as a markdown code span nothing in s can end, its backticks kept as they are
// a command copied out of it, rendered or raw, is the command as written
func CodeSpan(s string) string {
	// checking if theres nothing to show, if so theres no span
	if s == "" {
		return s
	}
	longest, run := 0, 0
	// finding the longest run of backticks in s
	for _, r := range s {
		run++
		if r != '`' {
			run = 0
		}
		longest = max(longest, run)
	}
	fence := strings.Repeat("`", longest+1)
	// checking if s starts or ends with a backtick, or with a space at both ends, if so a space pads each side, which markdown takes off again
	if strings.HasPrefix(s, "`") || strings.HasSuffix(s, "`") || (strings.HasPrefix(s, " ") && strings.HasSuffix(s, " ") && strings.Trim(s, " ") != "") {
		s = " " + s + " "
	}
	return fence + s + fence
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

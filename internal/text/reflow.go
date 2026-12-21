// reflows the prose paragraphs of generated Markdown, so a sentence with a name or a count in it doesn't break its line at an odd place

package text

import "strings"

// ReadmeWidth is how wide the generated READMEs' prose lines are
const ReadmeWidth = 80

// Reflow takes Markdown and gives back its prose paragraphs refilled to width, each line as full as its words allow
// headings, tables, lists, block quotes, indented and fenced code, and lines ending in a hard break are left as they are, so what renders doesn't change
func Reflow(md string, width int) string {
	lines := strings.Split(md, "\n")
	var out, para []string
	fenced := false
	// flush writes the paragraph collected so far, refilled
	flush := func() {
		if len(para) > 0 {
			out = append(out, fill(strings.Fields(strings.Join(para, " ")), width)...)
			para = nil
		}
	}
	for i, l := range lines {
		// checking if its a fence, if so it opens or closes a code block, which stays as it is
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			flush()
			fenced = !fenced
			out = append(out, l)
			continue
		}
		// checking if the line is prose that can join a paragraph
		// a line after a list item, indented, continues the item and stays with it
		if !fenced && prose(l) && !(len(para) == 0 && i > 0 && continues(lines[i-1], l)) {
			para = append(para, l)
			continue
		}
		flush()
		out = append(out, l)
	}
	flush()
	return strings.Join(out, "\n")
}

// prose tells if a line is plain text in a paragraph, not blank, a heading, a table row, a list item, a quote, code or a hard break
func prose(l string) bool {
	t := strings.TrimSpace(l)
	switch {
	case t == "", strings.HasPrefix(l, "    "), strings.HasPrefix(l, "\t"), strings.HasSuffix(l, "  "):
		return false
	case strings.HasPrefix(t, "#"), strings.HasPrefix(t, "|"), strings.HasPrefix(t, ">"), strings.HasPrefix(t, "<"):
		return false
	case strings.HasPrefix(t, "- "), strings.HasPrefix(t, "* "), strings.HasPrefix(t, "+ "):
		return false
	}
	// checking if it starts like a numbered item, digits then ". "
	n := 0
	for n < len(t) && t[n] >= '0' && t[n] <= '9' {
		n++
	}
	return n == 0 || !strings.HasPrefix(t[n:], ". ")
}

// continues tells if a line carries on the one before it outside a paragraph, a list item's indented next line or a line after a hard break
func continues(prev, l string) bool {
	return (strings.HasPrefix(l, " ") && strings.TrimSpace(prev) != "" && !prose(prev)) || strings.HasSuffix(prev, "  ")
}

// fill lays words out in lines no wider than width, a word longer than width gets a line of its own
func fill(words []string, width int) []string {
	var out []string
	line := ""
	for _, w := range words {
		// checking if the word fits on the line, if not the line is done
		if line != "" && len(line)+1+len(w) > width {
			out = append(out, line)
			line = ""
		}
		if line == "" {
			line = w
		} else {
			line += " " + w
		}
	}
	if line != "" {
		out = append(out, line)
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

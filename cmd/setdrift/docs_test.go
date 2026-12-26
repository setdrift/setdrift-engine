// tests that docs/cli/commands has a page for every command and that each page matches it, every flag with its type, default and relations, every example a command line that parses
// make docs runs TestCommandPagesFlags with -update, which writes what can be written from the code, a page for a new command, a section for a new flag, a changed type line
// it marks the rest to write by hand with <!-- write this -->

package main

import (
	"bufio"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// update is the -update flag, it has the test write the pages before checking them
var update = flag.Bool("update", false, "write the command pages' sections for new flags, their type lines, and pages for new commands")

// stub marks a part of a page left to write by hand, the test fails while any is left
const stub = "<!-- write this -->"

// pagesDir is where the command pages live, from this package's folder
var pagesDir = filepath.Join("..", "..", "docs", "cli", "commands")

// flagHeading matches a flag section's heading, ### for a flag or #### for one under another, with its name and any shorthand
var flagHeading = regexp.MustCompile("^(###|####) `(--[a-z0-9-]+)`(?:, `-([a-z])`)?$")

// documented gives back every command that gets a page, walking the command tree with completion added the way cobra adds it
// help, hidden commands and completion's own subcommands get no page
func documented() []*cobra.Command {
	var out []*cobra.Command
	// walk takes a command and adds its subcommands, then theirs
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		for _, sub := range c.Commands() {
			// checking if its hidden, help or under completion, if so it gets no page
			if sub.Hidden || sub.Name() == "help" || c.Name() == "completion" {
				continue
			}
			out = append(out, sub)
			walk(sub)
		}
	}
	root := newRootCmd()
	root.InitDefaultCompletionCmd()
	walk(root)
	// adding the help flag to each now, so its among the flags the page lists
	for _, c := range out {
		c.InitDefaultHelpFlag()
	}
	return out
}

// pageName takes a command and gives back its page's file name, its path without setdrift joined by dashes, like snapshot-json.md
func pageName(c *cobra.Command) string {
	return strings.Join(strings.Fields(c.CommandPath())[1:], "-") + ".md"
}

// flagType takes a flag and gives back the word its type line uses for its type, the pflag type name when theres no plainer word
func flagType(f *pflag.Flag) string {
	// checking which pflag type it is
	switch f.Value.Type() {
	case "string":
		return "text"
	case "stringSlice", "stringArray":
		return "list"
	case "bool":
		return "on/off"
	case "int", "int32", "int64", "float64":
		return "number"
	}
	return f.Value.Type()
}

// flagDefault takes a flag and gives back its default as the type line shows it, none, off, on, or the value as code
func flagDefault(f *pflag.Flag) string {
	// checking if the default is empty or a bool, if so its said in words
	switch f.DefValue {
	case "", "[]":
		return "none"
	case "false":
		return "off"
	case "true":
		return "on"
	}
	return "`" + f.DefValue + "`"
}

// parentOf takes a flag and gives back the flag it belongs under, set by flagrules.go, or "" when its a top-level flag
func parentOf(f *pflag.Flag) string {
	// checking if the flag names exactly one parent
	if p := f.Annotations[parentKey]; len(p) == 1 {
		return p[0]
	}
	return ""
}

// typeLine takes a flag and gives back the italic line under its heading, its type, its default or required, and its relations to other flags
// the relations come from the annotations flagrules.go sets
func typeLine(f *pflag.Flag) string {
	line := "*" + flagType(f) + " · default " + flagDefault(f)
	// checking if the flag is required, if so that replaces the default
	if len(f.Annotations[cobra.BashCompOneRequiredFlag]) > 0 {
		line = "*" + flagType(f) + " · required"
	}
	// checking if it only works with its parent
	if len(f.Annotations[needsParentKey]) > 0 {
		line += " · needs `--" + parentOf(f) + "`"
	}
	// checking if it turns its parent on
	if len(f.Annotations[impliesParentKey]) > 0 {
		line += " · turns on `--" + parentOf(f) + "`"
	}
	// checking if it cant be used with other flags, if so theyre named sorted
	if others := slices.Sorted(slices.Values(f.Annotations[conflictsKey])); len(others) > 0 {
		line += " · not with `--" + strings.Join(others, "`, `--") + "`"
	}
	return line + "*"
}

// heading takes a flag and gives back its section's heading, one level down when it belongs under another flag, with its shorthand when it has one
func heading(f *pflag.Flag) string {
	level := "###"
	// checking if it belongs under another flag, if so its heading is a level down
	if parentOf(f) != "" {
		level = "####"
	}
	h := level + " `--" + f.Name + "`"
	// checking if it has a shorthand, if so the heading names it too
	if f.Shorthand != "" {
		h += ", `-" + f.Shorthand + "`"
	}
	return h
}

// flagsOf takes a command and gives back the flags its page documents, every flag but the hidden ones, sorted by name as pflag visits them
func flagsOf(c *cobra.Command) []*pflag.Flag {
	var out []*pflag.Flag
	c.Flags().VisitAll(func(f *pflag.Flag) {
		// checking if the flag is shown in help, if so the page documents it
		if !f.Hidden {
			out = append(out, f)
		}
	})
	return out
}

// section takes a flag and gives back a new section for it, its heading, its type line and a stub to write by hand
func section(f *pflag.Flag) string {
	return "\n" + heading(f) + "\n\n" + typeLine(f) + "\n\n" + stub + "\n"
}

// skeleton takes a command and gives back a new page for it, its synopsis and every flag section written, the rest stubs to write by hand
func skeleton(c *cobra.Command) string {
	var b strings.Builder
	// writing the title, the synopsis and the headings down to Flags
	b.WriteString("# " + c.CommandPath() + "\n\n" + stub + "\n\n## Synopsis\n\n```sh\n" + c.UseLine() + "\n```\n\n## Examples\n\n" + stub + "\n\n## Flags\n")
	// writing each top-level flag's section, followed by the sections of the flags under it
	for _, f := range flagsOf(c) {
		// checking if it belongs under another flag, if so its written with that one
		if parentOf(f) != "" {
			continue
		}
		b.WriteString(section(f))
		for _, child := range flagsOf(c) {
			// checking if this flag belongs under f, if so its section follows
			if parentOf(child) == f.Name {
				b.WriteString(section(child))
			}
		}
	}
	b.WriteString("\n## See also\n\n" + stub + "\n")
	return b.String()
}

// sectionEnd takes a page's lines, a section's first line and the heading prefix of its siblings, and gives back where the section ends
// it ends at the next ## heading or the next sibling heading, before any blank lines, so a new section inserted there sits right after its content
func sectionEnd(lines []string, start int, sibling string) int {
	for j := start + 1; j < len(lines); j++ {
		// checking if this line starts the next ## section or a sibling, if so the section ends here
		if strings.HasPrefix(lines[j], "## ") || sibling != "" && strings.HasPrefix(lines[j], sibling) {
			// stepping back over the blank lines before it
			for j > start+1 && lines[j-1] == "" {
				j--
			}
			return j
		}
	}
	return len(lines)
}

// updatePage takes a command and its page's path, and writes what the code says into the page, for make docs
// a missing page gets a skeleton, an existing one gets its flag headings and type lines rewritten and a section for each new flag
func updatePage(t *testing.T, c *cobra.Command, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	// checking if theres no page yet, if so a skeleton is written
	if os.IsNotExist(err) {
		if err := os.WriteFile(path, []byte(skeleton(c)), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(b), "\n")
	// find takes a flag name and gives back the line of its section heading, -1 when theres none
	find := func(name string) int {
		return slices.IndexFunc(lines, func(l string) bool {
			m := flagHeading.FindStringSubmatch(l)
			return m != nil && m[2] == "--"+name
		})
	}
	for _, f := range flagsOf(c) {
		// checking if the flag has a section, if so its heading and type line are rewritten
		if i := find(f.Name); i >= 0 {
			lines[i] = heading(f)
			// checking if the line after the blank one is a type line, if so its replaced
			if i+2 < len(lines) && strings.HasPrefix(lines[i+2], "*") {
				lines[i+2] = typeLine(f)
			}
			continue
		}
		// finding where a new section goes, the end of ## Flags by default
		at := -1
		if i := slices.Index(lines, "## Flags"); i >= 0 {
			at = sectionEnd(lines, i, "")
		}
		// checking if the flag belongs under another that has a section, if so it goes at the end of that one
		if p := find(parentOf(f)); parentOf(f) != "" && p >= 0 {
			at = sectionEnd(lines, p, "### ")
		}
		// checking if the page has no ## Flags, if so one is added at the end
		if at < 0 {
			lines = append(lines, "", "## Flags")
			at = len(lines)
		}
		lines = slices.Insert(lines, at, strings.Split(strings.TrimSuffix(section(f), "\n"), "\n")...)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
}

// check that every command has a page, every flag its section at the right level with the right type line, every section a real flag, and no part left to write
func TestCommandPagesFlags(t *testing.T) {
	for _, c := range documented() {
		path := filepath.Join(pagesDir, pageName(c))
		// checking if -update was given, if so invoking updatePage to write the page first, its defined above
		if *update {
			updatePage(t, c, path)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("%s has no page: %v (make docs writes one to fill in)", c.CommandPath(), err)
			continue
		}
		page, name := string(b), pageName(c)
		// checking if a stub is left to write
		if strings.Contains(page, stub) {
			t.Errorf("%s still has parts to write, marked %s", name, stub)
		}
		// checking if the synopsis is the command's usage line
		if !strings.Contains(page, "```sh\n"+c.UseLine()+"\n```") {
			t.Errorf("%s's synopsis is not %q", name, c.UseLine())
		}
		// checking if the page links each subcommand that has a page
		for _, sub := range c.Commands() {
			if !sub.Hidden && sub.Name() != "help" && c.Name() != "completion" && !strings.Contains(page, "]("+pageName(sub)+")") {
				t.Errorf("%s does not link %s", name, pageName(sub))
			}
		}
		// invoking checkFlagSections to check each flag section on the page, its defined below
		checkFlagSections(t, c, name, page)
	}
}

// checkFlagSections takes a command and its page and checks every flag section is a real flag, at the right level, with the right heading and type line, and every flag has a section
func checkFlagSections(t *testing.T, c *cobra.Command, name, page string) {
	lines := strings.Split(page, "\n")
	// the flags with a section, and the top-level section the current line is under
	seen, parentSection := map[string]bool{}, ""
	for i, line := range lines {
		m := flagHeading.FindStringSubmatch(line)
		// checking if the line is a flag heading, if not its skipped
		if m == nil {
			continue
		}
		fname := strings.TrimPrefix(m[2], "--")
		// checking if its a top-level flag section, if so the sections after it are under it
		if m[1] == "###" {
			parentSection = fname
		}
		f := c.Flags().Lookup(fname)
		// checking if the command has the flag the section documents
		if f == nil {
			t.Errorf("%s documents %s, which %s does not have", name, m[2], c.CommandPath())
			continue
		}
		seen[fname] = true
		// checking if the heading reads as it should, with the right level and shorthand
		if line != heading(f) {
			t.Errorf("%s: %q should read %q", name, line, heading(f))
		}
		// checking if a flag that belongs under another is inside that flag's section
		if p := parentOf(f); p != "" && parentSection != p {
			t.Errorf("%s: --%s belongs under --%s's section", name, fname, p)
		}
		// checking if the type line follows the heading after a blank line
		if i+2 >= len(lines) || lines[i+2] != typeLine(f) {
			t.Errorf("%s: under %s, want the line %q", name, m[2], typeLine(f))
		}
	}
	// checking if every flag got a section
	for _, f := range flagsOf(c) {
		if !seen[f.Name] {
			t.Errorf("%s has no section for --%s (make docs adds one to fill in)", name, f.Name)
		}
	}
}

// examples takes a page and gives back each setdrift command line in its sh code blocks, with lines continued by a backslash joined into one
func examples(page string) []string {
	var out []string
	// whether the scan is inside an sh block, and a continued line so far
	inSh, cont := false, ""
	sc := bufio.NewScanner(strings.NewReader(page))
	for sc.Scan() {
		line := sc.Text()
		// checking if the line opens or closes an sh block, or is inside one
		switch {
		case line == "```sh":
			inSh = true
		case line == "```":
			inSh = false
		case inSh:
			// checking if the line continues on the next, if so its kept until the line ends
			if strings.HasSuffix(line, `\`) {
				cont += strings.TrimSuffix(line, `\`) + " "
				continue
			}
			line, cont = cont+line, ""
			// checking if the line runs setdrift, if so its an example
			if strings.Contains(line, "setdrift ") {
				out = append(out, line)
			}
		}
	}
	return out
}

// commandLine takes an example line and gives back the arguments after setdrift, cut before any comment, pipe, redirect or chained command
func commandLine(line string) []string {
	// cutting the line at each of those
	for _, stop := range []string{" #", " |", " >", " <", " ||", " &&"} {
		if i := strings.Index(line, stop); i >= 0 {
			line = line[:i]
		}
	}
	fields := strings.Fields(line)
	// dropping whatever comes before setdrift on the line
	for len(fields) > 0 && fields[0] != "setdrift" {
		fields = fields[1:]
	}
	// checking if setdrift was found, if so its dropped too
	if len(fields) > 0 {
		fields = fields[1:]
	}
	return fields
}

// check that every example on each page parses as its command with its flags, their relations and its arguments, and that every flag but help is in an example
func TestCommandPagesExamples(t *testing.T) {
	for _, c := range documented() {
		b, err := os.ReadFile(filepath.Join(pagesDir, pageName(c)))
		// checking if the page is missing, if so its skipped, TestCommandPagesFlags reports it
		if err != nil {
			continue
		}
		// the flags the page's examples use
		used := map[string]bool{}
		// invoking examples to go through each command line on the page, its defined above
		for _, line := range examples(string(b)) {
			// checking if its the synopsis, if so its skipped since its not a real command line
			if line == c.UseLine() {
				continue
			}
			// building a fresh command tree and finding the command the line runs
			root := newRootCmd()
			root.InitDefaultCompletionCmd()
			cmd, rest, err := root.Find(commandLine(line))
			if err != nil {
				t.Errorf("%s: %q: %v", pageName(c), line, err)
				continue
			}
			// checking if the line runs another command, if so this page's check skips it
			if cmd.CommandPath() != c.CommandPath() {
				continue
			}
			cmd.InitDefaultHelpFlag()
			// checking if the flags parse
			if err := cmd.ParseFlags(rest); err != nil {
				t.Errorf("%s: %q: %v", pageName(c), line, err)
				continue
			}
			// invoking checkFlags to check the flags' relations, its defined in flagrules.go
			if err := checkFlags(cmd); err != nil {
				t.Errorf("%s: %q: %v", pageName(c), line, err)
			}
			// checking if the command checks its arguments, if so the line's must pass
			if cmd.Args != nil {
				if err := cmd.Args(cmd, cmd.Flags().Args()); err != nil {
					t.Errorf("%s: %q: %v", pageName(c), line, err)
				}
			}
			// noting each flag the line gave
			cmd.Flags().Visit(func(f *pflag.Flag) { used[f.Name] = true })
		}
		// checking if every flag but help is used in some example
		for _, f := range flagsOf(c) {
			if f.Name != "help" && !used[f.Name] {
				t.Errorf("%s has no example using --%s", pageName(c), f.Name)
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// finds secrets assigned by name inside a string, a line of a config file like DB_PASS=x, or a command-line flag like --db-pass x or --password=x

package redact

import (
	"encoding/base64"
	"regexp"
	"strings"
)

var (
	// assignment matches a line that sets a name, NAME=x, name: x, "name": "x", export NAME=x or --name=x, its first group is the name and its second the value
	assignment = regexp.MustCompile(`(?m)^[ \t]*(?:export[ \t]+|--?)?["']?([A-Za-z_][A-Za-z0-9_.\-]*)["']?[ \t]*[:=][ \t]*(.*?)[ \t]*,?[ \t]*$`)
	// wordAssignment matches one word of a command line that sets a name, NAME=x, -Dname=x or --name=x, its first group is the name and its second the value
	wordAssignment = regexp.MustCompile(`^(?:--?D?|-D)?([A-Za-z_][A-Za-z0-9_.\-]*)=["']?([^"']+)["']?$`)
	// flagName matches a list item thats only a flag, like --db-pass, its group is the flag's name
	flagName = regexp.MustCompile(`^--?([A-Za-z][A-Za-z0-9_.\-]*)$`)
)

// assignedSecret takes a string and tells if it assigns a plausible value to a secret-like name, on any of its lines or in a command line
func assignedSecret(s string) bool {
	// going through each line that sets a name, as a config file would
	for _, m := range assignment.FindAllStringSubmatch(s, -1) {
		v := strings.Trim(m[2], `"'`)
		// checking if the value opens a nested block or is a YAML anchor, alias or tag, if so it isnt the value itself
		if v == "" || strings.ContainsAny(v[:1], "{[|>&*!#") {
			continue
		}
		// invoking namedSecret and plausibleAssigned to check if the name is secret-like and the value could be the secret, theyre defined in names.go and patterns.go
		if namedSecret(m[1], v) && plausibleAssigned(v) {
			return true
		}
	}
	// checking if its one line, if so its also read as a command line
	if strings.ContainsAny(s, "\n") {
		return false
	}
	words := strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == '\t' || r == ';' || r == '&' || r == '|' })
	// going through the words as a shell would split them, looking for an assignment or a secret-like flag followed by its value
	for i, w := range words {
		// checking if the word sets a secret-like name to a value that could be the secret, like PGPASSWORD=x or --password=x
		if m := wordAssignment.FindStringSubmatch(w); m != nil && namedSecret(m[1], m[2]) && plausibleAssigned(m[2]) {
			return true
		}
		// invoking secretFlag to check if the word is a secret-like flag on its own and the next word is its value, like --db-pass x, its defined below
		if i+1 < len(words) && secretFlag(w) && !strings.HasPrefix(words[i+1], "-") && plausibleAssigned(strings.Trim(words[i+1], `"'`)) {
			return true
		}
	}
	return false
}

// secretFlag takes a list item and tells if its a flag with a secret-like name and no value of its own, like --db-pass, so the next item is its value
func secretFlag(s string) bool {
	m := flagName.FindStringSubmatch(s)
	return m != nil && secretName(m[1])
}

// judge takes a string with no name to go on and tells why its a secret, or empty when it isnt one
// its a credential by pattern, an assignment to a secret-like name, either of those in base64, or a random-looking token
func judge(s string) string {
	// invoking matchValue to check the credential patterns, its defined in patterns.go
	if why := matchValue(s); why != "" {
		return why
	}
	// invoking assignedSecret to check for a line or flag setting a secret-like name, its defined above
	if assignedSecret(s) {
		return "a secret-like setting"
	}
	// invoking decodedText to check if its base64 of text, if so the text is judged by pattern and assignment, its defined below
	if text, ok := decodedText(s); ok {
		// checking if the text holds a credential or assigns one
		if why := matchValue(text); why != "" {
			return why + " in base64"
		}
		if assignedSecret(text) {
			return "a secret-like setting in base64"
		}
		return ""
	}
	// invoking randomLooking to check if its a long random token, its defined in entropy.go
	if randomLooking(s) {
		return "a random-looking value"
	}
	return ""
}

// decodedText takes a value and gives back the text its base64 of, and false when its not base64 or not text
func decodedText(s string) (string, bool) {
	// checking if its too short to be worth decoding, or not the length base64 with padding has
	if len(s) < 12 || len(s)%4 != 0 || !tokenShape.MatchString(s) {
		return "", false
	}
	b, err := base64.StdEncoding.DecodeString(s)
	// checking if it decoded to readable text
	if err != nil || !printable(string(b)) {
		return "", false
	}
	return string(b), true
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

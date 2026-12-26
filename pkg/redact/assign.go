// finds secrets assigned by name inside a string, a line of a config file like DB_PASS=x, or a command-line flag like --db-pass x or --password=x

package redact

import (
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
	for _, ix := range assignment.FindAllStringSubmatchIndex(s, -1) {
		m := []string{s[ix[0]:ix[1]], s[ix[2]:ix[3]], s[ix[4]:ix[5]]}
		v := strings.Trim(m[2], `"'`)
		// checking if the value opens a nested block or is a YAML anchor, alias or tag, if so it isnt the value itself
		if v == "" || strings.ContainsAny(v[:1], "{[|>&*!#") {
			continue
		}
		// checking if its a command line whose value is a variable, like PGPASSWORD=$POSTGRES_PASSWORD; pg_dump, if so the rest of the line isnt the value
		// the words of a one-line value are judged one by one below, invoking shellVariable, its defined below
		if words := strings.FieldsFunc(v, shellBreak); len(words) > 1 && (reference.MatchString(words[0]) || shellVariable(words[0])) {
			continue
		}
		// invoking chainedAuth to keep an extension's additional_auth naming another auth extension declared in the same text, its defined in settings.go
		if chainedAuth(s, ix[0], m[1], v) {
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
	words := strings.FieldsFunc(s, shellBreak)
	// going through the words as a shell would split them, looking for an assignment or a secret-like flag followed by its value
	for i, w := range words {
		// checking if the word sets a secret-like name to a value that could be the secret, like PGPASSWORD=x or --password=x
		if m := wordAssignment.FindStringSubmatch(w); m != nil && namedSecret(m[1], m[2]) && plausibleAssigned(m[2]) && !shellVariable(m[2]) {
			return true
		}
		// invoking secretFlag to check if the word is a secret-like flag on its own and the next word is its value, like --db-pass x, its defined below
		if i+1 < len(words) && secretFlag(w) && !strings.HasPrefix(words[i+1], "-") && plausibleAssigned(strings.Trim(words[i+1], `"'`)) && !shellVariable(words[i+1]) {
			return true
		}
	}
	return false
}

// capsVariable matches a shell variable named in capitals with an underscore, like $POSTGRES_PASSWORD
var capsVariable = regexp.MustCompile(`^\$[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+$`)

// shellVariable tells if a word on a command line reads a shell variable whose name is secret-like, PGPASSWORD=$POSTGRES_PASSWORD reads the password rather than holding it
// only on a command line, Kubernetes doesnt expand $VAR in an env value, and a variable without a secret word, like $UPER_S3CRET, could be the password itself
func shellVariable(w string) bool {
	return capsVariable.MatchString(w) && secretName(w[1:])
}

// shellBreak tells if r splits the words of a command line, a space, a tab, or ; & and |
func shellBreak(r rune) bool { return r == ' ' || r == '\t' || r == ';' || r == '&' || r == '|' }

// secretFlag takes a list item and tells if its a flag with a secret-like name and no value of its own, like --db-pass, so the next item is its value
func secretFlag(s string) bool {
	m := flagName.FindStringSubmatch(s)
	return m != nil && secretName(m[1])
}

// judge takes a string with no name to go on and tells why its a secret, or empty when it isnt one
// its a credential by pattern, an assignment to a secret-like name, either of those once decoded, or a random-looking token
// a pointer to a cloud secret manager, like a Secrets Manager ARN, names a secret rather than holding one
func judge(s string) string {
	// checking if its a pointer, if so its not a secret, pointer is defined in names.go
	if pointer.MatchString(s) {
		return ""
	}
	// invoking matchValue to check the credential patterns, its defined in patterns.go
	if why := matchValue(s); why != "" {
		return why
	}
	// invoking judgeRest for the checks after the patterns, its defined below
	return judgeRest(s)
}

// judgeIn is judge by one set of patterns, the current or the narrow one, in every check that uses the patterns, like on decoded text
func judgeIn(ps *patternSet, s string) string {
	// checking if its a pointer, if so its not a secret, pointer is defined in names.go
	if pointer.MatchString(s) {
		return ""
	}
	// invoking matchValueIn to check the set's patterns, its defined in patterns.go
	if why := matchValueIn(ps, s); why != "" {
		return why
	}
	return judgeRestIn(ps, s)
}

// judgeRest takes a string the credential patterns didnt match and tells why its a secret by the other checks judge makes, or empty when it isnt one
func judgeRest(s string) string { return judgeRestIn(nil, s) }

// judgeRestIn is judgeRest by one set of patterns, or both when its nil
func judgeRestIn(ps *patternSet, s string) string {
	// invoking judgeDecodedIn for the assignment and decode checks, its defined below
	if why := judgeDecodedIn(ps, s); why != "" {
		return why
	}
	// invoking randomLookingIn to check if its a long random token, its defined in entropy.go
	if randomLookingIn(ps, s) {
		return "a random-looking value"
	}
	return ""
}

// judgeDecoded takes a string the credential patterns didnt match and tells why its a secret by assignment or once decoded, or empty when it isnt one
func judgeDecoded(s string) string { return judgeDecodedIn(nil, s) }

// judgeDecodedIn is judgeDecoded by one set of patterns, or both when its nil
func judgeDecodedIn(ps *patternSet, s string) string {
	// invoking assignedSecret to check for a line or flag setting a secret-like name, its defined above
	if assignedSecret(s) {
		return "a secret-like setting"
	}
	// invoking decodedText to check if its base64, base32 or hex of text, if so the text is judged by pattern and assignment, its defined in decode.go
	if text, how, ok := decodedText(s); ok {
		// invoking decodedWhyIn to judge the text, its defined in decode.go
		return decodedWhyIn(ps, text, how)
	}
	// invoking decodePassesIn on each encoded word, a URL-encoded value and JSON text, the decode passes for a value of more than one word, its defined in decode.go
	return decodePassesIn(ps, s)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

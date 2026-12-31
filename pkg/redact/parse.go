// describes a yaml parse error without the file's content, since the parser's own message can quote a value, a complex map key prints the whole key

package redact

import (
	"errors"
	"fmt"
	"setdrift.io/setdrift-engine/internal/workcount"
	"strconv"
)

// parseLine finds the line a yaml error gives, after the prefix sigs.k8s.io/yaml puts on it, for a syntax error or the first of a decode's errors
var parseLine = workcount.MustCompile(`^(?:error converting YAML to JSON: )?yaml: (?:unmarshal errors:\n\s*)?line (\d+):`)

// ParseLine takes an error from a yaml parser and gives back the line it names, 0 when it names none
func ParseLine(err error) int {
	m := parseLine.FindStringSubmatch(err.Error())
	// checking if the error starts with its line
	if m == nil {
		return 0
	}
	line, _ := strconv.Atoi(m[1])
	return line
}

// ParseError takes an error from a yaml parser and gives back one that says only where it failed, never the parser's text
func ParseError(err error) error {
	// invoking ParseLine to keep the line when the error names one, its defined above
	if line := ParseLine(err); line > 0 {
		return fmt.Errorf("yaml doesn't parse at line %d (content left out of this error, as it may hold secrets)", line)
	}
	return errors.New("yaml doesn't parse (content left out of this error, as it may hold secrets)")
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

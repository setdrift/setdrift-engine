// holds the suite's own error, whose words are only what the suite wrote, so no error of the suite ever prints what a cloud, kubectl or a file sent

package compare

import (
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strings"
)

// Fault is the suite's own error, its words fixed or naming only a kind, namespace, name, field, step, count or exit code
// it keeps the error it came from for errors.Is, never for its text, which can hold what a cloud, kubectl or a file sent
type Fault struct {
	words string
	cause error
}

// Error gives back the fault's words
func (f *Fault) Error() string { return f.words }

// Unwrap gives back the error the fault came from, nil for one the suite made
func (f *Fault) Unwrap() error { return f.cause }

// Faultf takes a format and its arguments and gives back a Fault of their words
// each argument is a name, an enum value of the suite or a number, never text read from outside, which goes through NameOf when its a name
func Faultf(format string, args ...any) error {
	return &Fault{words: fmt.Sprintf(format, args...)}
}

// Within takes an error and words for where it happened, like "reading cases.yaml", and gives back a Fault of those words
// a Fault keeps its own words after them, a missing file or a refused one says so, and any other error only says the step failed, its text never read
func Within(err error, format string, args ...any) error {
	if err == nil {
		return nil
	}
	at := fmt.Sprintf(format, args...)
	var f *Fault
	switch {
	case errors.As(err, &f):
		return &Fault{words: at + ": " + f.words, cause: err}
	case errors.Is(err, fs.ErrNotExist):
		return &Fault{words: at + ": it isnt there", cause: err}
	case errors.Is(err, fs.ErrPermission):
		return &Fault{words: at + ": permission denied", cause: err}
	}
	return &Fault{words: at + " failed", cause: err}
}

// Why takes the step that failed and its error and gives back words for a result's detail or gt's stderr
// a Fault gives its own words, any other error only that the step failed, so no outside text is ever printed
func Why(step string, err error) string {
	var f *Fault
	if errors.As(err, &f) {
		return f.words
	}
	return step + " failed"
}

// namePattern is what a Kubernetes or cloud name, ARN or id looks like, one line with no spaces
var namePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,252}$`)

// NameOf takes a name read from outside, like an object's metadata.name or a load balancer's id, and gives it back when it looks like a name
// anything else, a value of another type, a long one or one with spaces, is said as "an unnamed one", so a value put where a name goes is never printed
func NameOf(v any) string {
	if s, ok := v.(string); ok && namePattern.MatchString(s) {
		return s
	}
	return "an unnamed one"
}

// NamesOf takes names read from outside and gives them back joined by commas, each through NameOf
func NamesOf(vs []string) string {
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		out = append(out, NameOf(v))
	}
	return "[" + strings.Join(out, ", ") + "]"
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

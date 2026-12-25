// renders list item names and map keys safely in paths and messages, a name or key that looks like a secret itself is shown as a stable stand-in
// ordinary names, like web or DB_PASSWORD, are shown as they are

package redact

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

// labelPrefix starts the stand-in Label gives for a secret-looking name, followed by a short hash so the same name gets the same stand-in every run
const labelPrefix = "redacted-"

// minLabelJudged is the length below which a name without = : or @ is never judged, no credential pattern or random token is that short
const minLabelJudged = 16

// Label takes a list item's name or a map key and gives it back as it can be shown in a path or a message
// a name the redactor would take for a secret as a value, a credential by pattern or a random-looking token, gives redacted- and the first 8 hex digits of its SHA-256
// the hash keeps the stand-in the same across runs and both sides of a diff, and 32 bits of it give back nothing of a credential that long
func Label(s string) string {
	// invoking secretLabel to check if the name looks like a secret, its defined below
	if !secretLabel(s) {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	return labelPrefix + hex.EncodeToString(sum[:4])
}

// secretLabel tells if a name or key looks like a secret itself, by the same checks judge makes on a value, its defined in assign.go
func secretLabel(s string) bool {
	// checking if its short and assigns nothing, if so its never a credential, which keeps a diff of a large object fast
	if len(s) < minLabelJudged && !strings.ContainsAny(s, "=:@") {
		return false
	}
	return s != Placeholder && judge(s) != ""
}

// pathPart matches one name or key in a path, the text between dots, brackets, quotes and slashes
var pathPart = regexp.MustCompile(`[^.\[\]"/]+`)

// SafePath takes a path as the redactor or diff writes them, like data.app.env or spec.containers[web].env[DB_PASS].value, and gives it back for showing
// each part that looks like a secret, by Label above, is replaced with its stand-in, the rest is kept as it is
// redaction paths keep their keys as written, so lookups in the manifest still find them, and SafePath is applied only where a path is shown
func SafePath(path string) string {
	return pathPart.ReplaceAllStringFunc(path, Label)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

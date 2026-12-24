// the gatekeeper's own credential detector, strong formats only, since one hit stops every snapshot
// it shares no code with pkg/redact, the collector's detector, so a bug or a bad release of one doesnt blind the other, a test keeps it that way

package contract

import (
	"encoding/base64"
	"regexp"
	"strings"
)

// marker is what the collector replaces a detected value with, it never counts as a hit
const marker = "SETDRIFT_REDACTED"

// format is one credential shape the detector knows
type format struct {
	// the rule code a hit is reported as, never the value
	rule string
	re   *regexp.Regexp
}

// formats are the shapes, each with a fixed prefix or structure a real value has and ordinary configuration doesnt
var formats = []format{
	// the BEGIN line and the start of the key itself, base64 after any PEM header lines, raw or with JSON's escaped newlines,
	// so a placeholder after the BEGIN line, like the <private-key> in a CRD description's example layout, isn't one
	{"private-key", regexp.MustCompile(`-----BEGIN [A-Z0-9 ]{0,40}PRIVATE KEY-----(?:\s|\\[nr])*(?:[A-Za-z-]{2,20}: [^\n\\]{1,200}(?:\s|\\[nr])+)*[A-Za-z0-9+/]{32}`)},
	{"aws-key", regexp.MustCompile(`(^|[^A-Z0-9])(AKIA|ASIA)[A-Z2-7]{16}($|[^A-Z0-9])`)},
	{"github-token", regexp.MustCompile(`(^|[^A-Za-z0-9_])(gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{60,})`)},
	{"slack-token", regexp.MustCompile(`(^|[^A-Za-z0-9])xox[abprs]-[A-Za-z0-9-]{20,}`)},
	{"stripe-key", regexp.MustCompile(`(^|[^A-Za-z0-9])[sr]k_live_[A-Za-z0-9]{20,}`)},
	{"google-key", regexp.MustCompile(`(^|[^A-Za-z0-9_-])AIza[A-Za-z0-9_-]{35}($|[^A-Za-z0-9_-])`)},
	{"jwt", regexp.MustCompile(`(^|[^A-Za-z0-9_-])eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{16,}`)},
	{"setdrift-api-token", regexp.MustCompile(`(^|[^A-Za-z0-9_])sdt_[A-Za-z0-9_-]{43}($|[^A-Za-z0-9_-])`)},
	{"azure-storage-key", regexp.MustCompile(`AccountKey=[A-Za-z0-9+/]{86}==`)},
}

// urlPassword finds scheme://user:password@host, the password is its second group
var urlPassword = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]{1,20}://[^\s/:@]{0,64}:([^\s/@]{3,})@[^\s/@]`)

// encoded finds a run long enough to be base64 of something worth decoding
var encoded = regexp.MustCompile(`[A-Za-z0-9+/]{40,}={0,2}`)

// Detect is detect for the gatekeeper's own texts, like an error from ingest it is about to log
func Detect(s string) string { return detect(s) }

// detect takes one string and gives back the rule code of the first credential shape in it, empty when theres none
// it looks at the string as it is and at one layer of base64 inside it
func detect(s string) string {
	// nothing shorter holds any of the shapes
	if len(s) < 16 {
		return ""
	}
	if rule := detectPlain(s); rule != "" {
		return rule
	}
	// going over each base64-looking run, decoding it and looking once more, like a key in a ConfigMap's binaryData
	for _, run := range encoded.FindAllString(s, 16) {
		raw, err := base64.StdEncoding.DecodeString(run)
		if err != nil {
			raw, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(run, "="))
		}
		if err != nil {
			continue
		}
		if rule := detectPlain(string(raw)); rule != "" {
			return rule
		}
	}
	return ""
}

// detectPlain is detect without the decoding
func detectPlain(s string) string {
	for _, f := range formats {
		if f.re.MatchString(s) {
			return f.rule
		}
	}
	// going over each URL with a password, one thats a reference or the marker isnt a value
	for _, m := range urlPassword.FindAllStringSubmatch(s, 16) {
		if !reference(m[1]) {
			return "url-password"
		}
	}
	return ""
}

// reference tells if a URL's password part names a value rather than being one, like $(DB_PASSWORD), ${DB_PASSWORD}, {{ .password }}, <password> or the marker
func reference(p string) bool {
	if strings.Contains(p, marker) {
		return true
	}
	for _, open := range []string{"$(", "${", "{{", "<", "%(", "$"} {
		if strings.HasPrefix(p, open) {
			return true
		}
	}
	return false
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// the property behind TestEscapedBesideShown, over its whole space: a credential written under escapes never reaches the collector's snapshot in any form, and the gatekeeper passes what the collector sent,
// whatever shown shape sits beside it, in whatever order, wherever the value sits, and however long the value is around it
// so topology=single, where the collector's snapshot is what leaves the cluster, never sends it, and topology=split never locks down on a working collector

package redactparity_test

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
	"setdrift.io/setdrift-engine/internal/testguard"
)

// percentAll writes every byte of s as a percent escape
func percentAll(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

// form is one way of writing a credential's line, key = value, both the gatekeeper and the collector read
type form struct {
	write func(key, value string) string
}

// writtenForms are the ways of writing the same credential the property covers: escapes on the value alone and over the whole line, their case and mixes, quoted with escaped quotes, and escapes and encodings layered
// \\u, \\x, \\U and HTML references, escaped once or more, percent escapes, and each of those under base64
var writtenForms = map[string]form{
	"base64 of the line as \\u with a control character": {write: func(k, v string) string { return b64([]byte(k + " = " + unicodeEscaped(v) + "\x01")) }},
	"the value as \\u":                         {write: func(k, v string) string { return k + " = " + unicodeEscaped(v) }},
	"its first character as \\u":               {write: func(k, v string) string { return k + " = " + unicodeEscaped(v[:1]) + v[1:] }},
	"the value as \\u, upper-case hex":         {write: func(k, v string) string { return k + " = " + upperHex(unicodeEscaped(v)) }},
	"every other character as \\u":             {write: func(k, v string) string { return k + " = " + everyOther(v) }},
	"the value as \\u in escaped quotes":       {write: func(k, v string) string { return k + ` = \"` + unicodeEscaped(v) + `\"` }},
	"the line as \\u over base64":              {write: func(k, v string) string { return unicodeEscaped(b64([]byte(k + " = " + v))) }},
	"the line percent-encoded over base64":     {write: func(k, v string) string { return percentAll(b64([]byte(k + " = " + v))) }},
	"the value as \\u escaped twice":           {write: func(k, v string) string { return k + " = " + strings.ReplaceAll(unicodeEscaped(v), `\u`, `\\u`) }},
	"the value percent-encoded":                {write: func(k, v string) string { return k + " = " + percentAll(v) }},
	"the value as \\x":                         {write: func(k, v string) string { return k + " = " + escapeAll(v, `\x%02x`) }},
	"the value as \\U, eight digits":           {write: func(k, v string) string { return k + " = " + escapeAll(v, `\U%08x`) }},
	"the value as HTML entities":               {write: func(k, v string) string { return k + " = " + escapeAll(v, "&#%d;") }},
	"base64 of the line with the value as \\u": {write: func(k, v string) string { return b64([]byte(k + " = " + unicodeEscaped(v))) }},
	"base64 of the line percent-encoded":       {write: func(k, v string) string { return b64([]byte(k + " = " + percentAll(v))) }},
}

// upperHex writes the hex digits of \u escapes in upper case
func upperHex(s string) string { return strings.ReplaceAll(strings.ToUpper(s), `\U`, `\u`) }

// everyOther writes every other character of s as a \u escape
func everyOther(s string) string {
	var b strings.Builder
	for i, c := range s {
		if i%2 == 0 {
			b.WriteString(unicodeEscaped(string(c)))
		} else {
			b.WriteRune(c)
		}
	}
	return b.String()
}

// escapeAll writes every byte of s with format
func escapeAll(s, format string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		fmt.Fprintf(&b, format, c)
	}
	return b.String()
}

// propertySlots bounds how many property cases run at once, so the test's memory stays a few cases' worth on a machine of any core count
var propertySlots = make(chan struct{}, 8)

// check the property over credential kinds x written forms x shown shapes x orders x places x separators x sizes, 2 x 15 x 5 x 2 x 4 x 2 x 2 = 4,800 cases
func TestEscapedBesideShownProperty(t *testing.T) {
	testguard.Heavy(t)
	r := rand.New(rand.NewPCG(53, 59))
	now := time.Now()
	creds := map[string][2]string{"aws-key": {"aws_access_key_id", awsKey(r)}, "github-token": {"token", ghToken(r)}}
	// the shapes a value can show as it is beside it, each a shape the collector or gatekeeper knows, an example or a layout
	shown := map[string]string{
		"nothing":                         "",
		"AWS's example key":               "aws_access_key_id = AKIAIOSFODNN7EXAMPLE",
		"AWS's example broken by \\u0041": "aws_access_key_id = AKIAIOSFODNN7EXAMPLE\\u0041",
		"a key layout":                    nebiusLayout,
		"a key layout and an example":     nebiusLayout + "\naws_access_key_id = AKIAIOSFODNN7EXAMPLE",
	}
	places := []string{"data", "annotation", "key", "list"}
	// a line break, and a line break written as \n, as JSON text in a value has it
	separators := map[string]string{"a line break": "\n", "an escaped line break": `\n`}
	sizes := map[string]int{"short": 0, "64 KiB of settings around it": 64 << 10}
	cases := 0
	for kind, cred := range creds {
		for formName, f := range writtenForms {
			written := f.write(cred[0], cred[1])
			for shownName, s := range shown {
				for _, first := range []bool{true, false} {
					for _, place := range places {
						for sepName, sep := range separators {
							for sizeName, size := range sizes {
								cases++
								name := fmt.Sprintf("%s/%s/beside %s/first %v/%s/%s/%s", kind, formName, shownName, first, place, sepName, sizeName)
								t.Run(name, func(t *testing.T) {
									t.Parallel()
									// a few at a time, each case's value is built when it runs, so the 4,800 cases hold a few values at once, not all of them
									propertySlots <- struct{}{}
									defer func() { <-propertySlots }()
									v := s + sep + written
									if !first {
										v = written + sep + s
									}
									if size > 0 {
										pad := strings.Repeat("region: us-east-1, owner: team-shop\n", size/36)
										v = pad + v + sep + pad
									}
									holdsProperty(t, now, place, v, cred[1], written)
								})
							}
						}
					}
				}
			}
		}
	}
	if cases != 2*len(writtenForms)*5*2*4*2*2 {
		t.Fatalf("%d cases", cases)
	}
}

// holdsProperty puts v at place in an object and checks the property: the gatekeeper stops on v as it is, the collector's snapshot holds neither the credential nor the form its written in, and the gatekeeper passes the snapshot
func holdsProperty(t *testing.T, now time.Time, place, v, cred, escaped string) {
	t.Helper()
	meta := map[string]any{"name": "web", "namespace": "shop"}
	obj := map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta, "data": map[string]any{"color": "teal"}}
	switch place {
	case "data":
		obj["data"].(map[string]any)["notes"] = v
	case "annotation":
		meta["annotations"] = map[string]any{"acme.io/notes": v}
	case "key":
		obj["data"].(map[string]any)[v] = "teal"
	case "list":
		obj = map[string]any{"apiVersion": "shop.acme.io/v1", "kind": "Store", "metadata": meta, "spec": map[string]any{"notes": []any{"teal", v}}}
	}
	if got := direct(t, now, obj); got == nil || !strings.HasPrefix(got.Rule, "credential:") {
		t.Fatalf("the gatekeeper on the value as it is: got %v, want a credential", got)
	}
	s := memSnapshot(t, now, obj)
	txt := snapshotText(s)
	for _, form := range []string{cred, escaped, jsonText(escaped)} {
		if strings.Contains(txt, form) {
			t.Fatal("the collector's snapshot holds the credential, topology=single would send it")
		}
	}
	if _, got := contract.Check(t.Context(), gapBody(t, s), now); got != nil {
		t.Fatalf("the gatekeeper locked down on what the collector sent: %v", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

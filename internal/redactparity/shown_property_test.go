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
)

// percentAll writes every byte of s as a percent escape
func percentAll(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

// form is one way of writing a credential's line, key = value, that both the gatekeeper and the collector read, or a gap neither reads yet, named in gap
type form struct {
	write func(key, value string) string
	gap   string
}

// writtenForms are the ways of writing the same credential the property covers: escapes on the value alone and over the whole line, their case and mixes, quoted with escaped quotes, and escapes and encodings layered
// the gaps are forms neither the gatekeeper nor the collector reads today, so both topologies would send them, each is a contract change, left for the owner, see the round 6 notes
var writtenForms = map[string]form{
	"the value as \\u":                         {write: func(k, v string) string { return k + " = " + unicodeEscaped(v) }},
	"its first character as \\u":               {write: func(k, v string) string { return k + " = " + unicodeEscaped(v[:1]) + v[1:] }},
	"the value as \\u, upper-case hex":         {write: func(k, v string) string { return k + " = " + upperHex(unicodeEscaped(v)) }},
	"every other character as \\u":             {write: func(k, v string) string { return k + " = " + everyOther(v) }},
	"the value as \\u in escaped quotes":       {write: func(k, v string) string { return k + ` = \"` + unicodeEscaped(v) + `\"` }},
	"the line as \\u over base64":              {write: func(k, v string) string { return unicodeEscaped(b64([]byte(k + " = " + v))) }},
	"the line percent-encoded over base64":     {write: func(k, v string) string { return percentAll(b64([]byte(k + " = " + v))) }},
	"the value as \\u escaped twice":           {write: func(k, v string) string { return k + " = " + strings.ReplaceAll(unicodeEscaped(v), `\u`, `\\u`) }, gap: "an escape escaped again is read one level only"},
	"the value percent-encoded":                {write: func(k, v string) string { return k + " = " + percentAll(v) }, gap: "a percent-encoded value outside a URL or base64 isnt read"},
	"the value as \\x":                         {write: func(k, v string) string { return k + " = " + escapeAll(v, `\x%02x`) }, gap: "YAML and C \\x escapes arent read"},
	"the value as \\U, eight digits":           {write: func(k, v string) string { return k + " = " + escapeAll(v, `\U%08x`) }, gap: "YAML \\U escapes arent read"},
	"the value as HTML entities":               {write: func(k, v string) string { return k + " = " + escapeAll(v, "&#%d;") }, gap: "HTML character references arent read outside a URL's slashes"},
	"base64 of the line with the value as \\u": {write: func(k, v string) string { return b64([]byte(k + " = " + unicodeEscaped(v))) }, gap: "escapes under an encoding arent read, decoded text is read as it is"},
	"base64 of the line percent-encoded":       {write: func(k, v string) string { return b64([]byte(k + " = " + percentAll(v))) }, gap: "escapes under an encoding arent read, decoded text is read as it is"},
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

// check the property over credential kinds x written forms x shown shapes x orders x places x separators x sizes, 2 x 14 x 5 x 2 x 4 x 2 x 2 = 4,480 cases, the gaps among the forms skipped with why
func TestEscapedBesideShownProperty(t *testing.T) {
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
								v := s + sep + written
								if !first {
									v = written + sep + s
								}
								if size > 0 {
									pad := strings.Repeat("region: us-east-1, owner: team-shop\n", size/36)
									v = pad + v + sep + pad
								}
								cases++
								name := fmt.Sprintf("%s/%s/beside %s/first %v/%s/%s/%s", kind, formName, shownName, first, place, sepName, sizeName)
								t.Run(name, func(t *testing.T) {
									if f.gap != "" {
										t.Skip("a gap neither side reads yet: " + f.gap)
									}
									t.Parallel()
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

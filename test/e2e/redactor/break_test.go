package redactor_test

import (
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/test/e2e/redactor"
)

// check five shapes the round 3 probes didnt try, from this redesign's own break pass: base64 wrapped across lines, as base64 and MIME print it,
// a zero-width character inside a value, a YAML folded block that splits one, a value in a JWT's payload, a value URL-escaped twice,
// and a dump of its hex bytes apart by spaces or colons, as od and xxd print them
func TestBreakShapes(t *testing.T) {
	const v = "Zq7Lm2Px9Wv4Kp4Rw8NyTb6Hd2Qs"
	const plain = "qwertyuiopasdfgh"
	b := base64.StdEncoding.EncodeToString([]byte("prefix text then " + v + " and more text after it"))
	wrapped := ""
	for i := 0; i < len(b); i += 20 {
		wrapped += b[i:min(len(b), i+20)] + "\n"
	}
	jwt := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`)) + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"pw":"`+v+`"}`)) + ".sig"
	pairs := func(sep string) string {
		h := hex.EncodeToString([]byte(v))
		var p []string
		for i := 0; i < len(h); i += 2 {
			p = append(p, h[i:i+2])
		}
		return strings.Join(p, sep)
	}
	for name, in := range map[string]string{
		"wrapped.log":  wrapped,
		"zw.log":       "motd " + v[:10] + "\u200b" + v[10:] + "\n",
		"zwplain.log":  "motd qwertyui\u200bopasdfgh ok\n",
		"folded.yaml":  "motd: >-\n  " + v[:10] + "\n  " + v[10:] + "\n",
		"jwt.log":      "token " + jwt + "\n",
		"pct2.log":     "GET /x?q=" + v[:5] + "%2532" + v[6:] + "\n",
		"spaced.log":   "dump " + pairs(" ") + "\n",
		"colons.log":   "dump " + pairs(":") + "\n",
		"plainhex.log": "dump " + hex.EncodeToString([]byte(plain)) + "\n",
	} {
		run := redactor.NewRun()
		run.Learn(v)
		run.Learn(plain)
		out, err := run.Redact(name, []byte(in))
		o := string(out)
		if err != nil || o == in {
			t.Errorf("%s wasnt changed: %v\n%s", name, err, o)
		}
		for _, w := range []string{v, v[:10], v[10:], "qwertyui", "opasdfgh"} {
			if strings.Contains(o, w) {
				t.Errorf("%s kept %q:\n%s", name, w, o)
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

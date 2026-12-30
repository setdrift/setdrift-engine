// checks that scrub, skipping the checks the current patterns share with the narrow ones on lines the narrow ones judged clean, gives what judging every line by both gives
// and measures the redactor on values of about 10 MB that hold many webhook URLs holding no token and one that does, the shapes slowest to judge and scrub

package redact

import (
	"math/rand/v2"
	"strings"
	"testing"
)

// fullScrub is scrub judging every line and the value by each set in full, as it did before it skipped the shared checks
func fullScrub(s string) string {
	// fullScrubIn is scrubIn judging every line and the value in full
	fullScrubIn := func(ps *patternSet, s string) string {
		lines := strings.Split(privateKeyBlock.ReplaceAllString(s, Placeholder), "\n")
		// going through the lines, scrubbing each one that holds a secret
		for i, l := range lines {
			if judgeIn(ps, l) != "" {
				lines[i] = scrubLine(ps, l)
			}
		}
		out := strings.Join(lines, "\n")
		// checking if the value still holds a secret
		if judgeIn(ps, out) != "" {
			return Placeholder
		}
		return out
	}
	// checking if its one line, or could hold a webhook URL, as scrub does
	if !strings.Contains(s, "\n") {
		return Placeholder
	}
	if strings.Contains(strings.ToLower(s), "hook") {
		if s = fullScrubIn(narrowSet, s); s == Placeholder {
			return s
		}
	}
	// the config-file pass last, as scrub makes it, payloadSecrets is defined in payload.go
	if s = fullScrubIn(currentSet, s); s != Placeholder {
		s, _ = payloadSecrets(s)
	}
	return s
}

// randomToken makes a token of n letters and digits, random but the same each run, never written in the source, so secret scanners dont flag this file
func randomToken(r *rand.Rand, n int) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, n)
	// picking each character
	for i := range b {
		b[i] = alphabet[r.IntN(len(alphabet))]
	}
	return string(b)
}

// check that scrub gives what judging every line by both sets in full gives, and matchValue what both sets in full give, on values of lines a line and a value can be judged differently on
func TestScrubSkipsOnlySharedChecks(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	tok := randomToken(r, 32)
	lines := []string{
		"https://hooks.shop.example/notify/" + tok, "https://hooks.shop.example/notify", "https://hooks.shop.svc/validate", "url: https://hooks.shop.example/" + tok + ",prod",
		"https:\\/\\/hooks.shop.example\\/" + tok, "x/hooks.slack.com/a?", "https://hooks.slack.com/services/T0SHOP0/B0SHOP0/" + tok, "hook\u017f.slack.com/services/T0SHOP0/B0SHOP0/" + tok,
		"https://hoo\u212A.eu1.make.com/" + strings.ToLower(tok), "hook.eu1.make.com/" + strings.ToLower(tok), strings.Repeat("https://hooks.shop.example/notify ", 8) + "https://hooks.shop.example/" + tok,
		"password: " + tok, "  additional_auth: oauth2client/shop", "extensions:", "  oauth2client/shop:", "login shop", "password " + tok,
		"-----BEGIN RSA PRIVATE KEY-----", "-----END RSA PRIVATE KEY-----", "postgres://shop:" + tok + "@db.shop.svc", "db.shop.svc:5432:shop:shop:" + tok,
		"arn:aws:secretsmanager:us-east-1:123456789012:secret:shop-db", "", "log_level = info",
	}
	// going through every pair of lines, and each with a third that holds a token
	for _, a := range lines {
		for _, b := range lines {
			for _, c := range []string{"", lines[0], lines[7]} {
				v := a + "\n" + b
				if c != "" {
					v += "\n" + c
				}
				// checking scrub, and matchValue against both sets in full, matchSpanIn is defined in patterns.go
				if got, want := scrub(v), fullScrub(v); got != want {
					t.Errorf("scrub(%q) = %q, judging in full gives %q", v, got, want)
				}
				full, _, _ := matchSpanIn(currentSet, v, strings.ToLower(v), presentKeywords(strings.ToLower(v)))
				if full == "" && strings.Contains(strings.ToLower(v), "hook") {
					full, _, _ = matchSpanIn(narrowSet, v, strings.ToLower(v), presentKeywords(strings.ToLower(v)))
				}
				if got := matchValue(v); got != full {
					t.Errorf("matchValue(%q) = %q, both sets in full give %q", v, got, full)
				}
			}
		}
	}
}

// hookShapes are values of many webhook URLs holding no token, then one that does, about size bytes each
func hookShapes(size int) []struct{ name, value string } {
	token := "https://hooks.shop.example/notify/" + randomToken(rand.New(rand.NewPCG(1, 2)), 32)
	repeat := func(unit string) string {
		var b strings.Builder
		// adding the unit until the size is reached
		for b.Len() < size {
			b.WriteString(unit)
		}
		return b.String() + token
	}
	return []struct{ name, value string }{
		// in-cluster .svc URLs, each on its own line
		{"svc", repeat("https://hooks.shop.svc/validate\n")},
		// webhook URLs on a hooks host, each on its own line
		{"lines", repeat("https://hooks.shop.example/notify\n")},
		// a Slack host in a proxy's path, each on its own line
		{"slack", repeat("x/hooks.slack.com/a?\n")},
		// Make URLs split by spaces, 20 a line
		{"make", repeat(strings.Repeat("https://hook.eu1.make.com/notify ", 20) + "\n")},
	}
}

// measures FieldValue on each shape, which judges the value and scrubs its lines
func BenchmarkHookShapes(b *testing.B) {
	// going through the shapes
	for _, c := range hookShapes(10 << 20) {
		b.Run(c.name, func(b *testing.B) {
			b.SetBytes(int64(len(c.value)))
			b.ReportAllocs()
			for b.Loop() {
				// checking that the value was scrubbed, so the benchmark measures the scrub
				if out := FieldValue("data.x", c.value); out == any(c.value) {
					b.Fatal("the value wasnt scrubbed")
				}
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

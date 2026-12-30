// measures the redactor on values of about 10 MB that hold many webhook URLs holding no token and one that does, the shapes slowest to judge and scrub

package redact

import (
	"math/rand/v2"
	"strings"
	"testing"
)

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

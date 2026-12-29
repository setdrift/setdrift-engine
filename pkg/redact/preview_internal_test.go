// tests that the collector finds the base64 runs the gatekeeper decodes, by hand, as the gatekeeper's regular expression does

package redact

import (
	"math/rand/v2"
	"regexp"
	"slices"
	"testing"
	"time"
)

// check that previewRunsIn finds the runs [A-Za-z0-9+/]{40,}={0,2} does, in random text of base64 characters, padding and others
func TestPreviewRunsMatchRegexp(t *testing.T) {
	re := regexp.MustCompile(`[A-Za-z0-9+/]{40,}={0,2}`)
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 31))
	const alphabet = "Aa0+/===-_ \n"
	for range 20_000 {
		b := make([]byte, r.IntN(400))
		for i := range b {
			// mostly base64 characters, so runs of 40 and more are common
			if r.IntN(20) == 0 {
				b[i] = alphabet[5+r.IntN(len(alphabet)-5)]
			} else {
				b[i] = alphabet[r.IntN(5)]
			}
		}
		s := string(b)
		var want [][2]int
		for _, at := range re.FindAllStringIndex(s, 7) {
			want = append(want, [2]int{at[0], at[1]})
		}
		if got := previewRunsIn(s, 7); !slices.Equal(got, want) {
			t.Fatalf("%q: got %v, want %v", s, got, want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// the credentials vendors publish in their docs as examples, which are in many CRDs' descriptions and READMEs and grant nothing, so theyre no credential's shape
// each is matched exactly, never by pattern, a key of the same shape that isnt one of them is still a credential, the gatekeeper's list is the same, see internal/gatekeeper/contract/detect.go

package redact

import "strings"

// examples are AWS's two documented access key pairs
var examples = []string{"AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "AKIAI44QH8DHBEXAMPLE", "je7MtGbClwBF/2Zp9Utk/h3yCo8nvbEXAMPLEKEY"}

// withoutExamples gives back v with each example credential's letters and digits written as x, the same length, so spans found in it are spans of v, and what is around an example, like a password after it in a URL, is matched as before
// lower is v in lower case, given back the same way
func withoutExamples(v, lower string) (string, string) {
	if !strings.Contains(v, "EXAMPLE") {
		return v, lower
	}
	for _, e := range examples {
		if strings.Contains(v, e) {
			x := xOut(e)
			v = strings.ReplaceAll(v, e, x)
			lower = strings.ReplaceAll(lower, strings.ToLower(e), x)
		}
	}
	return v, lower
}

// xOut writes each letter and digit of s as x, keeping its slashes and pluses, like a secret key's
func xOut(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '/' || r == '+' {
			return r
		}
		return 'x'
	}, s)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

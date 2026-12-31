// replaces a value judge found a secret in, always whole, a value of many lines too, like a 400-line grafana.ini with one password line
// a value is never spliced, a secret spread over lines, escaped or encoded cant leave a piece of itself behind, and RESTORE.md names the key whose value to supply

package redact

// scrub takes a value judge found a secret in and gives back what takes its place, Placeholder, the value whole
func scrub(string) string {
	return Placeholder
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

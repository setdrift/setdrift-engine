// exports for the tests in package redact_test

package redact

// RunOnName is runOnName, for the run-on parity test
var RunOnName = runOnName

// TableCell is shellmd.TextCell, set by keyforms_test.go, as this package's own tests cant import shellmd
var TableCell func(string) string

// Stops tells if unpack would refuse raw with a full budget, as cut short or too large, for the statistical test of random runs
func Stops(raw []byte) bool {
	b := newBudget()
	unpack(raw, b)
	return b.refused > 0
}

// CutPublic is cutPublic, for the tests of what a proof leaves out and what it holds for the judge
var CutPublic = cutPublic

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests Linear, the check the linear-time tests share

package testguard

import (
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/workcount"
)

// check that Linear passes work that grows with its input, and fails work that grows with its square or that counts nothing
func TestLinear(t *testing.T) {
	linear := func(n int) func() { return func() { workcount.Add(n) } }
	quadratic := func(n int) func() { return func() { workcount.Add(n * n) } }
	if ratio, small, large := Linear(t, "linear", linear(1000), linear(8000), 12, 1<<20, time.Second); ratio != 8 || small != 1000 || large != 8000 {
		t.Errorf("linear work gave %.1f, %d and %d, want 8, 1000 and 8000", ratio, small, large)
	}
	for name, c := range map[string][2]func(){"quadratic": {quadratic(1000), quadratic(8000)}, "uncounted": {func() {}, func() {}}} {
		ft := &failRecorder{TB: t}
		Linear(ft, name, c[0], c[1], 12, 1<<20, time.Second)
		if !ft.failed {
			t.Errorf("%s work passed Linear", name)
		}
	}
}

// failRecorder is a testing.TB that keeps a failure to itself, so a check expected to fail can be seen failing
type failRecorder struct {
	testing.TB
	failed bool
}

// Errorf records the failure
func (f *failRecorder) Errorf(string, ...any) { f.failed = true }

// Logf drops the log
func (f *failRecorder) Logf(string, ...any) {}

// Helper does nothing
func (f *failRecorder) Helper() {}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

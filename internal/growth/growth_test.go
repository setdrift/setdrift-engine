// tests that PerCall times a call by CPU time, and that time spent waiting isnt counted

package growth

import (
	"strings"
	"testing"
	"time"
)

// check that work twice as long takes about twice the CPU time per call, and that sleeping, which spends no CPU, takes next to none
func TestPerCall(t *testing.T) {
	var sink int
	work := func(n int) func() {
		s := strings.Repeat("a", n)
		return func() { sink += strings.Count(s, "a") }
	}
	one, two := PerCall(work(1<<16), 5), PerCall(work(1<<17), 5)
	if r := float64(two) / float64(one); r < 1.2 || r > 4 {
		t.Errorf("twice the work took %.1f times as long, %v and %v", r, one, two)
	}
	if took := PerCall(func() { time.Sleep(20 * time.Millisecond) }, 1); took > 10*time.Millisecond {
		t.Errorf("a 20ms sleep took %v of CPU", took)
	}
	_ = sink
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

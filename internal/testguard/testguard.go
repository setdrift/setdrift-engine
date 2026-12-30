// Package testguard puts a hard memory and CPU time ceiling on the tests that feed the collector or the gatekeeper crafted input, compressed, encoded many layers deep or fanned out,
// so a regression that stops refusing one fails in seconds instead of taking the machine's memory, only tests import it
package testguard

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"runtime/metrics"
	"sync"
	"testing"
	"time"
)

// Process is the memory ceiling for a whole test binary, past it the binary panics, the heaviest package measured, the gatekeeper contract's, peaks at about 400 MiB
const Process = 1536 << 20

// the runtime metrics read, all the memory the Go runtime has mapped, and the heap's objects, live and not yet swept
const (
	totalMem = "/memory/classes/total:bytes"
	heapMem  = "/memory/classes/heap/objects:bytes"
)

// read gives back the named runtime metric's bytes now
func read(name string) uint64 {
	s := []metrics.Sample{{Name: name}}
	metrics.Read(s)
	return s[0].Value.Uint64()
}

// Main runs a package's tests with the process watched, it panics once the runtime has mapped more than limit bytes, call it from TestMain
func Main(m *testing.M, limit uint64) {
	go func() {
		for range time.Tick(5 * time.Millisecond) {
			if got := read(totalMem); got > limit {
				panic(fmt.Sprintf("testguard: the tests mapped %d MiB, past their %d MiB ceiling, a crafted input is no longer refused", got>>20, limit>>20))
			}
		}
	}()
	os.Exit(m.Run())
}

// Guard watches one test's heap and CPU time, it cancels its context when the heap grows past its limit or the CPU time runs out, and panics past twice either,
// so a check that doesn't stop on the context can't keep growing or running, tests using it must not run in parallel, so the heap's growth and the CPU time are the test's own
// it goes by the process's CPU time, which a busy machine doesnt add to, and by wall-clock time only where theres no CPU time to go by, invoking CPU, its defined in cpu_unix.go
type Guard struct {
	Ctx      context.Context
	cancel   context.CancelFunc
	base     uint64
	limit    uint64
	timeout  time.Duration
	mu       sync.Mutex
	peak     uint64
	over     bool
	timedOut bool
	done     chan struct{}
	wg       sync.WaitGroup
}

// Slowdown is how many times slower than a plain run the tests run, 10 with the race detector on, and twice that with coverage on
// a time limit set for a plain run is multiplied by it, invoking Within, so a slow mode never fails a test a plain run passes, the race detector slows CPU time as much as wall-clock time
func Slowdown() time.Duration {
	n := time.Duration(1)
	// checking if the race detector is on, invoking race, its defined in race_on.go and race_off.go
	if race {
		n *= 10
	}
	// checking if coverage is on
	if testing.CoverMode() != "" {
		n *= 2
	}
	return n
}

// Within takes a time limit set for a plain run and gives it back for the mode the tests run in, invoking Slowdown, its defined above
// every CPU time limit in a test that feeds crafted input goes through it, a bound on the work done, bytes allocated or read, needs none
// a test bounds its work or its CPU time, invoking Spent, never its wall-clock time, which a busy machine stretches past any limit
func Within(d time.Duration) time.Duration { return d * Slowdown() }

// Heavy skips a test under the race detector, one that computes on one goroutine for seconds on input sized to the budgets it checks
// the race detector finds nothing in one goroutine and runs it about ten times slower, past the 10 minute package timeout, so CI runs these in its plain step, "Heavy tests without race" in ci.yaml
func Heavy(t testing.TB) {
	t.Helper()
	// checking if the race detector is on, if so the test runs in the plain step instead
	if race {
		t.Skip("one goroutine on budget-sized input, it runs without -race in CI's heavy step")
	}
}

// Spent runs f and gives back the CPU time it took, wall-clock time where theres no CPU time to go by, and the bytes it allocated, both of which a busy machine doesnt add to
// the CPU time is the whole process's, so it counts the garbage collector's work for f too, a test using it must not run in parallel
func Spent(f func()) (time.Duration, uint64) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	before := ms.TotalAlloc
	used := since()
	f()
	took := used()
	runtime.ReadMemStats(&ms)
	return took, ms.TotalAlloc - before
}

// since gives back a func that tells the CPU time used from now, or the wall-clock time where theres no CPU time to go by
func since() func() time.Duration {
	cpu, wall := CPU(), time.Now()
	// checking if theres CPU time to go by, if not its wall-clock time
	if cpu <= 0 {
		return func() time.Duration { return time.Since(wall) }
	}
	return func() time.Duration { return CPU() - cpu }
}

// Start starts a guard of limit bytes and timeout of CPU time, a timeout set for a plain run, invoking Within for the mode the tests run in
func Start(limit uint64, timeout time.Duration) *Guard {
	timeout = Within(timeout)
	runtime.GC()
	g := &Guard{base: read(heapMem), limit: limit, timeout: timeout, done: make(chan struct{})}
	g.Ctx, g.cancel = context.WithCancel(context.Background())
	used := since()
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		tick := time.NewTicker(2 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-g.done:
				return
			case <-tick.C:
			}
			h := read(heapMem)
			grew := h - min(h, g.base)
			took := used()
			g.mu.Lock()
			g.peak = max(g.peak, grew)
			if grew > g.limit {
				g.over = true
				g.cancel()
			}
			// checking if the CPU time ran out, the heap crossing its ceiling first is what the test is told
			if took > timeout && !g.over {
				g.timedOut = true
				g.cancel()
			}
			g.mu.Unlock()
			if took > 2*timeout {
				panic(fmt.Sprintf("testguard: a crafted input's test used past twice its %s of CPU time, without stopping on its context", timeout))
			}
			if grew > 2*g.limit {
				panic(fmt.Sprintf("testguard: a crafted input's test grew the heap %d MiB, past twice its %d MiB ceiling", grew>>20, g.limit>>20))
			}
		}
	}()
	return g
}

// Stop ends the guard and gives back the heap's peak growth, failing t if it crossed the limit or the CPU time ran out
func (g *Guard) Stop(t testing.TB) uint64 {
	t.Helper()
	close(g.done)
	g.wg.Wait()
	g.cancel()
	if g.over {
		t.Errorf("the heap grew %d MiB, past its %d MiB ceiling", g.peak>>20, g.limit>>20)
	}
	if g.timedOut {
		t.Errorf("the test ran out its %s of CPU time", g.timeout)
	}
	return g.peak
}

// Run runs f under a guard and gives back the heap's peak growth, for tests with no context to pass
func Run(t testing.TB, limit uint64, timeout time.Duration, f func()) uint64 {
	t.Helper()
	g := Start(limit, timeout)
	f()
	return g.Stop(t)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// Package testguard puts a hard memory and time ceiling on the tests that feed the collector or the gatekeeper crafted input, compressed, encoded many layers deep or fanned out,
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

// Guard watches one test's heap, it cancels its context when the heap grows past its limit or the time runs out, and panics past twice either,
// so a check that doesn't stop on the context can't keep growing or running, tests using it must not run in parallel, so the heap's growth is the test's own
type Guard struct {
	Ctx    context.Context
	cancel context.CancelFunc
	base   uint64
	limit  uint64
	mu     sync.Mutex
	peak   uint64
	over   bool
	done   chan struct{}
	wg     sync.WaitGroup
}

// Start starts a guard of limit bytes and timeout, ten times the time when slow is true, as with the race detector on
func Start(limit uint64, timeout time.Duration, slow bool) *Guard {
	if slow {
		timeout *= 10
	}
	runtime.GC()
	g := &Guard{base: read(heapMem), limit: limit, done: make(chan struct{})}
	g.Ctx, g.cancel = context.WithTimeout(context.Background(), timeout)
	start := time.Now()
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
			g.mu.Lock()
			g.peak = max(g.peak, grew)
			if grew > g.limit {
				g.over = true
				g.cancel()
			}
			g.mu.Unlock()
			if time.Since(start) > 2*timeout {
				panic(fmt.Sprintf("testguard: a crafted input's test ran past twice its %s, without stopping on its context", timeout))
			}
			if grew > 2*g.limit {
				panic(fmt.Sprintf("testguard: a crafted input's test grew the heap %d MiB, past twice its %d MiB ceiling", grew>>20, g.limit>>20))
			}
		}
	}()
	return g
}

// Stop ends the guard and gives back the heap's peak growth, failing t if it crossed the limit or the time ran out
func (g *Guard) Stop(t testing.TB) uint64 {
	t.Helper()
	close(g.done)
	g.wg.Wait()
	timedOut := g.Ctx.Err() != nil && !g.over
	g.cancel()
	if g.over {
		t.Errorf("the heap grew %d MiB, past its %d MiB ceiling", g.peak>>20, g.limit>>20)
	}
	if timedOut {
		t.Errorf("the test ran out its time")
	}
	return g.peak
}

// Run runs f under a guard and gives back the heap's peak growth, for tests with no context to pass
func Run(t testing.TB, limit uint64, timeout time.Duration, f func()) uint64 {
	t.Helper()
	g := Start(limit, timeout, false)
	f()
	return g.Stop(t)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

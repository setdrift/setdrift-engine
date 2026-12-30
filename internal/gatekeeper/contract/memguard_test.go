// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
// a memory and time ceiling for the tests that check a crafted snapshot, so a regression that lets one through to its check fails in seconds and never takes the machine's memory

package contract

import (
	"context"
	"fmt"
	"runtime"
	"runtime/metrics"
	"sync"
	"testing"
	"time"
)

// heapLive is the runtime metric guarded reads, the bytes of live and not yet swept heap objects
const heapLive = "/memory/classes/heap/objects:bytes"

// heapNow gives back the heap's object bytes now
func heapNow() uint64 {
	s := []metrics.Sample{{Name: heapLive}}
	metrics.Read(s)
	return s[0].Value.Uint64()
}

// guard watches the heap while a test runs a crafted snapshot's check, it cancels the context it gives back when the heap grows past limit over what it was or the time runs out,
// and panics past twice the limit or the time, so a check that doesn't stop on the context can't keep growing or running, stop gives back the peak growth and fails the test if it crossed the limit
type guard struct {
	ctx    context.Context
	cancel context.CancelFunc
	base   uint64
	limit  uint64
	mu     sync.Mutex
	peak   uint64
	over   bool
	done   chan struct{}
	wg     sync.WaitGroup
}

// guarded starts a guard of limit bytes and timeout, the tests stay serial in this package, so the heap's growth is the test's own
func guarded(t *testing.T, limit uint64, timeout time.Duration) *guard {
	t.Helper()
	if raceOn {
		timeout *= 10
	}
	runtime.GC()
	g := &guard{base: heapNow(), limit: limit, done: make(chan struct{})}
	g.ctx, g.cancel = context.WithTimeout(context.Background(), timeout)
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
			h := heapNow()
			grew := h - min(h, g.base)
			g.mu.Lock()
			g.peak = max(g.peak, grew)
			if grew > g.limit {
				g.over = true
				g.cancel()
			}
			g.mu.Unlock()
			if time.Since(start) > 2*timeout {
				panic(fmt.Sprintf("a crafted snapshot's check ran past twice its %s, without stopping on its context", timeout))
			}
			if grew > 2*g.limit {
				panic(fmt.Sprintf("a crafted snapshot's check grew the heap %d MiB, past twice its %d MiB ceiling", grew>>20, g.limit>>20))
			}
		}
	}()
	return g
}

// stop ends the guard and gives back the peak growth, failing the test if it crossed the limit or the time ran out
func (g *guard) stop(t *testing.T) uint64 {
	t.Helper()
	close(g.done)
	g.wg.Wait()
	timedOut := g.ctx.Err() != nil && !g.over
	g.cancel()
	if g.over {
		t.Errorf("the heap grew %d MiB, past its %d MiB ceiling", g.peak>>20, g.limit>>20)
	}
	if timedOut {
		t.Errorf("the check ran out its time")
	}
	return g.peak
}

// check that the guard cancels a check that grows past its ceiling, so the guard itself can't pass a regression
func TestGuardCancels(t *testing.T) {
	g := guarded(&testing.T{}, 8<<20, time.Minute)
	var hold [][]byte
	for g.ctx.Err() == nil && len(hold) < 64 {
		hold = append(hold, make([]byte, 1<<20))
		time.Sleep(3 * time.Millisecond)
	}
	if g.ctx.Err() == nil {
		t.Fatalf("64 MiB held, the guard didn't cancel at 8 MiB")
	}
	close(g.done)
	g.wg.Wait()
	_ = hold
}

// the ceiling and time for checking a crafted snapshot of as many costliest manifests as fit, which the prescan refuses before its check:
// decompressing and unmarshaling the body and the prescan's peeks grew the heap, garbage not yet collected included, 245 to 312 MiB on the Studio, so a ceiling at about twice that fails a check that runs on past the prescan within seconds
const (
	craftedCeiling = 512 << 20
	craftedTime    = 10 * time.Second
)

// the ceiling and time for checking one manifest as large as may be of any shape, real-looking or crafted, which reads at most about 11 MiB
const (
	oneCeiling = 128 << 20
	oneTime    = 30 * time.Second
)

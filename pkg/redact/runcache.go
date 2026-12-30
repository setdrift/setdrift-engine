// keeps the words and pieces one run of the redactor judged not a secret, so the same words in every config file are judged once a run,
// and drops them when the run ends, so a long-running agent holds none between snapshots

package redact

import (
	"strings"
	"sync"
	"sync/atomic"
)

const (
	// maxPlainWords is the most words, and the most pieces, a run keeps, so a run holds at most about 2 x maxPlainWords x (maxPlainWord + an entry's 100 or so bytes)
	maxPlainWords = 1 << 14
	// maxPlainWord is the longest word or piece a run keeps, a longer one is rarely seen twice
	maxPlainWord = 64
)

// judgedSet is a set of strings judged not a secret, up to maxPlainWords of them, safe for the goroutines of one run
type judgedSet struct {
	m sync.Map
	n atomic.Int64
}

// has tells if s is in the set
func (j *judgedSet) has(s string) bool {
	_, ok := j.m.Load(s)
	return ok
}

// add puts s in the set, while its no longer than maxPlainWord and theres room, a slot is taken before the store so the set never holds more than maxPlainWords
func (j *judgedSet) add(s string) {
	if len(s) > maxPlainWord {
		return
	}
	for {
		n := j.n.Load()
		if n >= maxPlainWords {
			return
		}
		if j.n.CompareAndSwap(n, n+1) {
			break
		}
	}
	if _, loaded := j.m.LoadOrStore(strings.Clone(s), struct{}{}); loaded {
		j.n.Add(-1)
	}
}

// runCache is what a run keeps: words judgeWord judged with nothing decoded, and pieces that are neither a part nor a loose part
type runCache struct {
	words, fillers judgedSet
}

var (
	// runs counts the runs going, the cache lives while one is
	runs struct {
		sync.Mutex
		n int
	}
	// cache is the runs' cache, nil when no run is going, then nothing is kept
	cache atomic.Pointer[runCache]
)

// BeginRun starts a run of the redactor, a snapshot's, and gives back the func that ends it; the cache is made when the first run starts and dropped when the last ends
// runs going at once share it, its only words judged not a secret by the word alone, so what one run kept holds for another
// redaction outside a run, like Object called alone, keeps nothing, and judges the same
func BeginRun() (end func()) {
	runs.Lock()
	if runs.n++; runs.n == 1 {
		cache.Store(&runCache{})
	}
	runs.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			runs.Lock()
			if runs.n--; runs.n == 0 {
				cache.Store(nil)
			}
			runs.Unlock()
		})
	}
}

// plainWord tells if w is a word the run judged not a secret
func plainWord(w string) bool {
	c := cache.Load()
	return c != nil && c.words.has(w)
}

// keepPlainWord keeps w as a word the run judged not a secret
func keepPlainWord(w string) {
	if c := cache.Load(); c != nil {
		c.words.add(w)
	}
}

// fillerPiece tells if p is a piece the run found a filler
func fillerPiece(p string) bool {
	c := cache.Load()
	return c != nil && c.fillers.has(p)
}

// keepFillerPiece keeps p as a piece the run found a filler
func keepFillerPiece(p string) {
	if c := cache.Load(); c != nil {
		c.fillers.add(p)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

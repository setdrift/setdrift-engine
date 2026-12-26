// decides when a burst of cluster changes has settled, so a rollout of many objects becomes one snapshot and not hundreds

package agent

import "time"

// settle tracks the changes since the last snapshot, and gives the time a snapshot is due
// a change makes one due after quiet with no further change, and maxWait after the first change at the latest, so a cluster that never goes quiet still gets snapshots
type settle struct {
	// how long the cluster must stay quiet
	quiet time.Duration
	// the longest a change waits for its snapshot
	maxWait time.Duration
	// the first and the last change since the last snapshot, zero when there was none
	first, last time.Time
}

// change takes the time of a change and records it
func (s *settle) change(now time.Time) {
	// checking if this is the first change since the last snapshot, if so the max wait starts now
	if s.first.IsZero() {
		s.first = now
	}
	s.last = now
}

// due gives back when a snapshot is due, and false when no change is waiting
func (s *settle) due() (time.Time, bool) {
	if s.first.IsZero() {
		return time.Time{}, false
	}
	at := s.last.Add(s.quiet)
	// checking if the quiet time runs past the max wait, if so the max wait wins
	if limit := s.first.Add(s.maxWait); s.maxWait > 0 && at.After(limit) {
		at = limit
	}
	return at, true
}

// reset forgets the changes, a snapshot was taken
func (s *settle) reset() { s.first, s.last = time.Time{}, time.Time{} }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

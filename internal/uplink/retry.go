// spaces out tries after a failure: jitter so agents that failed together dont come back together, and ingest's Retry-After honored

package uplink

import (
	"errors"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// maxRetryAfter caps how long one Retry-After holds the agent back, so a wrong header cant stall it for the buffer's whole life
const maxRetryAfter = time.Hour

// waitError is a failure ingest asked the agent not to repeat for wait
type waitError struct {
	err  error
	wait time.Duration
}

func (e *waitError) Error() string { return e.err.Error() }
func (e *waitError) Unwrap() error { return e.err }

// retryAfter reads the Retry-After of a 429 or 503, in seconds or as an HTTP date, capped at maxRetryAfter
// zero when the answer is another status, or the header is missing, unreadable or already past
func retryAfter(res *http.Response, now time.Time) time.Duration {
	if res.StatusCode != http.StatusTooManyRequests && res.StatusCode != http.StatusServiceUnavailable {
		return 0
	}
	h := strings.TrimSpace(res.Header.Get("Retry-After"))
	if h == "" {
		return 0
	}
	var d time.Duration
	if secs, err := strconv.ParseInt(h, 10, 64); err == nil || errors.Is(err, strconv.ErrRange) {
		// checked before multiplying, so a huge value, even one past int64, caps rather than overflowing into a short wait
		if err != nil || secs > int64(maxRetryAfter/time.Second) {
			if secs < 0 {
				return 0
			}
			return maxRetryAfter
		}
		d = time.Duration(secs) * time.Second
	} else if at, err := http.ParseTime(h); err == nil {
		d = at.Sub(now)
	}
	return min(max(d, 0), maxRetryAfter)
}

// WithRetryAfter gives back err carrying the Retry-After of res, when res is a 429 or 503 that has one, so Wait holds off at least that long
// the gatekeeper's answers to the collector carry one too, so the collector waits as the gatekeeper does
func WithRetryAfter(err error, res *http.Response, now time.Time) error {
	if wait := retryAfter(res, now); wait > 0 {
		return &waitError{err: err, wait: wait}
	}
	return err
}

// Wait gives how long to hold off after a failed send, d jittered, and at least what ingest asked for when err carries a Retry-After
func Wait(err error, d time.Duration) time.Duration {
	wait := jitter(d)
	var we *waitError
	if errors.As(err, &we) {
		wait = max(wait, asked(we.wait))
	}
	return wait
}

// jitter gives a wait between half and all of d, so a fleet that failed at once spreads out
func jitter(d time.Duration) time.Duration {
	if d < 2 {
		return d
	}
	return d/2 + rand.N(d/2+1)
}

// asked gives a wait of d, the Retry-After ingest asked for, plus up to a tenth more, never less than asked and never past maxRetryAfter
func asked(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	return min(d+rand.N(d/10+1), max(d, maxRetryAfter))
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

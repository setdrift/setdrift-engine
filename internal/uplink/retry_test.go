// tests reading Retry-After and the jitter on waits

package uplink

import (
	"net/http"
	"testing"
	"time"
)

// check that Retry-After is read in seconds and as a date, only on 429 and 503, and capped
func TestRetryAfter(t *testing.T) {
	now := time.Unix(1765900000, 0)
	for _, c := range []struct {
		status int
		header string
		want   time.Duration
	}{
		{http.StatusTooManyRequests, "60", time.Minute},
		{http.StatusServiceUnavailable, " 5 ", 5 * time.Second},
		{http.StatusServiceUnavailable, now.Add(2 * time.Minute).UTC().Format(http.TimeFormat), 2 * time.Minute},
		{http.StatusServiceUnavailable, now.Add(-time.Minute).UTC().Format(http.TimeFormat), 0},
		{http.StatusTooManyRequests, "86400", maxRetryAfter},
		{http.StatusTooManyRequests, "99999999999999999", maxRetryAfter},
		{http.StatusTooManyRequests, "99999999999999999999", maxRetryAfter},
		{http.StatusTooManyRequests, "-99999999999999999999", 0},
		{http.StatusTooManyRequests, "-5", 0},
		{http.StatusTooManyRequests, "soon", 0},
		{http.StatusTooManyRequests, "", 0},
		{http.StatusInternalServerError, "60", 0},
	} {
		res := &http.Response{StatusCode: c.status, Header: http.Header{}}
		if c.header != "" {
			res.Header.Set("Retry-After", c.header)
		}
		if got := retryAfter(res, now); got != c.want {
			t.Errorf("%d Retry-After %q: %s, want %s", c.status, c.header, got, c.want)
		}
	}
}

// check that jitter stays between half and all of the wait, asked never goes under the wait, and both vary
func TestJitter(t *testing.T) {
	seen := map[time.Duration]bool{}
	for range 200 {
		j := jitter(time.Minute)
		if j < 30*time.Second || j > time.Minute {
			t.Fatalf("jitter(1m) = %s", j)
		}
		seen[j] = true
		if a := asked(time.Minute); a < time.Minute || a > 66*time.Second {
			t.Fatalf("asked(1m) = %s", a)
		}
	}
	if len(seen) < 2 {
		t.Fatal("jitter gave the same wait every time")
	}
	if asked(maxRetryAfter) != maxRetryAfter {
		t.Fatal("asked went past maxRetryAfter")
	}
	if jitter(0) != 0 || asked(0) != 0 {
		t.Fatal("a zero wait changed")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

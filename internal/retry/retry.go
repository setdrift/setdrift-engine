// Package retry sends an HTTP request again when the server is throttling or briefly down, a 429 or a 503, waiting as long as its Retry-After asks
// the tries and the waits are bounded, so a cloud read stays inside its deadline, and the context ends any wait at once
package retry

import (
	"context"
	"net/http"
	"strconv"
	"time"
)

// Attempts is how many times a request is sent at most, the first try and two more
const Attempts = 3

// MaxWait is the longest one wait gets, whatever Retry-After asks, so one throttled call can't use up the read's deadline
const MaxWait = 10 * time.Second

// wait sleeps for d or until ctx ends, a variable so tests don't sleep
var wait = func(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Do takes the context and a func that makes and sends the request, called again for each try so a body is sent whole each time
// it gives back the first answer that isnt a 429 or 503, or the last one after Attempts tries
func Do(ctx context.Context, send func() (*http.Response, error)) (*http.Response, error) {
	backoff := time.Second
	for try := 1; ; try++ {
		resp, err := send()
		// checking if theres an answer to try again on, a 429 or 503 with tries left
		if err != nil || try == Attempts || resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != http.StatusServiceUnavailable {
			return resp, err
		}
		// invoking After to read how long the server asked to wait, its defined below
		d := After(resp.Header.Get("Retry-After"), time.Now(), backoff)
		_ = resp.Body.Close()
		if err := wait(ctx, d); err != nil {
			return nil, err
		}
		backoff *= 2
	}
}

// After takes a Retry-After header, now and the wait to use without one, and gives back how long to wait, at most MaxWait
// the header is seconds or an HTTP date
func After(header string, now time.Time, otherwise time.Duration) time.Duration {
	d := otherwise
	// checking if its seconds, else a date
	if s, err := strconv.Atoi(header); err == nil && s >= 0 {
		d = time.Duration(s) * time.Second
	} else if t, err := http.ParseTime(header); err == nil {
		d = max(t.Sub(now), 0)
	}
	return min(d, MaxWait)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// checks that a 429 or 503 is sent again after its Retry-After, a bounded number of times, and that other answers aren't

package retry

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// answer gives back a response with the status and Retry-After given
func answer(status int, after string) *http.Response {
	h := http.Header{}
	if after != "" {
		h.Set("Retry-After", after)
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(""))}
}

// check the tries and the waits for each kind of answer
func TestDo(t *testing.T) {
	var waited []time.Duration
	wait = func(_ context.Context, d time.Duration) error { waited = append(waited, d); return nil }
	defer func() { wait = waitDefault }()
	for _, c := range []struct {
		name    string
		answers []*http.Response
		tries   int
		status  int
		waits   []time.Duration
	}{
		{"ok first time", []*http.Response{answer(200, "")}, 1, 200, nil},
		{"throttled then ok, waiting what it asks", []*http.Response{answer(429, "2"), answer(200, "")}, 2, 200, []time.Duration{2 * time.Second}},
		{"down twice, backing off", []*http.Response{answer(503, ""), answer(503, ""), answer(200, "")}, 3, 200, []time.Duration{time.Second, 2 * time.Second}},
		{"throttled every time, the last answer given back", []*http.Response{answer(429, ""), answer(429, ""), answer(429, ""), answer(200, "")}, 3, 429,
			[]time.Duration{time.Second, 2 * time.Second}},
		{"a long Retry-After capped", []*http.Response{answer(429, "3600"), answer(200, "")}, 2, 200, []time.Duration{MaxWait}},
		{"forbidden isn't tried again", []*http.Response{answer(403, ""), answer(200, "")}, 1, 403, nil},
	} {
		waited = nil
		tries := 0
		resp, err := Do(context.Background(), func() (*http.Response, error) { tries++; return c.answers[tries-1], nil })
		if err != nil || resp.StatusCode != c.status || tries != c.tries || len(waited) != len(c.waits) {
			t.Errorf("%s: got %d tries, status %v, waits %v, %v", c.name, tries, resp.StatusCode, waited, err)
			continue
		}
		for i := range waited {
			if waited[i] != c.waits[i] {
				t.Errorf("%s: waits %v, want %v", c.name, waited, c.waits)
			}
		}
	}
}

// check that an ended context ends the wait and the tries
func TestDoContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tries := 0
	if _, err := Do(ctx, func() (*http.Response, error) { tries++; return answer(429, "1"), nil }); err == nil || tries != 1 {
		t.Errorf("got %d tries, %v", tries, err)
	}
}

// check that a Retry-After date counts from now
func TestAfterDate(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	if got := After(now.Add(5*time.Second).Format(http.TimeFormat), now, time.Second); got != 5*time.Second {
		t.Errorf("got %v", got)
	}
}

// waitDefault is the real wait, put back after a test swaps it
var waitDefault = wait

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

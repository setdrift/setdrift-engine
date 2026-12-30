// checks which end of which context the first request's failure is told as

package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// passedDeadline is a context whose deadline has passed and whose timer hasnt fired, so its Err is still nil
type passedDeadline struct{ context.Context }

func (passedDeadline) Deadline() (time.Time, bool) { return time.Now().Add(-time.Millisecond), true }

// check that only the request's passed deadline is told as no answer, a cancel isnt, and an answer or the caller's end wins
func TestUnreachableContexts(t *testing.T) {
	running := context.Background()
	canceled, cancel := context.WithCancel(running)
	cancel()
	late := passedDeadline{running}
	broken := errors.New("broken")
	for _, c := range []struct {
		name      string
		ctx, rctx context.Context
		err       error
		want      string
	}{
		{"the request's deadline", running, late, broken, "no answer in"},
		{"a cancel after the caller's check", running, canceled, broken, "the request failed"},
		{"an answer past the deadline", running, late, apierrors.NewUnauthorized("no"), "401 Unauthorized"},
		{"the caller's cancel", canceled, canceled, broken, context.Canceled.Error()},
		{"the caller's deadline", late, late, broken, context.DeadlineExceeded.Error()},
		{"neither ended", running, running, broken, "the request failed"},
	} {
		// invoking unreachable, its defined in kubeconfig.go
		if got := unreachable(c.ctx, c.rctx, c.err, "prod", "https://x").Error(); !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

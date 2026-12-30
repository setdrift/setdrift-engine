// Package deadline tells if a request's contexts ended, so an error that surfaces as one ends is reported as the deadline or the cancel, never as a bad answer
// a context's Err can lag the end two ways: a parent's cancel closes its Done before its children are canceled, and a deadline passes before its timer fires
// either way the request can fail, or a server can end its answer cleanly, while Err is still nil
package deadline

import (
	"context"
	"time"
)

// Err takes a request's contexts, the caller's first and then those made from it, and gives back why they ended, or nil while none has
// thats the first one's own error, or DeadlineExceeded for one whose deadline has passed though its timer hasnt fired yet
func Err(ctxs ...context.Context) error {
	for _, c := range ctxs {
		if err := c.Err(); err != nil {
			return err
		}
	}
	now := time.Now()
	for _, c := range ctxs {
		if d, ok := c.Deadline(); ok && !now.Before(d) {
			return context.DeadlineExceeded
		}
	}
	return nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

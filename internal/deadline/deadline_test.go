// tests that a context that ended is told as ended in both moments its Err still says nil

package deadline

import (
	"context"
	"errors"
	"testing"
	"time"
)

// passed is a context whose deadline has passed and whose timer hasnt fired, so its Err is still nil
type passed struct{ context.Context }

func (passed) Deadline() (time.Time, bool) { return time.Now().Add(-time.Millisecond), true }

// lagging is a child whose parent ended but who hasnt been canceled yet
type lagging struct{ context.Context }

func (lagging) Err() error { return nil }

// check each way a context ends, and that one still running gives nil
func TestErr(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	running, stop := context.WithTimeout(context.Background(), time.Hour)
	defer stop()
	cases := []struct {
		name string
		ctxs []context.Context
		want error
	}{
		{"running", []context.Context{context.Background(), running}, nil},
		{"canceled", []context.Context{canceled}, context.Canceled},
		{"the deadline passed before its timer fired", []context.Context{passed{context.Background()}}, context.DeadlineExceeded},
		{"the parent canceled before its child", []context.Context{canceled, lagging{canceled}}, context.Canceled},
		{"the parent's deadline passed, the child's is later", []context.Context{passed{context.Background()}, running}, context.DeadlineExceeded},
	}
	for _, c := range cases {
		if got := Err(c.ctxs...); !errors.Is(got, c.want) || (got == nil) != (c.want == nil) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

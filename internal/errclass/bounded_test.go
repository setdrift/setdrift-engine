package errclass

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"testing"
)

// loop unwraps to itself
type loop struct{}

func (loop) Error() string   { return "loop" }
func (l loop) Unwrap() error { return l }

// check the chain's limits, and each way in gives a named result for a chain with no end
func TestBounded(t *testing.T) {
	err := errors.New("boom")
	for range maxDepth {
		err = fmt.Errorf("a: %w", err)
	}
	if !Bounded(err) || Bounded(fmt.Errorf("a: %w", err)) || !Bounded(nil) {
		t.Error("depth limit")
	}
	wide := make([]error, maxChain-1)
	for i := range wide {
		wide[i] = context.Canceled
	}
	if !Bounded(errors.Join(wide...)) || Bounded(errors.Join(append(wide, context.Canceled)...)) {
		t.Error("size limit")
	}
	ue := &url.Error{Op: "Get", URL: "https://h.acme.test/x", Err: loop{}}
	for name, got := range map[string]string{"URL": URL(ue, Network), "Network": Replace(ue, Network), "Replace": Replace(loop{}, Network)} {
		if want := map[string]string{"URL": "url.Error", "Network": "url.Error", "Replace": "errclass.loop"}[name]; got != "error ("+want+", its chain too deep, left out)" {
			t.Errorf("%s gives %q", name, got)
		}
	}
	if c, h := Transport(loop{}); c != "other" || h != "" || Text(loop{}) != "other" {
		t.Errorf("%q %q", c, h)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

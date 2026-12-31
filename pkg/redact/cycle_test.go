package redact

import (
	"errors"
	"fmt"
	"runtime/debug"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/internal/errclass"
)

// selfErr wraps itself
type selfErr struct{}

func (e *selfErr) Error() string { return "loop" }
func (e *selfErr) Unwrap() error { return e }

// pairErr wraps itself twice, a tree that doubles at each step
type pairErr struct{}

func (e *pairErr) Error() string   { return "pair" }
func (e *pairErr) Unwrap() []error { return []error{e, e} }

// listErr is a list holding itself
type listErr struct{}

func (e *listErr) Error() string   { return "list" }
func (e *listErr) Errors() []error { return []error{e} }

// endless gives a new error each time its unwrapped
type endless struct{ n int }

func (e endless) Error() string { return "endless" }
func (e endless) Unwrap() error { return endless{e.n + 1} }

// ringErr is one of two that wrap each other
type ringErr struct{ next *ringErr }

func (e *ringErr) Error() string { return "ring" }
func (e *ringErr) Unwrap() error { return e.next }

// check a chain with no end gives a named result everywhere an error is turned into text, never a hang or a stack overflow
func TestEndlessChain(t *testing.T) {
	// a stack ceiling, so a lost limit fails here at once instead of taking the machine's memory
	defer debug.SetMaxStack(debug.SetMaxStack(32 << 20))
	a, b := &ringErr{}, &ringErr{}
	a.next, b.next = b, a
	for n, e := range map[string]error{"self": &selfErr{}, "pair": &pairErr{}, "list": &listErr{}, "endless": endless{}, "ring": a} {
		for wn, w := range map[string]error{"bare": e, "wrapped": fmt.Errorf("a: %w", e), "joined": errors.Join(errors.New("x"), e)} {
			t.Run(n+" "+wn, func(t *testing.T) {
				for what, got := range map[string]string{
					"Scrub":     Scrub(w),
					"ErrorText": ErrorText(w),
					"Described": Described(w).Error(),
					"Replace":   errclass.Replace(w, errclass.Network),
					"Text":      errclass.Text(w),
				} {
					if what != "Scrub" && what != "Replace" {
						if got != "other" {
							t.Errorf("%s gives %q", what, got)
						}
					} else if !strings.Contains(got, "chain too deep") {
						t.Errorf("%s gives %q", what, got)
					}
				}
			})
		}
	}
}

// check a long chain under the limit is still read whole
func TestDeepChainKept(t *testing.T) {
	err := errors.New("boom")
	for range 40 {
		err = fmt.Errorf("a: %w", err)
	}
	if got := Scrub(err); got != strings.Repeat("a: ", 40)+"boom" {
		t.Errorf("%q", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// Package shapes holds each way code can turn an error into text as it is, for rawerr's test
// each line that does ends in a want comment, and rawerr must find exactly those
package shapes

import (
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"strings"

	"github.com/go-logr/logr"
	"github.com/spf13/cobra"
	"k8s.io/klog/v2"
)

// apiErr is an error of another type than error itself, told by its Error method alone
type apiErr struct{ msg string }

// Error is the error's own text, which rawerr skips
func (e *apiErr) Error() string { return "api: " + e.msg + fmt.Sprint(e) }

// scrub stands in for redact.Scrub, an error given as an error isnt printed
func scrub(err error) string { _ = err; return "scrubbed" }

// shapes is every way, one a line
func shapes(err error, e *apiErr, l *slog.Logger, lr logr.Logger, cmd *cobra.Command, w io.Writer, sb *strings.Builder) {
	fmt.Println(err)                                  // want 1 Println as any
	l.Warn("x", "error", fmt.Sprintf("%v", err))      // want 2 Sprintf
	l.Warn("x", "error", "read: "+err.Error())        // want 3 concatenated Error
	msg := err.Error()                                // want 4 Error alone
	l.Info("x", slog.Any("error", err))               // want 5 slog.Any
	log.Fatal(err)                                    // want 6 log.Fatal
	log.Fatalf("x: %v", err)                          // want 7 log.Fatalf
	log.Panic(e)                                      // want 8 log.Panic, an error of its own type
	panic(err)                                        // want 9 panic
	cmd.PrintErrln(err)                               // want 10 cobra's PrintErrln
	_, _ = w.Write([]byte(e.Error()))                 // want 11 Write of Error
	sb.WriteString(err.Error())                       // want 12 WriteString of Error
	klog.ErrorS(err, "x")                             // want 13 klog takes it as an error
	lr.Error(err, "x")                                // want 14 logr takes it as an error
	l.Error("x", "error", err)                        // want 15 slog's level takes it as any
	_ = os.WriteFile("f", []byte(err.Error()), 0o600) // want 16 a file written with it
	_ = map[string]any{"error": err}                  // want 17 put in a map as any
	_ = []any{e}                                      // want 18 put in a list as any
	var v any = err                                   // want 19 assigned as any
	_ = any(err)                                      // want 20 converted to any
	_ = struct{ V any }{V: err}                       // want 21 put in a field as any
	_, _, _ = msg, v, fmt.Sprint(errors.New("x"))     // want 22 Sprint of a new error
	_ = fmt.Errorf("reading: %v", err)                // want 23 put in a new error's text with %v
	_ = fmt.Errorf("%d: %s", 1, e)                    // want 24 put in a new error's text with %s
	v = e                                             // want 25 assigned to an any already declared

	// what rawerr leaves, an error kept an error or given to a function that takes one
	_ = fmt.Errorf("reading: %w", err)
	_ = errors.Is(err, io.EOF)
	_ = scrub(err)
	l.Warn("x", "error", scrub(err))
	_ = errors.Join(err, e)
	var keep error = e
	_ = keep
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// Package shapes holds each way code can turn an error into text as it is, for rawerr's test
// each line that does ends in a want comment, and rawerr must find exactly those
package shapes

import (
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"strings"

	"github.com/aws/smithy-go"

	"github.com/go-logr/logr"
	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/klog/v2"
)

// apiErr is an error of another type than error itself, told by its Error method alone
type apiErr struct{ msg string }

// Error is the error's own text, which rawerr skips
func (e *apiErr) Error() string { return "api: " + e.msg + fmt.Sprint(e) }

// holder is a struct holding an error, printing it prints the error's text
type holder struct{ err error }

// nested holds a struct that holds an error
type nested struct{ h holder }

// hc is a holder with a method, so it can go in coded, its error exported, where fmt calls Error
type hc struct{ Err error }

// Code gives a code, never the error's text
func (hc) Code() string { return "x" }

// rd is a holder that reads, so it can go in io.Reader, its error a value type, which fmt prints field by field even unexported
type rd struct{ err valErr }

// Read gives the error it holds
func (r rd) Read([]byte) (int, error) { return 0, r.err }

// valErr is an error that isnt a pointer
type valErr struct{ msg string }

// Error is the error's own text
func (v valErr) Error() string { return v.msg }

// quiet is a reader holding its error unexported behind the error interface, fmt prints only its address, like a library's reader
type quiet struct{ err error }

// Read gives the error it holds
func (q *quiet) Read([]byte) (int, error) { return 0, q.err }

// coded is an interface that isnt an error, errors.As can fill one with an error all the same
type coded interface{ Code() string }

// lg is a logger of its own whose Error method isnt an error's, its body is checked
type lg struct{}

func (lg) Error(msg string, err error) {
	fmt.Println(msg, err) // want 38 a method named Error that isnt an error's
}

// show is a generic func that prints what its given
func show[T any](v T) { fmt.Println(v) }

// two gives back an error with another value
func two(err error) (error, int) { return err, 1 }

// asAny gives back an error as any
func asAny(err error) any {
	return err // want 29 returned into an any result
}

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
	f := err.Error                                    // want 26 the Error method taken as a value
	_ = error.Error(err)                              // want 27 the Error method as an expression
	show(err)                                         // want 28 given to a generic func for a type parameter
	ch := make(chan any, 1)
	ch <- err                       // want 30 sent on a chan any
	fmt.Println(holder{err})        // want 31 a struct holding it
	fmt.Println([]error{err})       // want 32 a slice holding it
	fmt.Println(map[string]error{}) // want 33 a map holding it
	fmt.Println(&holder{err})       // want 34 a pointer to a struct holding it
	var m coded
	_ = errors.As(err, &m)
	fmt.Println(m)               // want 35 a variable errors.As filled
	lf := klog.ErrorS            // want 36 a logging function taken as a value
	v, _ = two(err)              // want 37 a tuple assigned into an any
	_ = map[any]string{err: "x"} // want 39 a map key
	_ = struct{ V any }{err}     // want 40 a positional field
	print(err)                   // want 41 print
	println(e)                   // want 42 println
	format := "x: %w"
	_ = fmt.Errorf(format, err)          // want 43 a format that isnt a constant
	_ = fmt.Errorf("%[1]w", err)         // want 44 a format that picks arguments by index
	_ = fmt.Errorf("%*d %v", 3, 4, err)  // want 45 a width from an argument, then %v
	panic(&holder{err})                  // want 46 panic given a value holding it
	show[error](err)                     // want 47 a generic func given its type argument
	_ = fmt.Errorf("a %v", holder{err})  // want 48 fmt.Errorf given a struct holding it
	_ = fmt.Errorf("a %v", []error{err}) // want 49 fmt.Errorf given a slice holding it
	_ = fmt.Errorf("a %w", holder{err})  // want 50 fmt.Errorf given a holder for %w, which prints %!w(...)
	l.Info("x", "h", holder{err})        // want 51 slog given a struct holding it
	l.Info("x", "h", map[string]error{}) // want 52 slog given a map holding it
	klog.InfoS("x", "h", &holder{err})   // want 53 klog given a pointer to a struct holding it
	lr.Info("x", "h", []error{err})      // want 54 logr given a slice holding it
	log.Printf("x %v", nested{})         // want 55 log given a nested struct holding it
	var c coded = hc{err}                // want 56 a holder put in an interface with methods
	var r io.Reader = rd{valErr{"x"}}    // want 57 a holder put in io.Reader
	fmt.Println(c, r)
	_ = []coded{hc{err}}                // want 58 a holder put in a list of an interface with methods
	_ = fmt.Sprintf("%+v", holder{err}) // want 59 Sprintf given a holder for %+v
	_, _ = f, lf

	// what rawerr leaves, an error kept an error or given to a function that takes one
	_ = fmt.Errorf("reading: %w", err)
	_ = errors.Is(err, io.EOF)
	_ = scrub(err)
	l.Warn("x", "error", scrub(err))
	_ = errors.Join(err, e)
	var keep error = e
	_ = keep
	_ = fmt.Errorf("%*d %w", 3, 4, err)
	_ = fmt.Errorf("100%% %w", err)
	fmt.Println(nil)
	_ = io.MultiReader(strings.NewReader("x"))
	_ = []error{err}
	var q io.Reader = &quiet{err}
	_ = q
}

// logsInside logs what it wraps from its own Error method
type logsInside struct{ inner error }

// Error logs, so nothing in it is taken as its text alone
func (e logsInside) Error() string {
	log.Println(e.inner)                    // want 60 a log inside an Error method
	_, _ = fmt.Fprintln(os.Stderr, e.inner) // want 61 a print inside an Error method
	s := e.inner.Error()                    // want 62 an Error method that prints gets no leave
	fmt.Println(s)
	return "x"
}

// handsOn hands the text of what it wraps to another function
type handsOn struct{ inner error }

// report stands in for a function that logs a string
func report(string) {}

// Error gives the text away
func (e handsOn) Error() string {
	report(e.inner.Error()) // want 63 an Error method that hands the text on
	return "x"
}

// composes only builds its own text
type composes struct{ inner error }

// Error builds its text every way, none of them printed
func (e composes) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "a %v", e.inner)
	b.WriteString(e.inner.Error())
	s := e.inner.Error()
	return b.String() + s + fmt.Sprintf("%s %v", e.inner.Error(), e.inner) + strings.TrimSpace(e.inner.Error()) + fmt.Errorf("x: %w", e.inner).Error()
}

// stringer is an interface an error can be asserted to
type stringer interface{ String() string }

// raw is each way of reading the text an error carries beside its Error method
func raw(err error, fe *field.Error, te *yaml.TypeError, se *apierrors.StatusError, st apierrors.APIStatus, ue *url.Error, ee *exec.ExitError, ae smithy.APIError, s metav1.Status) []string {
	var out []string
	out = append(out, se.ErrStatus.Message)        // want 64 the status error's message
	out = append(out, st.Status().Message)         // want 65 the API status's message
	out = append(out, ue.URL)                      // want 66 a request error's URL
	out = append(out, string(ee.Stderr))           // want 67 a command's stderr
	out = append(out, ae.ErrorMessage())           // want 68 the AWS error's message
	out = append(out, s.String())                  // want 69 the whole status as text
	out = append(out, s.Details.Causes[0].Message) // want 70 a cause's message
	out = append(out, err.(stringer).String())     // want 71 an asserted Stringer
	fmt.Println(s)                                 // want 72 the status printed
	fmt.Println(se.ErrStatus)                      // want 73 the status error's status printed
	if v, ok := err.(stringer); ok {
		out = append(out, v.String()) // want 74 a variable a type assertion filled
		fmt.Println(v)                // want 75 printed
	}
	switch v := err.(type) {
	case stringer:
		out = append(out, v.String()) // want 76 a type switch's variable
	}
	if v, ok := errors.AsType[*url.Error](err); ok {
		out = append(out, v.URL) // want 77 errors.AsType
	}
	out = append(out, te.Errors...) // want 78 a yaml error's list of messages
	fmt.Println(fe.BadValue)        // want 79 the value a field error holds
	// a field thats not text, or set rather than read, is left
	_ = s.Code
	_ = ue.Timeout()
	s.Message = "shop"
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

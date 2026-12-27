// holds the helpers the command tests share

package main

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"
)

// corpusInput is the input of the basic corpus case, manifests the tests export with --from-dir
var corpusInput = filepath.Join("..", "..", "testdata", "corpus", "basic", "input")

// runCmd takes command line args, runs setdrift with them on a fresh command tree and gives back what it printed to stdout and stderr, so tests can check output without a real terminal
func runCmd(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var out, errOut bytes.Buffer
	// invoking newRootCmd for a fresh command tree, its defined in main.go
	root := newRootCmd()
	root.SetOut(&out)
	root.SetErr(&errOut)
	// invoking execute as main does, so --exit-code statuses come out the same, its defined in main.go
	err = execute(context.Background(), root, args)
	return out.String(), errOut.String(), err
}

// setClock takes a time and makes export stamp snapshots with it until the test ends, so outputs that hold the time can be compared
func setClock(t *testing.T, at time.Time) {
	t.Helper()
	old := now
	now = func() time.Time { return at }
	// putting the real clock back when the test ends
	t.Cleanup(func() { now = old })
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

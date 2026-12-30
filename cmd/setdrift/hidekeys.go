// hides every key that looks like a secret in what a command prints, on stdout, on stderr and in its error, and in the reports it writes
// a command hands its KeyHider over once it has read the objects, from then on its output goes through it (redact.KeyHider)

package main

import (
	"errors"
	"sync"

	"github.com/spf13/cobra"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// outputHiders holds, for each command tree, the KeyHiders its command handed over, so its error and its reports go through them too
var outputHiders = struct {
	sync.Mutex
	m map[*cobra.Command][]*redact.KeyHider
}{m: map[*cobra.Command][]*redact.KeyHider{}}

// hideOutput takes a command and a KeyHider, and sends everything the command prints from now on through it, nil changes nothing
// a command that runs another, like export --to running translate, hands over each, and both apply
func hideOutput(cmd *cobra.Command, h *redact.KeyHider) {
	if h == nil {
		return
	}
	outputHiders.Lock()
	defer outputHiders.Unlock()
	root := cmd.Root()
	outputHiders.m[root] = append(outputHiders.m[root], h)
	// invoking Writer to hide what each write holds, its defined in pkg/redact/keyhider.go
	cmd.SetOut(h.Writer(cmd.OutOrStdout()))
	cmd.SetErr(h.Writer(cmd.ErrOrStderr()))
}

// hideText takes a command and a text it writes to a file, and gives it back with the keys of every KeyHider it handed over hidden
func hideText(cmd *cobra.Command, b []byte) []byte {
	outputHiders.Lock()
	hs := outputHiders.m[cmd.Root()]
	outputHiders.Unlock()
	for _, h := range hs {
		b = h.HideBytes(b)
	}
	return b
}

// hideCut takes a text about to be cut short and gives it back with the keys of every KeyHider handed over, by any command, hidden
// it runs before the cut, as a key cut in half no longer matches at the writer, so every truncate goes through it
// one process runs one command, so hiding with every command's hiders hides nothing it shouldnt
func hideCut(s string) string {
	outputHiders.Lock()
	defer outputHiders.Unlock()
	for _, hs := range outputHiders.m {
		for _, h := range hs {
			s = h.Hide(s)
		}
	}
	return s
}

// hideError takes the command tree that ran and its error, and gives back the error with the keys of every KeyHider its command handed over hidden, then forgets them
// the error still unwraps to the one the command gave, so its status, like diff's --exit-code, is kept
func hideError(root *cobra.Command, err error) error {
	outputHiders.Lock()
	hs := outputHiders.m[root]
	delete(outputHiders.m, root)
	outputHiders.Unlock()
	if err == nil || len(hs) == 0 {
		return err
	}
	hide := func(e error) error {
		if e == nil {
			return nil
		}
		msg := e.Error()
		for _, h := range hs {
			msg = h.Hide(msg)
		}
		if msg == e.Error() {
			return e
		}
		return &keyHiddenError{msg: msg, err: e}
	}
	// checking if the command picked its own status, if so its message is hidden and the status kept
	var ee *exitError
	if errors.As(err, &ee) {
		return &exitError{code: ee.code, err: hide(ee.err)}
	}
	return hide(err)
}

// keyHiddenError is an error whose message has its keys hidden, it unwraps to the error it hides
type keyHiddenError struct {
	msg string
	err error
}

func (e *keyHiddenError) Error() string { return e.msg }
func (e *keyHiddenError) Unwrap() error { return e.err }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

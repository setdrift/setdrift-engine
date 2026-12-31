// hides every key that looks like a secret in what a command prints, on stdout, on stderr and in its error, and in the reports it writes
// a command hands its KeyHider over once it has read the objects, from then on its output goes through it (redact.KeyHider)

package main

import (
	"errors"
	"sync"
	"weak"

	"github.com/spf13/cobra"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// outputHiders holds, for each command tree, the KeyHiders its command handed over, so its error and its reports go through them too
// a tree is held weakly, so one a test ran through cobra alone, which never reaches hideError, drops out once its gone rather than piling up
var outputHiders = struct {
	sync.Mutex
	m map[weak.Pointer[cobra.Command]][]*redact.KeyHider
}{m: map[weak.Pointer[cobra.Command]][]*redact.KeyHider{}}

// liveHiders gives every command tree still around and its KeyHiders, dropping the trees that are gone, outputHiders must be locked
func liveHiders() map[weak.Pointer[cobra.Command]][]*redact.KeyHider {
	for k := range outputHiders.m {
		if k.Value() == nil {
			delete(outputHiders.m, k)
		}
	}
	return outputHiders.m
}

// hideOutput takes a command and a KeyHider, and sends everything the command prints from now on through it, nil changes nothing
// a command that runs another, like export --to running translate, hands over each, and both apply
func hideOutput(cmd *cobra.Command, h *redact.KeyHider) {
	if h == nil {
		return
	}
	outputHiders.Lock()
	defer outputHiders.Unlock()
	root := weak.Make(cmd.Root())
	liveHiders()[root] = append(liveHiders()[root], h)
	// invoking Writer to hide what each write holds, its defined in pkg/redact/keyhider.go
	cmd.SetOut(h.Writer(cmd.OutOrStdout()))
	cmd.SetErr(h.Writer(cmd.ErrOrStderr()))
}

// hideText takes a command and a text it writes to a file, and gives it back with the keys of every KeyHider it handed over hidden
func hideText(cmd *cobra.Command, b []byte) []byte {
	outputHiders.Lock()
	hs := liveHiders()[weak.Make(cmd.Root())]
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
	for _, hs := range liveHiders() {
		for _, h := range hs {
			s = h.Hide(s)
		}
	}
	return s
}

// hideError takes the command tree that ran and its error, and gives back the error with the keys of every KeyHider its command handed over hidden, then forgets them
// what it hides is the text exit prints, redact.Scrub's, as Scrub gives each error in the chain its own form and never reads the hidden text of a wrapper around it, the keys hidden before Scrub makes the words safe, so each comes out as its stand-in
// the error it gives is opaque, it unwraps to nothing, so no printer can reach the text with the keys, only the status the command picked, like diff's --exit-code, is kept
func hideError(root *cobra.Command, err error) error {
	outputHiders.Lock()
	k := weak.Make(root)
	hs := liveHiders()[k]
	delete(outputHiders.m, k)
	outputHiders.Unlock()
	if err == nil || len(hs) == 0 {
		return err
	}
	hideAll := func(s string) string {
		for _, h := range hs {
			s = h.Hide(s)
		}
		return s
	}
	hide := func(e error) error {
		if e == nil {
			return nil
		}
		// invoking redact.ScrubHiding for the text printError prints with each key hidden before its made safe, and the whole hidden again for what Scrub gives in its own form, its defined in pkg/redact/errtext.go
		msg := hideAll(redact.ScrubHiding(e, hideAll))
		// checking if no key was in the text printed, if so the error stays as it is, with all it unwraps to
		if nothingHidden(e, msg, hideAll) {
			return e
		}
		return &keyHiddenError{msg: msg}
	}
	// checking if the command picked its own status, if so its message is hidden and the status kept, exit prints only that message
	var ee *exitError
	if errors.As(err, &ee) {
		return &exitError{code: ee.code, err: hide(ee.err)}
	}
	return hide(err)
}

// nothingHidden tells if hide changed nothing in an error, msg is the text printed for it with hide run over it
// the error's own text is judged too, Scrub hides a known token itself, so msg can equal it while the error still holds the token
func nothingHidden(err error, msg string, hide func(string) string) bool {
	return msg == redact.Scrub(err) && hide(err.Error()) == err.Error()
}

// keyHiddenError is an error's printed text with its keys hidden, it wraps nothing, so nothing walks past it to the text it was made from
// it describes itself, so redact.Scrub and redact.ErrorText give its text as it is, without reading it again
type keyHiddenError struct {
	msg string
}

func (e *keyHiddenError) Error() string         { return e.msg }
func (e *keyHiddenError) DescribeError() string { return e.msg }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

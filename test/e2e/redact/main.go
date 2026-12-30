// entry point for the e2e redactor, which every raw file of an e2e run is written through, so what kubectl, helm and the clouds' CLIs said
// is kept on disk only with each credential in it, and the account of each cloud id, taken out, see e2e_redact_stream in ../e2e-lib.sh
// it reads stdin to its end and writes it redacted to stdout, never keeping what it read anywhere but memory
// a signal makes it write what it has read so far, redacted, and exit, so a run stopped by ctrl-c or its watchdog still keeps its words
//
//	redact            stdin to stdout, redacted
//	redact -w FILE…   each text file redacted in place, see e2e_redact_dir, a file it cant redact is removed, never left as it was

package main

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// binaryNote is what a file holding a NUL byte is replaced with, as such a file isnt text the redactor can judge
const binaryNote = "--- this file held a NUL byte, so it isnt text the e2e redactor can judge, its contents were removed\n"

// maxHeld is how much it holds before writing out what it has, at a line that starts a new block, so a long stream doesnt grow without end
const maxHeld = 1 << 20

// the cloud ids whose account it takes out, an Azure id's subscription and an ARN's account number, as e2e_redact_ids does
var (
	azureSub   = regexp.MustCompile(`(?i)/subscriptions/[^/\s'"]+`)
	arnAccount = regexp.MustCompile(`\b(arn:aws[a-z-]*:[a-z0-9-]*:[a-z0-9-]*:)\d{12}:`)
	// longWord matches a word long enough to be a credential, between spaces, quotes and the punctuation of JSON, YAML and key=value text
	longWord = regexp.MustCompile("[^\\s\"'`,;{}\\[\\]()<>=]{16,}")
)

// main redacts the files it is given with -w, or stdin to stdout
func main() {
	if len(os.Args) > 1 && os.Args[1] == "-w" {
		os.Exit(files(os.Args[2:]))
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	r := &redactor{out: bufio.NewWriter(os.Stdout)}
	go func() {
		<-sig
		r.flush()
		os.Exit(0)
	}()
	if err := r.copy(os.Stdin); err != nil {
		os.Exit(1)
	}
	r.flush()
}

// redactor holds what it read since it last wrote
type redactor struct {
	mu   sync.Mutex
	held []byte
	out  *bufio.Writer
	done bool
}

// copy reads lines from in until its end, writing out what it holds once that passes maxHeld at a line that isnt indented
func (r *redactor) copy(in io.Reader) error {
	br := bufio.NewReader(in)
	for {
		line, err := br.ReadBytes('\n')
		r.mu.Lock()
		// checking if the line starts a new block and enough is held, if so whats held is written first, a YAML block under a key stays whole
		if len(r.held) > maxHeld && len(line) > 0 && line[0] != ' ' && line[0] != '\t' {
			r.write()
		}
		r.held = append(r.held, line...)
		r.mu.Unlock()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// flush writes out what is held, once only after a signal
func (r *redactor) flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.done {
		return
	}
	r.write()
	r.done = true
}

// write redacts what is held and writes it, the caller holds mu
func (r *redactor) write() {
	if len(r.held) > 0 {
		_, _ = r.out.WriteString(Redact(string(r.held)))
		r.held = r.held[:0]
	}
	_ = r.out.Flush()
}

// Redact takes text a CLI said and gives it back with each credential replaced by redact.Placeholder, and the account of each cloud id replaced by a word naming it
// invoking redact.Message for a value under a credential-like key or flag, its defined in pkg/redact/message.go,
// then redact.Values for a value that reads as a credential under any key or none, a PEM private key across lines, and each long word on its own, like an AWS secret key, its defined in pkg/redact/embedded.go
// text of one line is given a line break first, so Values replaces only the credential in it and not the whole line
func Redact(s string) string {
	s = redact.Message(s)
	one := !strings.Contains(s, "\n")
	if one {
		s += "\n"
	}
	if v, _ := redact.Values(s); v != nil {
		s, _ = v.(string)
	}
	if one {
		s = strings.TrimSuffix(s, "\n")
	}
	// Values judges a value of one word by its shape too, like an AWS secret key's, so each long word of the text is judged as a value of its own
	s = longWord.ReplaceAllStringFunc(s, func(w string) string {
		if v, _ := redact.Values(w); v == any(redact.Placeholder) {
			return redact.Placeholder
		}
		return w
	})
	s = azureSub.ReplaceAllString(s, "/subscriptions/<subscription>")
	return arnAccount.ReplaceAllString(s, "${1}<account>:")
}

// files redacts each file in place and gives back 1 when one couldnt be, a file that isnt a regular file is left, one that holds a NUL byte is replaced by binaryNote
// a file whose redacted copy couldnt be written is removed, or emptied when it cant be removed, so its words never stay as they were
func files(paths []string) int {
	rc := 0
	for _, p := range paths {
		if err := inPlace(p); err != nil {
			if os.Remove(p) != nil {
				_ = os.Truncate(p, 0)
			}
			rc = 1
		}
	}
	return rc
}

// inPlace redacts one file, writing the redacted copy beside it, readable by the user alone, and renaming it over the file
// in a folder it cant write a new file to, it writes the redacted text over the file itself
func inPlace(p string) error {
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	// checking if it holds a NUL byte, so isnt text that can be judged, if so its words go whole and a note says why, so it fails closed
	out := binaryNote
	if bytes.IndexByte(b, 0) < 0 {
		out = Redact(string(b))
	}
	if out == string(b) {
		return nil
	}
	if beside(p, out, fi.Mode().Perm()&0o600) == nil {
		return nil
	}
	if err := os.WriteFile(p, []byte(out), 0o600); err != nil {
		return err
	}
	return os.Chmod(p, fi.Mode().Perm()&0o600)
}

// beside writes text to a new file next to p with the mode and renames it over p
func beside(p, text string, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(p), ".redact-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(text); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

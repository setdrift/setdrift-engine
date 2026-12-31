// is the redactor of what an e2e run keeps on disk, see test/e2e/groundtruth/lib/capture.sh and ../rescrub.sh, through test/e2e/redactor,
// SetDrift's own redaction, so no secret value lands in a bundle and no raw read is ever written
// it lives outside test/e2e/groundtruth, whose oracle may import nothing of setdrift, and is used only on what the capture read
//
//	capture-redact serve [-known-fd N] <socket> <run folder>   the run's redactor, it holds what the run knows in memory alone, as HMACs under
//	                                                           a key it makes, never written: the values read from descriptor N, one a line in
//	                                                           base64, which the run planted, and every value a rule takes out of any read;
//	                                                           it ends on a stop request or when its stdin, the run's lifeline, closes
//	capture-redact send <socket> <file>                        streams stdin to the server, which writes it redacted to file, inside the run
//	                                                           folder, exit 3 when it couldnt be judged and file holds redactor.Unjudged
//	capture-redact learn <socket>                              sends a manifest the run applies on stdin, its Secrets' values are learned
//	capture-redact values <socket>                             sends values the run planted on stdin, one a line in base64
//	capture-redact stop <socket>                               hides every file the server wrote again with all it saw, then ends it
//	capture-redact -w [-n] <file>...                           redacts each file in place, -n only tells, printing a line for each it changed,
//	                                                           replaced or left
package main

import (
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/test/e2e/redactor"
)

const usage = "usage: capture-redact serve [-known-fd N] <socket> <run folder> | send <socket> <file> | learn <socket> | values <socket> | stop <socket> | -w [-n] <file>..."

func main() {
	a := os.Args[1:]
	if len(a) == 0 {
		fail(2, usage)
	}
	switch a[0] {
	case "-w":
		os.Exit(inPlace(a[1:]))
	case "serve":
		os.Exit(serve(a[1:]))
	case "send":
		if len(a) != 3 {
			fail(2, usage)
		}
		os.Exit(send(a[1], "write", a[2], os.Stdin))
	case "learn", "values":
		if len(a) != 2 {
			fail(2, usage)
		}
		os.Exit(send(a[1], a[0], "", os.Stdin))
	case "stop":
		if len(a) != 2 {
			fail(2, usage)
		}
		os.Exit(send(a[1], "stop", "", nil))
	}
	fail(2, usage)
}

// fail prints why and exits with rc
func fail(rc int, why string) {
	fmt.Fprintln(os.Stderr, why)
	os.Exit(rc)
}

// serve runs the run's redactor until a stop request or its lifeline's end, a ctrl-c to the run's terminal ignored, so the run's cleanup
// still captures through it
func serve(a []string) int {
	signal.Ignore(os.Interrupt, syscall.SIGHUP)
	run := redactor.NewRun()
	if len(a) >= 2 && a[0] == "-known-fd" {
		fd, err := strconv.Atoi(a[1])
		if err != nil || fd < 3 {
			fail(2, "capture-redact: -known-fd takes a descriptor of 3 or more")
		}
		f := os.NewFile(uintptr(fd), "known")
		if f == nil {
			fail(1, "capture-redact: the known values' descriptor isnt open")
		}
		if _, err := run.LearnValues(f); err != nil {
			fmt.Fprintln(os.Stderr, "capture-redact:", redact.Scrub(err))
			return 1
		}
		f.Close()
		a = a[2:]
	}
	if len(a) != 2 {
		fail(2, usage)
	}
	if err := redactor.Serve(a[0], a[1], run, os.Stdin); err != nil {
		fmt.Fprintln(os.Stderr, "capture-redact:", redact.Scrub(err))
		return 1
	}
	return 0
}

// send sends one request and gives back the server's code
func send(sock, op, path string, body io.Reader) int {
	rc, why, err := redactor.Send(sock, op, path, body)
	if err != nil {
		fmt.Fprintln(os.Stderr, "capture-redact:", redact.Scrub(err))
		return 1
	}
	if why != "" {
		fmt.Fprintln(os.Stderr, "capture-redact:", why)
	}
	return rc
}

// inPlace redacts each file in place, printing changed, unjudged or skipped with the path, and gives back 1 when one couldnt be written
func inPlace(args []string) int {
	dry := len(args) > 0 && args[0] == "-n"
	if dry {
		args = args[1:]
	}
	rc := 0
	for _, p := range args {
		r, err := redactor.File(p, dry)
		switch {
		case err != nil:
			fmt.Printf("failed\t%s\tit couldnt be read or written, one not written is removed: %s\n", p, redact.Scrub(err))
			rc = 1
		case r.Unjudged != "":
			fmt.Printf("unjudged\t%s\t%s", p, r.Unjudged)
		case r.Changed:
			fmt.Printf("changed\t%s\n", p)
		case r.Skipped != "":
			fmt.Printf("skipped\t%s\t%s\n", p, r.Skipped)
		}
	}
	return rc
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

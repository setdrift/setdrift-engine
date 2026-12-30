package kbuild

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
)

// offlineError is what every request made during a build gets, it names no url, so nothing kustomize wraps it in can show more than kustomize already holds
type offlineError struct{}

// OwnText says the error's text is SetDrift's own words, a fixed sentence, so errclass.Replace keeps it
func (offlineError) OwnText() {}

// Error says the request was refused
func (offlineError) Error() string { return "setdrift reads a directory without network access" }

// Is makes the refusal match kustomize's loader.ErrHTTP, an error kustomize keeps internal and names only by its text
// kustomize's accumulateResources stops at an ErrHTTP, and on any other error from a url it reads as a file tries the url as a git repository, which runs git
// so a refused download stops there, and git never runs for it
func (offlineError) Is(target error) bool { return target != nil && target.Error() == "HTTP Error" }

// errOffline is the refusal every request gets
var errOffline error = offlineError{}

// buildMu lets one build run at a time, so http.DefaultTransport is swapped and put back by one build only
var buildMu sync.Mutex

// refusing is the RoundTripper http.DefaultTransport is during a build, it refuses every request and notes that one was tried
type refusing struct{ tried *atomic.Bool }

// RoundTrip refuses the request without touching the network, closing its body as a RoundTripper must
func (r refusing) RoundTrip(req *http.Request) (*http.Response, error) {
	r.tried.Store(true)
	// checking if theres a body, if so its closed since the request is never sent
	if req.Body != nil {
		_ = req.Body.Close()
	}
	return nil, errOffline
}

// offline runs a build with http.DefaultTransport refusing every request and git off PATH, and tells if any request was tried
// kustomize's loader downloads with &http.Client{}, a client with no Transport, which sends through http.DefaultTransport when the request is made, so a build cant reach the network whatever the checks before it missed
// http.DefaultTransport is swapped for the build and put back after, rather than wrapped for the whole run, since code in this binary asserts it to *http.Transport:
// k8s.io/apimachinery/pkg/util/net does so unchecked, but at package init, before any build, and the azure sdk and msal check the assertion and change course when it fails, so a lasting wrapper would change how they connect
// the CLI makes no other request while it reads a directory, so the swap never races a request of its own
// kustomize clones a git repository by running git, which it finds with exec.LookPath when it clones, so PATH is an empty directory for the build and git cant be found, see noGit below
// nothing else in a build looks at PATH, plugins and Helm are off, and the CLI runs nothing else while it reads a directory
func offline(build func() error) (fetched bool, err error) {
	buildMu.Lock()
	defer buildMu.Unlock()
	// invoking noGit to take git off PATH until the build ends, its defined below
	restore, err := noGit()
	if err != nil {
		return false, err
	}
	defer restore()
	var tried atomic.Bool
	orig := http.DefaultTransport
	http.DefaultTransport = refusing{tried: &tried}
	// putting the transport back however the build ends, a panic too
	defer func() { http.DefaultTransport = orig }()
	err = build()
	return tried.Load(), err
}

// noGit sets PATH to a new empty directory, so exec.LookPath finds no git, and gives back the func that puts PATH back and removes the directory
func noGit() (func(), error) {
	empty, err := os.MkdirTemp("", "setdrift-offline-")
	if err != nil {
		return nil, fmt.Errorf("can't make the empty directory a build runs with as its PATH: %w", err)
	}
	orig, had := os.LookupEnv("PATH")
	if err := os.Setenv("PATH", empty); err != nil {
		_ = os.Remove(empty)
		return nil, err
	}
	return func() {
		// checking if PATH was set before, if so its put back, else its unset again
		if had {
			_ = os.Setenv("PATH", orig)
		} else {
			_ = os.Unsetenv("PATH")
		}
		_ = os.Remove(empty)
	}, nil
}

// noGitFound tells if a build failed because kustomize looked for git to clone a repository and found none, its own message for that, which noGit makes the only way a clone ends
func noGitFound(err error) bool {
	return err != nil && strings.Contains(err.Error(), "program on path")
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

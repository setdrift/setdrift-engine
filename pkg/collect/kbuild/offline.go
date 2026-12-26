package kbuild

import (
	"net/http"
	"sync"
	"sync/atomic"
)

// offlineError is what every request made during a build gets, it names no url, so nothing kustomize wraps it in can show more than kustomize already holds
type offlineError struct{}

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

// offline runs a build with http.DefaultTransport refusing every request, and tells if any was tried
// kustomize's loader downloads with &http.Client{}, a client with no Transport, which sends through http.DefaultTransport when the request is made, so a build cant reach the network whatever the checks before it missed
// http.DefaultTransport is swapped for the build and put back after, rather than wrapped for the whole run, since code in this binary asserts it to *http.Transport:
// k8s.io/apimachinery/pkg/util/net does so unchecked, but at package init, before any build, and the azure sdk and msal check the assertion and change course when it fails, so a lasting wrapper would change how they connect
// the CLI makes no other request while it reads a directory, so the swap never races a request of its own
// git isnt reached this way, kustomize clones only from a resources, components, generators, transformers or validators entry its git.NewRepoSpecFromURL accepts
// those are values in a Kustomization file, never a plugin config, and collect.RefuseRemote refuses every Kustomization file in the copy naming one before any build, see kube.KustomizeRemote
// NewRepoSpecFromURL accepts a value only when it starts with git::, ssh://, https://, http://, file://, a user@ or github.com/ or github.com:, ignoring case, all of which kube.KustomizeRemote matches at the start
// and a resources url that slipped past would be downloaded first, which errOffline stops before kustomize tries it as a git repository
func offline(build func() error) (fetched bool, err error) {
	buildMu.Lock()
	defer buildMu.Unlock()
	var tried atomic.Bool
	orig := http.DefaultTransport
	http.DefaultTransport = refusing{tried: &tried}
	// putting the transport back however the build ends, a panic too
	defer func() { http.DefaultTransport = orig }()
	err = build()
	return tried.Load(), err
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

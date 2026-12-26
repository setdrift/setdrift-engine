// Package imageref splits a container image reference into its path and tag, and reads a tag as a version, for the profile, the feature table and reading a network policy engine's version
package imageref

import (
	"strconv"
	"strings"
)

// Split takes an image, like quay.io/calico/node:v3.31.4@sha256:..., and gives back its path without the registry, calico/node, and its tag, v3.31.4
// a digest isnt part of either, and an image with only a digest or no tag gives back an empty tag
func Split(image string) (path, tag string) {
	path = image
	// checking if the image is pinned by digest, the digest isnt part of the name
	if i := strings.Index(path, "@"); i >= 0 {
		path = path[:i]
	}
	// checking if the image has a tag after its last slash, a colon before it is a registry port
	if i := strings.LastIndex(path, ":"); i > strings.LastIndex(path, "/") {
		path, tag = path[:i], path[i+1:]
	}
	// checking if the first part is a registry, it has a dot or a port, or is localhost
	if first, rest, ok := strings.Cut(path, "/"); ok && (strings.ContainsAny(first, ".:") || first == "localhost") {
		path = rest
	}
	return path, tag
}

// ParseVersion takes a version, an image tag or a whole image and gives back its major, minor and patch, false when it doesnt read as a version
// a v before it is dropped, a missing patch is 0, and what comes after the numbers, like -rc.1 or -debian-12-r3, is left out
// so a pre-release counts as its release, v0.22.0-rc.1 as 0.22.0, a limit that holds when a release's changes are already in its candidates, as ExternalDNS's 0.22 ones are
// a tag without a minor, like latest or 20231201, isnt a version
func ParseVersion(s string) ([3]int, bool) {
	var out [3]int
	s = strings.TrimSpace(s)
	// checking if its an image, if so its tag is the version, invoking Split, its defined above
	if strings.ContainsAny(s, "/:@") {
		_, s = Split(s)
	}
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	// the numbers end at a pre-release or build suffix
	core := s
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		core = s[:i]
	}
	parts := strings.Split(core, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		// checking if its a plain number, Atoi takes a sign, which a version doesnt have
		if err != nil || n < 0 || strings.ContainsAny(p, "+-") {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

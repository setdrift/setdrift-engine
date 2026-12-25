// Package imageref splits a container image reference into its path and tag, for the profile and for reading a network policy engine's version
package imageref

import "strings"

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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests splitting an image into its path and tag

package imageref

import "testing"

// check the path and tag of images with registries, ports, digests and none of those
func TestSplit(t *testing.T) {
	// each case is an image, then its path and tag
	cases := []struct{ image, path, tag string }{
		{"quay.io/calico/node:v3.31.4", "calico/node", "v3.31.4"},
		{"calico/node:v3.32.0", "calico/node", "v3.32.0"},
		{"localhost:5000/calico/node:v3.32.0", "calico/node", "v3.32.0"},
		{"quay.io/cilium/cilium:v1.20.0@sha256:abc", "cilium/cilium", "v1.20.0"},
		{"quay.io/cilium/cilium@sha256:abc", "cilium/cilium", ""},
		{"nginx", "nginx", ""},
	}
	for _, c := range cases {
		if p, tag := Split(c.image); p != c.path || tag != c.tag {
			t.Errorf("%s: got %q %q, want %q %q", c.image, p, tag, c.path, c.tag)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

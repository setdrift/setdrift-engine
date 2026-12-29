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

// check that versions read from a v, a missing patch, a pre-release or build suffix and a whole image, and that tags without a minor dont
func TestParseVersion(t *testing.T) {
	cases := []struct {
		in   string
		want [3]int
		ok   bool
	}{
		{"0.22", [3]int{0, 22, 0}, true},
		{"v0.21.0", [3]int{0, 21, 0}, true},
		{"V1.2.3", [3]int{1, 2, 3}, true},
		{" v0.22.0-rc.1 ", [3]int{0, 22, 0}, true},
		{"0.14.2-debian-12-r0", [3]int{0, 14, 2}, true},
		{"v0.20.0+build.7", [3]int{0, 20, 0}, true},
		{"registry.k8s.io/external-dns/external-dns:v0.21.0", [3]int{0, 21, 0}, true},
		{"registry.k8s.io/external-dns/external-dns:v0.22.1@sha256:0123abcd", [3]int{0, 22, 1}, true},
		{"localhost:5000/external-dns:v0.23.0", [3]int{0, 23, 0}, true},
		{"", [3]int{}, false},
		{"latest", [3]int{}, false},
		{"20231201", [3]int{}, false},
		{"v1", [3]int{}, false},
		{"1.2.3.4", [3]int{}, false},
		{"0.x.1", [3]int{}, false},
		{"0.-1", [3]int{}, false},
		{"registry.k8s.io/external-dns/external-dns@sha256:0123abcd", [3]int{}, false},
		{"registry.k8s.io/external-dns/external-dns", [3]int{}, false},
	}
	for _, c := range cases {
		got, ok := ParseVersion(c.in)
		if ok != c.ok || ok && got != c.want {
			t.Errorf("ParseVersion(%q) = %v, %v, want %v, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

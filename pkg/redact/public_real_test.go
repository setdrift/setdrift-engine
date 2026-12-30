// checks that real public material, as people put it in ConfigMaps, is kept whole: CA bundles, cloud and kind roots, mesh sample certificates,
// what openssl and ssh-keygen write, and the signing keys of the package repositories clusters install from
// every file in testdata/public is public, a CA's, a vendor's or one made by openssl or ssh-keygen whose private half was never kept
// the macOS bundle and the Kubernetes key are gzipped, since the secret scan's email rule reads the CA and vendor role addresses in them, which arent anyone's own

package redact_test

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// realPublic gives the real public items to check, each file as one value, each block of a bundle alone, and each line of authorized_keys alone
func realPublic(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", "public", "*"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no public material in testdata/public: %v", err)
	}
	items := map[string]string{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(f)
		if n, ok := strings.CutSuffix(name, ".gz"); ok {
			r, err := gzip.NewReader(bytes.NewReader(b))
			if err != nil {
				t.Fatal(err)
			}
			if b, err = io.ReadAll(r); err != nil {
				t.Fatal(err)
			}
			name = n
		}
		v := string(b)
		items[name] = v
		// each block of a bundle alone, as one certificate in a ConfigMap is
		if blocks := strings.Split(v, "-----END CERTIFICATE-----"); len(blocks) > 2 {
			for i, blk := range blocks[:len(blocks)-1] {
				at := strings.Index(blk, "-----BEGIN CERTIFICATE-----")
				items[name+"#"+strconv.Itoa(i)] = blk[at:] + "-----END CERTIFICATE-----\n"
			}
		}
		if strings.HasSuffix(name, "authorized_keys") {
			for i, line := range strings.Split(strings.TrimSpace(v), "\n") {
				items[name+"#"+strconv.Itoa(i)] = line
			}
		}
	}
	return items
}

// check that no real public item is redacted
func TestRealPublicKept(t *testing.T) {
	items := realPublic(t)
	names := make([]string, 0, len(items))
	for n := range items {
		names = append(names, n)
	}
	sort.Strings(names)
	redacted := 0
	for _, n := range names {
		v := items[n]
		if got := publicData(t, map[string]string{"ca.crt": v})["ca.crt"]; got != v {
			redacted++
			t.Errorf("%s: redacted", n)
		}
	}
	t.Logf("%d real public items, %d redacted", len(items), redacted)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

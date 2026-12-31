// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
// checks that no value pattern matches random or public data by chance
// it judges through matchValue, which reads the pattern table, so a new pattern is covered without a change here

package redact

import (
	"encoding/base64"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/internal/testguard"
)

// check that 16 MiB each of random base64 and base64url, and the public CA bundles, hold no match
func TestNoChanceMatch(t *testing.T) {
	testguard.Heavy(t)
	// one chunk of binaryData, in the 64 character lines of a PEM block
	const chunk, total = 3 << 10, 16 << 20
	for name, enc := range map[string]*base64.Encoding{"base64": base64.StdEncoding, "base64url": base64.URLEncoding} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := rand.NewChaCha8([32]byte{'s', 'e', 't', 'd', 'r', 'i', 'f', 't'})
			raw := make([]byte, chunk)
			var v strings.Builder
			for done := 0; done < total; {
				_, _ = r.Read(raw)
				s := enc.EncodeToString(raw)
				done += len(s)
				v.Reset()
				for len(s) > 64 {
					v.WriteString(s[:64] + "\n")
					s = s[64:]
				}
				v.WriteString(s)
				if why := matchValue(v.String()); why != "" {
					t.Fatalf("%s by chance, %d bytes in", why, done)
				}
			}
		})
	}
	t.Run("CA bundles", func(t *testing.T) {
		// every file holding a certificate under testdata/public, whatever its named, and the Mozilla bundle the secret corpus holds where its present
		var files []string
		for _, glob := range []string{"testdata/public/*", "../../testdata/corpus/secret-bar/*"} {
			found, err := filepath.Glob(glob)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, found...)
		}
		read := 0
		for _, f := range files {
			if info, err := os.Stat(f); err != nil || info.IsDir() {
				continue
			}
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(b), "-----BEGIN CERTIFICATE-----") {
				continue
			}
			read++
			if why := matchValue(string(b)); why != "" {
				t.Errorf("%s in %s", why, filepath.Base(f))
			}
		}
		if read == 0 {
			t.Fatal("no CA bundle to read")
		}
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

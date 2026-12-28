// tests that the gatekeeper's detector judges a URL whose userinfo alone is encoded by its password up to the last @ before the URL ends, as the collector replaces it, and keeps what follows the URL

package contract

import "testing"

// check that a password holding an encoded @ then a stop then more of it, up to the real host, hits
func TestDetectURLLastAt(t *testing.T) {
	var ins []string
	// going through each first @, stop and real host
	for _, first := range []string{"%40", "%2540", "%2540%40", "%40%40"} {
		for _, stop := range []string{" ", "/", "?", "\"", "#", "<", "`", "'", "%27 ", ">", "\t", "' ", "'/"} {
			for _, host := range []string{"%40db.acme.io/shop", "%2540db.acme.io", "@db.acme.io/shop"} {
				ins = append(ins, "url: postgres://app%3Az7"+first+"ab"+stop+"mK2"+host)
			}
		}
	}
	ins = append(ins,
		"- --dsn=postgres://app%3Az7%2540\"mK2"+"@db.acme.io/shop",
		"- --dsn=postgres://app%3Az7%2540-ab\"mK2"+"@db.acme.io/shop",
		"url: postgres://app%3A5432%40ab/mK2"+"%40db.acme.io/shop",
	)
	for _, in := range ins {
		if got := detect(in); got != "url-password" {
			t.Errorf("detect(%q) = %q, want url-password", in, got)
		}
	}
}

// check that what follows a URL, an email, another URL or a flag, isnt read as its password, so a reference before an encoded @ still holds none
func TestDetectURLLastAtKeepsTheRest(t *testing.T) {
	for _, in := range []string{
		"DATABASE_URL: postgres://app%3A%24%7BPW%7D%40db.acme.io/shop # owner ops" + "@acme.io",
		`{"db":"postgres://app%3A%24%7BPW%7D%40db.acme.io/shop","owner":"ops` + `@acme.io"}`,
		"urls: postgres://app%3A%24%7BPW%7D%40db.acme.io/shop https://git.acme.io/acme/shop.git" + "@v1.2.3",
		"- --db=postgres://app%3A%24%7BPW%7D%40db.acme.io/shop --git=git" + "@github.com:acme/shop.git",
		"url: postgres://app%3A" + marker + "%40db.acme.io/shop mail ops" + "@acme.io",
	} {
		if got := detect(in); got != "" {
			t.Errorf("detect(%q) = %q, want nothing", in, got)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

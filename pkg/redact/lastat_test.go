// tests that a URL whose userinfo alone is encoded has its password replaced to the last @ before the URL ends, whatever stop the password holds, and that what follows the URL on the line is kept

package redact

import (
	"strings"
	"testing"
)

// lastAtStops are what can follow an encoded @ inside a password, each one ends a host
var lastAtStops = []string{" ", "/", "?", "\"", "#", "<", "`", "'", "%27 ", ">", "\t", "' ", "'/"}

// check that a password holding an encoded @ then a stop then more of it, up to an encoded @ before the real host, is replaced whole, none of it left
func TestURLLastAt(t *testing.T) {
	var ins []string
	// going through each first @, stop and real host
	for _, first := range []string{"%40", "%2540", "%2540%40", "%40%40"} {
		for _, stop := range lastAtStops {
			for _, host := range []string{"%40db.acme.io/shop", "%2540db.acme.io", "@db.acme.io/shop"} {
				ins = append(ins, "url: postgres://app%3Az7"+first+"ab"+stop+"mK2"+host)
			}
		}
	}
	ins = append(ins,
		"- --dsn=postgres://app%3Az7%2540\"mK2"+"@db.acme.io/shop,redis://:z7"+"@cache.acme.io",
		"- --dsn=postgres://app%3Az7%2540-ab\"mK2"+"@db.acme.io/shop,redis://:z7"+"@cache.acme.io",
		"url: postgres://app%3Az7%40ab=mK2 "+"@db.acme.io",
		"url: postgres://app%3Az7%40=mK2 "+"@db.acme.io",
	)
	for _, in := range ins {
		if why := judge(in); why == "" {
			t.Errorf("judge(%q) found nothing", in)
			continue
		}
		out := scrub("name: shop\n" + in + "\ninterval: 5m")
		// checking that no part of the password is left
		for _, part := range []string{"z7", "ab", "mK2"} {
			if strings.Contains(out, part) {
				t.Errorf("scrub(%q) left %q: %q", in, part, out)
			}
		}
		if out != Placeholder {
			t.Errorf("scrub(%q) = %q, want the value replaced whole", in, out)
		}
	}
}

// check that a value holding a URL whose password ends at an encoded @, with an email, another URL or a flag after it, is replaced whole
func TestURLLastAtKeepsTheRest(t *testing.T) {
	const pw = "s3cretpwZq9"
	for _, in := range []string{
		"DATABASE_URL: postgres://app%3A" + pw + "%40db.acme.io/shop # owner ops" + "@acme.io",
		`{"db":"postgres://app%3A` + pw + `%40db.acme.io/shop","owner":"ops` + `@acme.io"}`,
		"urls: postgres://app%3A" + pw + "%40db.acme.io/shop https://git.acme.io/acme/shop.git" + "@v1.2.3",
		"- --db=postgres://app%3A" + pw + "%40db.acme.io/shop --git=git" + "@github.com:acme/shop.git",
		"next: https%3A%2F%2Fapp%3A" + pw + "%40db.acme.io%2Fshop and mail ops" + "@acme.io",
		"url: postgres://app%3A" + pw + "%40db.acme.io/shop?sslmode=require",
	} {
		out := scrub("name: shop\n" + in + "\ninterval: 5m")
		if judge(in) == "" || out != Placeholder {
			t.Errorf("scrub(%q) = %q, want the value replaced whole", in, out)
		}
	}
}

// check that a value holding a password ending at an encoded @ with a host then text and a later @ after it, like an email or a tag, is replaced whole, so its URL never gets a host the value didnt hold
func TestURLLastAtNoNewHost(t *testing.T) {
	const pw = "s3cretpwZq9"
	for _, in := range []string{
		"DATABASE_URL: postgres://app%3A" + pw + "%40db.acme.io/shop owner ops" + "@acme.io",
		"url: postgres://app%3A" + pw + "%40db.acme.io/shop?notify=ops" + "@acme.io",
		"url: postgres://app%3A" + pw + "%40db.acme.io/shop git" + "@github.com:acme/shop.git",
		"url: postgres://app%3A" + pw + "%40db.acme.io/shop;ghcr.io/acme/shop" + "@sha256:0f3a",
		"url: postgres://app%3A" + pw + "%40db.acme.io/shop>ops" + "@acme.io",
		"url: postgres://app%3A" + pw + "%40db.acme.io/shop)ops" + "@acme.io",
		"url: postgres://app%3A" + pw + "%40db.acme.io\tops" + "@acme.io",
		"url: postgres://app%3A" + pw + "%40db.acme.io,ops" + "@acme.io",
		"url: https://u%3A" + pw + "%40git.acme.io/acme/shop.git" + "@v1.2.3",
		"url: postgres://app%3A" + pw + "%2540db.acme.io/shop owner ops" + "@acme.io",
		"url: postgres://app%3Az7%40ab'mK2" + "%40db.acme.io/shop",
	} {
		out := scrub("name: shop\n" + in + "\ninterval: 5m")
		if judge(in) == "" || out != Placeholder {
			t.Errorf("scrub(%q) = %q, want the value replaced whole", in, out)
		}
		// checking that scrubbing the output again changes nothing
		if again := scrub(out); again != out {
			t.Errorf("scrub(scrub(%q)) = %q, want %q", in, again, out)
		}
	}
}

// check that a URL whose password is the placeholder already, with an email after it, isnt judged a password again
func TestURLLastAtPlaceholder(t *testing.T) {
	for _, in := range []string{
		"url: postgres://app%3A" + Placeholder + "%40db.acme.io/shop mail ops" + "@acme.io",
		"url: postgres://app%3A" + Placeholder + "%40db.acme.io/shop?notify=ops" + "@acme.io",
		"url: postgres://app%3A" + Placeholder + "%40db.acme.io/shop owner ops" + "@acme.io\tgit" + "@github.com:acme/shop.git",
	} {
		if why := judge(in); why != "" {
			t.Errorf("judge(%q) = %q, want nothing", in, why)
		}
	}
}

// check that a password ending at an encoded @ is replaced to the last @ only when the run after its first @ holds only what a password holds, else the value is replaced whole, its URL never gets a host the value didnt hold
func TestURLLastAtAllowList(t *testing.T) {
	const pw = "s3cretpwZq9"
	whole := "url: " + Placeholder
	kept := "url: postgres://app%3A" + Placeholder + "%40db.acme.io/shop"
	for _, c := range []struct{ in, want string }{
		{"url: postgres://app%3A" + pw + "%40db.acme.io'ops" + "@acme.io", whole},
		{"url: postgres://app%3A" + pw + "%40db.acme.io'ops%40acme.io", whole},
		{"url: postgres://app%3A" + pw + "%40db.acme.io|ops" + "@acme.io", whole},
		{"url: postgres://app%3A" + pw + "%40db.acme.io'|ops" + "@acme.io", whole},
		{"url: postgres://app%3A" + pw + "%40db.acme.io:5432|owner=ops" + "@acme.io", whole},
		{"url: postgres://app%3A" + pw + "%40db.acme.io%2Fops" + "@acme.io", whole},
		{"url: postgres://app%3A" + pw + "%40db.acme.io%3Fops" + "@acme.io", whole},
		{"url: postgres://app%3A" + pw + "%40db.acme.io\u00a0ops" + "@acme.io", whole},
		{"url: postgres://app%3A" + pw + "%40db.acme.io\u2003ops" + "@acme.io", whole},
		{"url: postgres://app%3A" + pw + "%40db.acme.io.ops" + "@acme.io", whole},
		{"url: postgres://app%3A" + pw + "%40db.acme.io-ops" + "@acme.io", whole},
		{"url: postgres://app%3A" + pw + "%40db.acme.io~ops" + "@acme.io", whole},
		{"url: postgres://app%3A" + pw + "%40ab%7CmK2%40db.acme.io/shop", whole},
		{"url: postgres://app%3A" + pw + "%40ab%2EmK2%40db.acme.io/shop", whole},
		{"url: postgres://app%3A" + pw + "%40ab'mK2%40db.acme.io/shop", kept},
		{"url: postgres://app%3A" + pw + "%40ab%27mK2%40db.acme.io/shop", kept},
		{"url: postgres://app%3A" + pw + "%40ab_mK2~x-y%40db.acme.io/shop", kept},
		{"url: postgres://app%3A" + pw + "%40ab%2540mK2%40db.acme.io/shop", kept},
	} {
		v := "name: shop\n" + c.in + "\ninterval: 5m"
		out := scrub(v)
		if judge(c.in) == "" || out != Placeholder {
			t.Errorf("scrub(%q) = %q, want the value replaced whole", c.in, out)
		}
		// checking that scrubbing the output again changes nothing
		if again := scrub(out); again != out {
			t.Errorf("scrub(scrub(%q)) = %q, want %q", c.in, again, out)
		}
	}
}

// check that a URL whose password is the placeholder with more of the password after its encoded @, like what an earlier scrub left, has that rest replaced, the value whole when the rest could be a host then text, and that scrubbing that again changes nothing
func TestURLLastAtPlaceholderRest(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"url: postgres://app%3A" + Placeholder + "%40Pb2q Pc3q%40db.acme.io/shop", "url: " + Placeholder},
		{"url: postgres://app%3A" + Placeholder + "%40Pb2q|Pc3q%40db.acme.io/shop", "url: " + Placeholder},
		{"url: postgres://app%3A" + Placeholder + "%40Pb2q'Pc3q%40db.acme.io/shop", "url: postgres://app%3A" + Placeholder + "%40db.acme.io/shop"},
	} {
		v := "name: shop\n" + c.in + "\ninterval: 5m"
		out := scrub(v)
		if judge(c.in) == "" || out != Placeholder {
			t.Errorf("scrub(%q) = %q, want the value replaced whole", c.in, out)
		}
		if again := scrub(out); again != out {
			t.Errorf("scrub(scrub(%q)) = %q, want %q", c.in, again, out)
		}
	}
}

// check that a value with a line that is only a URL holding a password, its scheme no key, is judged a secret and replaced whole
func TestURLLastAtNoSchemeKey(t *testing.T) {
	for _, in := range []string{
		"postgres://app%3Axxx%40db.acme.io/shop mail ops" + "@acme.io",
		"postgres://app%3A%2A%2A%2A%40db.acme.io/shop mail ops" + "@acme.io",
		"postgres://app%3APa1q%40db.acme.io/shop ops" + "@acme.io and redis://u%3APb2q%40cache.acme.io",
	} {
		out := scrub("name: shop\n" + in + "\ninterval: 5m")
		if judge(in) == "" || out != Placeholder {
			t.Errorf("scrub(%q) = %q, want the value replaced whole", in, out)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

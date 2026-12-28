// tests that a URL whose user or password holds a plain ' is redacted, quoted in YAML or in a list too, and that prose or quoted fields with a ' are kept

package redact

import (
	"math"
	"runtime"
	"strings"
	"testing"
	"time"
)

// the fake password and user, each address split at its @ so secret scanners dont flag this file
const (
	apPass = "q'Z7mK2vL9"
	apUser = "o'brien"
)

// check that each URL with a ' in its user or password is judged a secret and its password replaced
func TestURLApostrophe(t *testing.T) {
	for _, c := range []struct{ name, in, leak string }{
		{"password", "postgres://app:" + apPass + "@db.acme.io/shop", "Z7mK2vL9"},
		{"user", "postgres://" + apUser + ":pw" + "@db", ":pw@"},
		{"user and password", "postgres://" + apUser + ":" + apPass + "@db.acme.io/shop", "Z7mK2vL9"},
		{"two in a password", "postgres://app:q'Z7'mK2vL9" + "@db.acme.io/shop", "mK2vL9"},
		{"YAML single quotes, the ' doubled", "upstream: 'postgres://app:q''Z7mK2vL9" + "@db.acme.io/shop'", "Z7mK2vL9"},
		{"YAML single quotes, a user", "upstream: 'postgres://o''brien:pw" + "@db'", ":pw@"},
		{"YAML double quotes", `upstream: "postgres://app:` + apPass + `@db.acme.io/shop"`, "Z7mK2vL9"},
		{"YAML double quotes, a user", `upstream: "postgres://` + apUser + `:pw` + `@db"`, ":pw@"},
		{"first in a list", "postgres://app:" + apPass + "@db1.acme.io,postgres://ro:x" + "@db2.acme.io", "Z7mK2vL9"},
		{"second in a list", "postgres://ro:${PW}" + "@db1.acme.io,postgres://app:" + apPass + "@db2.acme.io", "Z7mK2vL9"},
		{"user in a list", "postgres://ro:${PW}" + "@db1.acme.io,postgres://" + apUser + ":pw" + "@db2.acme.io", ":pw@"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if why := judge(c.in); why == "" {
				t.Fatalf("judge(%q) found nothing", c.in)
			}
			out := scrub("name: shop\n" + c.in + "\ninterval: 5m")
			if strings.Contains(out, c.leak) {
				t.Errorf("credential survived: %q", out)
			}
			if !strings.Contains(out, Placeholder) || !strings.HasPrefix(out, "name: shop\n") || !strings.HasSuffix(out, "\ninterval: 5m") {
				t.Errorf("scrub = %q, want only the credential replaced", out)
			}
		})
	}
}

// check that prose and quoted fields with a ' around a URL or an address hold no URL credential
func TestURLApostropheProse(t *testing.T) {
	for _, in := range []string{
		"don't worry, it's fine, see https://acme.io/shop or mail o'brien" + "@acme.io",
		"it's at https://acme.io:8443/shop, don't" + "@me",
		"['redis://cache:6379','admin" + "@acme.io']",
		"'postgres://db.acme.io/shop','o'brien" + "@acme.io'",
		"url: 'https://acme.io:8443/shop' # it's o'brien" + "@acme.io",
		"x: 'a://u:p','x" + "@y.acme.io'",
		"the shop's https://acme.io/o'brien isn't" + "@here",
	} {
		if got := CredentialKind(in); got != "" {
			t.Errorf("CredentialKind(%q) = %q, want nothing", in, got)
		}
	}
}

// check that values dense with ' and URL starts are judged in linear time, a path 8 times longer takes about 8 times as long, a ratio over 24 fails
func TestURLApostropheLinear(t *testing.T) {
	const small, large, maxRatio, maxLarge = 1_250, 10_000, 24.0, 10 * time.Second
	// judge times judging n units, the fastest of runs
	judge := func(unit string, n, runs int) time.Duration {
		v := strings.Repeat(unit, n)
		best := time.Duration(math.MaxInt64)
		for range runs {
			runtime.GC()
			start := time.Now()
			CredentialKind(v)
			best = min(best, time.Since(start))
		}
		return best
	}
	// going through the shapes, none reaches a host
	for _, unit := range []string{"a'b", "a''b'", "a://o'b:q'Z7", "a://o'b:q''Z'", "p://u:a'b'c'd", "a://a'a'a'a:", "x://u:${P}@h,a'b"} {
		base := max(judge(unit, small, 5), time.Microsecond)
		var took time.Duration
		var ratio float64
		// timing the long value up to 3 times, stopping once its fast enough
		for range 3 {
			took = judge(unit, large, 1)
			ratio = float64(took) / float64(base)
			if took > maxLarge || ratio <= maxRatio {
				break
			}
		}
		t.Logf("%q: %d units %.1fms, %d units %.1fms, ratio %.1f", unit, small, base.Seconds()*1000, large, took.Seconds()*1000, ratio)
		if ratio > maxRatio {
			t.Errorf("%q took %.1f times as long at %d units as at %d, the limit %.0f", unit, ratio, large, small, maxRatio)
		}
		if took > maxLarge {
			t.Errorf("%d %q took %.2fs, the cap is %s", large, unit, took.Seconds(), maxLarge)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

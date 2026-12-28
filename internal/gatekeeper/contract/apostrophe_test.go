// tests that the gatekeeper's detector finds a URL whose user or password holds a plain ', quoted in YAML or in a list too, and keeps prose or quoted fields with a '

package contract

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

// check that each URL with a ' in its user or password hits
func TestDetectURLApostrophe(t *testing.T) {
	for _, c := range []struct{ name, in string }{
		{"password", "postgres://app:" + apPass + "@db.acme.io/shop"},
		{"user", "postgres://" + apUser + ":pw" + "@db"},
		{"user and password", "postgres://" + apUser + ":" + apPass + "@db.acme.io/shop"},
		{"two in a password", "postgres://app:q'Z7'mK2vL9" + "@db.acme.io/shop"},
		{"YAML single quotes, the ' doubled", "upstream: 'postgres://app:q''Z7mK2vL9" + "@db.acme.io/shop'"},
		{"YAML single quotes, a user", "upstream: 'postgres://o''brien:pw" + "@db'"},
		{"YAML double quotes", `upstream: "postgres://app:` + apPass + `@db.acme.io/shop"`},
		{"YAML double quotes, a user", `upstream: "postgres://` + apUser + `:pw` + `@db"`},
		{"first in a list", "postgres://app:" + apPass + "@db1.acme.io,postgres://ro:${PW}" + "@db2.acme.io"},
		{"second in a list", "postgres://ro:${PW}" + "@db1.acme.io,postgres://app:" + apPass + "@db2.acme.io"},
		{"user in a list", "postgres://ro:${PW}" + "@db1.acme.io,postgres://" + apUser + ":pw" + "@db2.acme.io"},
	} {
		if got := detect(c.in); got != "url-password" {
			t.Errorf("%s: detect(%q) = %q, want url-password", c.name, c.in, got)
		}
	}
}

// check that prose and quoted fields with a ' around a URL or an address dont hit
func TestDetectURLApostropheProse(t *testing.T) {
	for _, in := range []string{
		"don't worry, it's fine, see https://acme.io/shop or mail o'brien" + "@acme.io",
		"it's at https://acme.io:8443/shop, don't" + "@me",
		"['redis://cache:6379','admin" + "@acme.io']",
		"'postgres://db.acme.io/shop','o'brien" + "@acme.io'",
		"url: 'https://acme.io:8443/shop' # it's o'brien" + "@acme.io",
		"x: 'a://u:p','x" + "@y.acme.io'",
		"the shop's https://acme.io/o'brien isn't" + "@here",
	} {
		if got := detect(in); got != "" {
			t.Errorf("detect(%q) = %q, want nothing", in, got)
		}
	}
}

// check that strings dense with ' and URL starts are judged in linear time, a string 8 times longer takes about 8 times as long, a ratio over 24 fails
func TestDetectURLApostropheLinear(t *testing.T) {
	const small, large, maxRatio, maxLarge = 1_250, 10_000, 24.0, 10 * time.Second
	// judge times detecting on n units, the fastest of runs
	judge := func(unit string, n, runs int) time.Duration {
		v := strings.Repeat(unit, n)
		best := time.Duration(math.MaxInt64)
		for range runs {
			runtime.GC()
			start := time.Now()
			detect(v)
			best = min(best, time.Since(start))
		}
		return best
	}
	// going through the shapes, none reaches a host
	for _, unit := range []string{"a'b", "a''b'", "a://o'b:q'Z7", "a://o'b:q''Z'", "p://u:a'b'c'd", "a://a'a'a'a:", "x://u:${P}@h,a'b"} {
		base := max(judge(unit, small, 5), time.Microsecond)
		var took time.Duration
		var ratio float64
		// timing the long string up to 3 times, stopping once its fast enough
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

// tests that the gatekeeper's detector finds a URL whose user or password holds a plain ' or %27, inside, at an edge, by punctuation or in a run, quoted in YAML or in a list too, and keeps prose or quoted fields with a '

package contract

import (
	"math"
	"regexp"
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
		{"a ' starting a password", "postgres://app:'Z7mK2vL9" + "@db.acme.io/shop"},
		{"a ' ending a password", "postgres://app:Z7mK2vL9'" + "@db.acme.io/shop"},
		{"a ' starting a user", "postgres://'brien:Z7mK2vL9" + "@db"},
		{"a ' ending a user", "postgres://obrien':Z7mK2vL9" + "@db"},
		{"YAML single quotes, a doubled ' starting a password", "upstream: 'postgres://app:''Z7mK2vL9" + "@db.acme.io/shop'"},
		{"YAML single quotes, a doubled ' ending a password", "upstream: 'postgres://app:Z7mK2vL9''" + "@db.acme.io/shop'"},
		{"a ' after punctuation", "postgres://app:q!'Z7mK2vL9" + "@db.acme.io"},
		{"a ' before punctuation", "postgres://app:q'!Z7mK2vL9" + "@db.acme.io"},
		{"a ' after a dash", "postgres://app:q-'Z7mK2vL9" + "@db.acme.io"},
		{"a ' after an underscore", "postgres://app:q_'Z7mK2vL9" + "@db.acme.io"},
		{"three ' in a row", "postgres://app:q'''Z7mK2vL9" + "@db.acme.io"},
		{"a ' after punctuation in a user", "postgres://o.'brien:Z7mK2vL9" + "@db"},
		{"encoded whole, a %27", "postgres%3A%2F%2Fapp%3Aq%27Z7mK2vL9" + "%40db.acme.io"},
		{"encoded whole, a doubled %27", "postgres%3A%2F%2Fapp%3Aq%27%27Z7mK2vL9" + "%40db.acme.io"},
		{"encoded whole, a %27 starting a password", "postgres%3A%2F%2Fapp%3A%27Z7mK2vL9" + "%40db.acme.io"},
		{"userinfo encoded, a %27", "postgres://app%3Aq%27Z7mK2vL9" + "%40db.acme.io"},
		{"userinfo encoded, a doubled %27", "postgres://app%3Aq%27%27Z7mK2vL9" + "%40db.acme.io"},
		{"userinfo encoded, a %27 ending a password", "postgres://app%3AZ7mK2vL9%27" + "@db.acme.io"},
		{"a ' before an @ in a password", "postgres://app:q'@Z7mK2vL9" + "@db.acme.io/shop"},
		{"YAML single quotes, a doubled '' in a password", "upstream: 'postgres://app:q''''Z7mK2vL9" + "@db.acme.io/shop'"},
		{"YAML single quotes, a doubled ''' in a password", "upstream: 'postgres://app:q''''''Z7mK2vL9" + "@db.acme.io/shop'"},
		{"YAML single quotes, a doubled '' starting a password", "upstream: 'postgres://app:''''Z7mK2vL9" + "@db.acme.io/shop'"},
		{"YAML single quotes, a doubled '' in a user", "upstream: 'postgres://o''''brien:Z7mK2vL9" + "@db'"},
		{"encoded whole, four %27", "postgres%3A%2F%2Fapp%3Aq%27%27%27%27Z7mK2vL9" + "%40db.acme.io"},
		{"userinfo encoded, six %27", "postgres://app%3Aq%27%27%27%27%27%27Z7mK2vL9" + "%40db.acme.io"},
		{"encoded whole, a %27 after a %2F", "postgres%3A%2F%2Fapp%3Aq%2F%27Z7mK2vL9" + "%40db.acme.io"},
		{"encoded whole, a %27 after a %3F", "postgres%3A%2F%2Fapp%3Aq%3F%27Z7mK2vL9" + "%40db.acme.io"},
		{"encoded whole, a %27 after a %23", "postgres%3A%2F%2Fapp%3Aq%23%27Z7mK2vL9" + "%40db.acme.io"},
		{"encoded whole, a %27 before a %2F", "postgres%3A%2F%2Fapp%3Aq%27%2FZ7mK2vL9" + "%40db.acme.io"},
		{"userinfo encoded, a %27 after a %2F", "postgres://app%3Aq%2F%27Z7mK2vL9" + "%40db.acme.io"},
		{"userinfo encoded, a %27 after a %3F", "postgres://app%3Aq%3F%27Z7mK2vL9" + "@db.acme.io"},
		{"one letter between two '", "postgres://app:q'Z'mK2vL9" + "@db.acme.io"},
		{"a join and a letter between two '", "postgres://app:q'.x'mK2vL9" + "@db.acme.io"},
	} {
		if got := detect(c.in); got != "url-password" {
			t.Errorf("%s: detect(%q) = %q, want url-password", c.name, c.in, got)
		}
	}
}

// check that prose, quoted fields with a ' around a URL or an address and quoted strings joined, like PHP's 'a'.'b', dont hit
func TestDetectURLApostropheProse(t *testing.T) {
	for _, in := range []string{
		"don't worry, it's fine, see https://acme.io/shop or mail o'brien" + "@acme.io",
		"it's at https://acme.io:8443/shop, don't" + "@me",
		"['redis://cache:6379','admin" + "@acme.io']",
		"'postgres://db.acme.io/shop','o'brien" + "@acme.io'",
		"url: 'https://acme.io:8443/shop' # it's o'brien" + "@acme.io",
		"x: 'a://u:p','x" + "@y.acme.io'",
		"the shop's https://acme.io/o'brien isn't" + "@here",
		"{'redis://cache':'admin" + "@acme.io'}",
		"['redis://cache:','admin" + "@acme.io']",
		"'redis://cache:'+'admin" + "@acme.io'",
		"x: 'a://u:p';'x" + "@y.acme.io'",
		"('a://u:p'),('x" + "@y.acme.io')",
		"{'a://u:p':'x" + "@y.acme.io'}",
		"'a://u:p'|'x" + "@y.acme.io'",
		"'a://','b:c" + "@d.acme.io'",
		"['https://acme.io:8443','o''brien" + "@acme.io']",
		"postgres://app:'${PW}'" + "@db",
		"postgres://app:''" + "@db",
		"%27a%3A%2F%2Fu%3Ap%27%2C%27x" + "%40y.acme.io%27",
		"%27redis%3A%2F%2Fcache%27%3A%27admin" + "%40acme.io%27",
		"a://u%3Ap%27%2C%27x" + "%40y.acme.io",
		"postgres%3A%2F%2Fapp%3A%27%24%7BPW%7D%27" + "%40db",
		"'mysql://db.acme.io:3306'.'?user=ops" + "@acme.io'",
		"'redis://cache:6379'..'admin" + "@acme.io'",
		"'a://u:p'-'x" + "@y.acme.io'",
		"'a://u:p'~'x" + "@y.acme.io'",
		"'a://u:p'!'x" + "@y.acme.io'",
		"'a://u:p'_'x" + "@y.acme.io'",
		"'a://u:p'*'x" + "@y.acme.io'",
		"'redis://cache:'.'admin" + "@acme.io'",
		"'mysql://db.acme.io:3306'.'" + "@acme.io'",
		"'a://'.'b:c" + "@d.acme.io'",
		"%27a%3A%2F%2Fu%3Ap%27.%27x" + "%40y.acme.io%27",
		"%27a%3A%2F%2Fu%3Ap%27%2E%27x" + "%40y.acme.io%27",
		"%27a%3A%2F%2Fu%3Ap%27%2E%2E%27x" + "%40y.acme.io%27",
		"%27a%3A%2F%2Fu%3Ap%27%2D%27x" + "%40y.acme.io%27",
		"%27a%3A%2F%2Fu%3Ap%27%7E%27x" + "%40y.acme.io%27",
		"%27a%3A%2F%2Fu%3Ap%27%21%27x" + "%40y.acme.io%27",
		"%27a%3A%2F%2Fu%3Ap%27%5F%27x" + "%40y.acme.io%27",
		"%27a%3A%2F%2Fu%3Ap%27%2A%27x" + "%40y.acme.io%27",
		"%27a%3A%2F%2Fu%3Ap%27-%27x" + "%40y.acme.io%27",
		"a://u%3Ap%27.%27x" + "%40y.acme.io",
		"a://u%3Ap%27%2E%27x" + "%40y.acme.io",
		"a://u%3Ap%27%5F%27x" + "@y.acme.io",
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
	for _, unit := range []string{"a'b", "a''b'", "a://o'b:q'Z7", "a://o'b:q''Z'", "p://u:a'b'c'd", "a://a'a'a'a:", "x://u:${P}@h,a'b", "a://'b:'''c-'d", "a://u:!'!'!'", "a%3A%2F%2Fu%3Aq%27%27b%27", "a://u%3A%27'%27b", "a://u:q''''''b'.'c", "a://u:'.'..'-'", "a%3A%2F%2Fu%3Aq%2F%27%2E%27b", "a://u%3A%27%2E%27'.%27"} {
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

// check that each quoted withQuotes takes has its patterns but a join match what its others match but a join, for every character and escape
func TestDetectQuotedNoJoin(t *testing.T) {
	var tokens []string
	// listing every printable character, every escape and every % before one or two printable characters
	for c := byte(' '); c <= '~'; c++ {
		tokens = append(tokens, string(c), "%"+string(c), "%2"+string(c))
		for d := byte(' '); d <= '~'; d++ {
			tokens = append(tokens, "%"+string(c)+string(d))
		}
	}
	whole := func(p string) *regexp.Regexp { return regexp.MustCompile(`^(?:` + p + `)$`) }
	for name, q := range map[string]quoted{"user": userQuoted, "password": passwordQuoted, "percent user": percentUserQuoted, "percent password": percentPasswordQuoted, "userinfo user": userinfoUserQuoted, "userinfo password": userinfoPasswordQuoted} {
		char, near, join, charNoJoin, nearNoJoin := whole(q.char), whole(q.near), whole(q.join), whole(q.charNoJoin), whole(q.nearNoJoin)
		for _, tok := range tokens {
			if near.MatchString(tok) && !char.MatchString(tok) || join.MatchString(tok) && !near.MatchString(tok) {
				t.Errorf("%s: %q is a neighbor or a join but not a character or a neighbor", name, tok)
			}
			if got, want := charNoJoin.MatchString(tok), char.MatchString(tok) && !join.MatchString(tok); got != want {
				t.Errorf("%s: charNoJoin matching %q is %v, want %v", name, tok, got, want)
			}
			if got, want := nearNoJoin.MatchString(tok), near.MatchString(tok) && !join.MatchString(tok); got != want {
				t.Errorf("%s: nearNoJoin matching %q is %v, want %v", name, tok, got, want)
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

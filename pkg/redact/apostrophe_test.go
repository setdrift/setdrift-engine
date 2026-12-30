// tests that a URL whose user or password holds a plain ' or %27, inside, at an edge, by punctuation or in a run, is redacted, quoted in YAML or in a list too, and that prose or quoted fields with a ' are kept

package redact

import (
	"math"
	"runtime"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/racebuild"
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
		{"a ' starting a password", "postgres://app:'Z7mK2vL9" + "@db.acme.io/shop", "Z7mK2vL9"},
		{"a ' ending a password", "postgres://app:Z7mK2vL9'" + "@db.acme.io/shop", "Z7mK2vL9"},
		{"a ' starting a user", "postgres://'brien:Z7mK2vL9" + "@db", "Z7mK2vL9"},
		{"a ' ending a user", "postgres://obrien':Z7mK2vL9" + "@db", "Z7mK2vL9"},
		{"YAML single quotes, a doubled ' starting a password", "upstream: 'postgres://app:''Z7mK2vL9" + "@db.acme.io/shop'", "Z7mK2vL9"},
		{"YAML single quotes, a doubled ' ending a password", "upstream: 'postgres://app:Z7mK2vL9''" + "@db.acme.io/shop'", "Z7mK2vL9"},
		{"a ' after punctuation", "postgres://app:q!'Z7mK2vL9" + "@db.acme.io", "Z7mK2vL9"},
		{"a ' before punctuation", "postgres://app:q'!Z7mK2vL9" + "@db.acme.io", "Z7mK2vL9"},
		{"a ' after a dash", "postgres://app:q-'Z7mK2vL9" + "@db.acme.io", "Z7mK2vL9"},
		{"a ' after an underscore", "postgres://app:q_'Z7mK2vL9" + "@db.acme.io", "Z7mK2vL9"},
		{"three ' in a row", "postgres://app:q'''Z7mK2vL9" + "@db.acme.io", "Z7mK2vL9"},
		{"a ' after punctuation in a user", "postgres://o.'brien:Z7mK2vL9" + "@db", "Z7mK2vL9"},
		{"encoded whole, a %27", "postgres%3A%2F%2Fapp%3Aq%27Z7mK2vL9" + "%40db.acme.io", "Z7mK2vL9"},
		{"encoded whole, a doubled %27", "postgres%3A%2F%2Fapp%3Aq%27%27Z7mK2vL9" + "%40db.acme.io", "Z7mK2vL9"},
		{"encoded whole, a %27 starting a password", "postgres%3A%2F%2Fapp%3A%27Z7mK2vL9" + "%40db.acme.io", "Z7mK2vL9"},
		{"userinfo encoded, a %27", "postgres://app%3Aq%27Z7mK2vL9" + "%40db.acme.io", "Z7mK2vL9"},
		{"userinfo encoded, a doubled %27", "postgres://app%3Aq%27%27Z7mK2vL9" + "%40db.acme.io", "Z7mK2vL9"},
		{"userinfo encoded, a %27 ending a password", "postgres://app%3AZ7mK2vL9%27" + "@db.acme.io", "Z7mK2vL9"},
		{"a ' before an @ in a password", "postgres://app:q'@Z7mK2vL9" + "@db.acme.io/shop", "Z7mK2vL9"},
		{"YAML single quotes, a doubled '' in a password", "upstream: 'postgres://app:q''''Z7mK2vL9" + "@db.acme.io/shop'", "Z7mK2vL9"},
		{"YAML single quotes, a doubled ''' in a password", "upstream: 'postgres://app:q''''''Z7mK2vL9" + "@db.acme.io/shop'", "Z7mK2vL9"},
		{"YAML single quotes, a doubled '' starting a password", "upstream: 'postgres://app:''''Z7mK2vL9" + "@db.acme.io/shop'", "Z7mK2vL9"},
		{"YAML single quotes, a doubled '' in a user", "upstream: 'postgres://o''''brien:Z7mK2vL9" + "@db'", "Z7mK2vL9"},
		{"encoded whole, four %27", "postgres%3A%2F%2Fapp%3Aq%27%27%27%27Z7mK2vL9" + "%40db.acme.io", "Z7mK2vL9"},
		{"userinfo encoded, six %27", "postgres://app%3Aq%27%27%27%27%27%27Z7mK2vL9" + "%40db.acme.io", "Z7mK2vL9"},
		{"encoded whole, a %27 after a %2F", "postgres%3A%2F%2Fapp%3Aq%2F%27Z7mK2vL9" + "%40db.acme.io", "Z7mK2vL9"},
		{"encoded whole, a %27 after a %3F", "postgres%3A%2F%2Fapp%3Aq%3F%27Z7mK2vL9" + "%40db.acme.io", "Z7mK2vL9"},
		{"encoded whole, a %27 after a %23", "postgres%3A%2F%2Fapp%3Aq%23%27Z7mK2vL9" + "%40db.acme.io", "Z7mK2vL9"},
		{"encoded whole, a %27 before a %2F", "postgres%3A%2F%2Fapp%3Aq%27%2FZ7mK2vL9" + "%40db.acme.io", "Z7mK2vL9"},
		{"userinfo encoded, a %27 after a %2F", "postgres://app%3Aq%2F%27Z7mK2vL9" + "%40db.acme.io", "Z7mK2vL9"},
		{"userinfo encoded, a %27 after a %3F", "postgres://app%3Aq%3F%27Z7mK2vL9" + "@db.acme.io", "Z7mK2vL9"},
		{"one letter between two '", "postgres://app:q'Z'mK2vL9" + "@db.acme.io", "mK2vL9"},
		{"a join and a letter between two '", "postgres://app:q'.x'mK2vL9" + "@db.acme.io", "mK2vL9"},
		{"a ' . ' join in a password", "postgres://app:q'.'Z7mK2vL9" + "@db.acme.io/shop", "Z7mK2vL9"},
		{"a ' - ' join in a password", "postgres://app:q'-'Z7mK2vL9" + "@db.acme.io/shop", "Z7mK2vL9"},
		{"a ' .. ' join in a password", "postgres://app:q'..'Z7mK2vL9" + "@db.acme.io/shop", "Z7mK2vL9"},
		{"a ' . ' join starting a password", "postgres://app:'.'Z7mK2vL9" + "@db.acme.io/shop", "Z7mK2vL9"},
		{"YAML single quotes, a '' . '' join in a password", "upstream: 'postgres://app:q''.''Z7mK2vL9" + "@db.acme.io/shop'", "Z7mK2vL9"},
		{"a ' . ' join in a user", "postgres://o'.'brien:Z7mK2vL9" + "@db.acme.io", "Z7mK2vL9"},
		{"encoded whole, a %27.%27 join", "postgres%3A%2F%2Fapp%3Aq%27.%27Z7mK2vL9" + "%40db.acme.io", "Z7mK2vL9"},
		{"encoded whole, a %27%2E%27 join", "postgres%3A%2F%2Fapp%3Aq%27%2E%27Z7mK2vL9" + "%40db.acme.io", "Z7mK2vL9"},
		{"userinfo encoded, a %27.%27 join", "postgres://app%3Aq%27.%27Z7mK2vL9" + "%40db.acme.io", "Z7mK2vL9"},
		{"userinfo encoded, a %27%2E%27 join", "postgres://app%3Aq%27%2E%27Z7mK2vL9" + "@db.acme.io", "Z7mK2vL9"},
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
	} {
		if got := CredentialKind(in); got != "" {
			t.Errorf("CredentialKind(%q) = %q, want nothing", in, got)
		}
	}
}

// check that quoted strings joined, like PHP's 'a'.'b', are judged a URL credential, over-redacting them is the accepted trade for never missing a password like q'.'Z7<password>
func TestURLApostropheJoined(t *testing.T) {
	for _, in := range []string{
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
		if CredentialKind(in) == "" {
			t.Errorf("CredentialKind(%q) found nothing", in)
		}
	}
}

// check that values dense with ' and URL starts are judged in linear time, a path 8 times longer takes about 8 times as long, a ratio over 24 fails
func TestURLApostropheLinear(t *testing.T) {
	// checking if the race detector is on, if so its skipped, the race detector's slowdown is what it would time
	if racebuild.On {
		t.Skip("times the code, the race detector's slowdown would be what it measures")
	}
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
	for _, unit := range []string{"a'b", "a''b'", "a://o'b:q'Z7", "a://o'b:q''Z'", "p://u:a'b'c'd", "a://a'a'a'a:", "x://u:${P}@h,a'b", "a://'b:'''c-'d", "a://u:!'!'!'", "a%3A%2F%2Fu%3Aq%27%27b%27", "a://u%3A%27'%27b", "a://u:q''''''b'.'c", "a://u:'.'..'-'", "a%3A%2F%2Fu%3Aq%2F%27%2E%27b", "a://u%3A%27%2E%27'.%27", "a://u%3Ap%40-'0'", "a://u%3Ap%40x'%40'", "a%3A%2F%2Fu%3Ap%40x%27y%27"} {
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

// check that a URL whose userinfo alone is encoded and whose password holds an encoded @ has its whole password replaced, none of it left after the first @ it holds
// what follows that @ isnt a host, a host starts with a letter, digit or bracket and holds no ', so the password runs on to the real host, and a placeholder right before an @ with another @ after it in the same host has the value replaced whole
func TestURLEncodedAtInPassword(t *testing.T) {
	for _, c := range []struct{ name, in string }{
		{"a ' after an encoded @", "url: postgres://app%3A-%2C%2F'Z7*%3A%40-'0'mK2" + "@db.acme.io/shop"},
		{"a %27 after an encoded @", "url: postgres://app%3A-%2C%2F%27Z7%2A%3A%40-%270%27mK2" + "@db.acme.io/shop"},
		{"a %27 after an encoded @, the host's @ encoded", "url: postgres://app%3A-%2C%2F%27Z7%2A%3A%40-%270%27mK2" + "%40db.acme.io/shop"},
		{"two encoded @ and a run of '", "url: postgres://a.b%3AZ7'%23'0%40'%40mK2''" + "@db.acme.io/shop"},
		{"two encoded @ and a run of %27", "url: postgres://a.b%3AZ7%27%23%270%40%27%40mK2%27%27" + "@db.acme.io/shop"},
		{"two encoded @ and a run of %27, the host's @ encoded", "url: postgres://a.b%3AZ7%27%23%270%40%27%40mK2%27%27" + "%40db.acme.io/shop"},
		{"two encoded @, the user's dot encoded", "url: postgres://a%2Eb%3AZ7%27%23%270%40%27%40mK2%27%27" + "@db.acme.io/shop"},
		{"a ' in the user, ! after an encoded @", "url: postgres://'app'%3A1'~Z7%40!%2B-X~'mK2)X'" + "@db.acme.io/shop"},
		{"an encoded @ before a ) and %23", "url: postgres://o'brien%3AZ7'%40)%23%40!mK2" + "@db.acme.io/shop"},
		{"an encoded @ before a %2F", "url: postgres://a.b%3AZ79%24%40mK2%2F%28%3A" + "%40db.acme.io/shop"},
		{"an encoded @ before a %25 and %27", "url: postgres://app%3A%2FZ7%40X%251%27%27mK2%29%27%24%27" + "%40db.acme.io/shop"},
		{"a joined user, an encoded @ before a dash", "url: postgres://app'.'q%3AZ7%3F1%40-%250'mK2" + "@db.acme.io/shop"},
		{"an encoded @ before a %3F", "url: postgres://app%3AZ7%40Z-%3FmK2" + "@db.acme.io/shop"},
		{"an encoded @ before a letter and %23", "url: postgres://a.b%3AZ7a'%40X-%239mK2%3B%3D%2C" + "@db.acme.io/shop"},
		{"two encoded @ by %27", "url: postgres://o%27brien%3AZ7%27%27%40a%27%40%21mK2" + "@db.acme.io/shop"},
		{"an encoded @ before a digit and %2F'", "url: postgres://app%3AZ70%401mK2%2F'%25%24" + "@db.acme.io/shop"},
		{"encoded twice, a host starting with a dash", "url: postgres%253A%252F%252Fapp%253Az7mK2" + "%2540-db.acme.io"},
		{"encoded twice, a %2527 after the host", "url: postgres%253A%252F%252Fapp%253Az7mK2" + "%2540db.acme.io%2527x"},
		{"encoded whole, a host starting with a dash", "url: postgres%3A%2F%2Fapp%3Az7mK2" + "%40-db.acme.io"},
		{"encoded whole, a host starting with a dot", "url: postgres%3A%2F%2Fapp%3Az7mK2" + "%40.acme.io"},
		{"encoded whole, an empty host and a port", "url: postgres%3A%2F%2Fapp%3Az7mK2" + "%40%3A5432"},
		{"encoded whole, quoted, a letter after the quote", "url: 'postgres%3A%2F%2Fapp%3Az7mK2" + "%40db.acme.io'x"},
		{"encoded whole, a ' in the host", "url: postgres%3A%2F%2Fapp%3Az7mK2" + "%40db'acme.io"},
		{"an encoded @ before a space", "url: postgres://app%3Az7%40ab mK2" + "@db.acme.io/shop"},
		{"an encoded @ before a slash", "url: postgres://app%3Az7%40ab/mK2" + "@db.acme.io/shop"},
		{"an encoded @ before a ?", "url: postgres://app%3Az7%40ab?mK2" + "@db.acme.io/shop"},
		{"an encoded @ before a double quote", "url: postgres://app%3Az7%40ab\"mK2" + "@db.acme.io/shop"},
		{"an encoded @ before a #", "url: postgres://app%3Az7%40ab#mK2" + "@db.acme.io/shop"},
		{"an encoded @ before a <", "url: postgres://app%3Az7%40ab<mK2" + "@db.acme.io/shop"},
		{"an encoded @ before a backtick", "url: postgres://app%3Az7%40ab`mK2" + "@db.acme.io/shop"},
		{"an encoded @ before a ' and a space", "url: postgres://app%3Az7%40ab' mK2" + "@db.acme.io/shop"},
		{"an encoded @ before a %27 and a space", "url: postgres://app%3Az7%40ab%27 mK2" + "@db.acme.io/shop"},
		{"an encoded @ before a ' and a slash", "url: postgres://app%3Az7%40ab'/mK2" + "@db.acme.io/shop"},
		{"an encoded @ before a >", "url: postgres://app%3Az7%40ab>mK2" + "@db.acme.io/shop"},
		{"an encoded @ before a tab", "url: postgres://app%3Az7%40ab\tmK2" + "@db.acme.io/shop"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if why := judge(c.in); why == "" {
				t.Fatalf("judge(%q) found nothing", c.in)
			}
			out := scrub("name: shop\n" + c.in + "\ninterval: 5m")
			if strings.Contains(out, "mK2") {
				t.Errorf("part of the password survived: %q", out)
			}
			if !strings.Contains(out, Placeholder) || !strings.HasPrefix(out, "name: shop\n") || !strings.HasSuffix(out, "\ninterval: 5m") {
				t.Errorf("scrub = %q, want only the url line replaced", out)
			}
		})
	}
}

// check that a placeholder right before an @ with another @ after it in the same host is told apart from one before a path holding an @
func TestLeftUserinfo(t *testing.T) {
	for _, c := range []struct {
		in   string
		want bool
	}{
		{"url: postgres://app%3A" + Placeholder + "%40-'0'mK2" + "@db.acme.io/shop", true},
		{"url: postgres://app%3A" + Placeholder + "%40)%23%40!mK2" + "@db.acme.io/shop", true},
		{"url: postgres://app%3A" + Placeholder + "@db.acme.io/shop", false},
		{"url: https://app%3A" + Placeholder + "@git.acme.io/acme/shop.git" + "@v1.2.3", false},
		{"url: postgres://app%3A" + Placeholder + " owner" + "@acme.io", false},
		{"url: postgres://app%3Az7%3A" + Placeholder + "%40ab' mK2" + "@db.acme.io/shop", true},
		{"url: postgres://app%3A" + Placeholder + "%40ab/mK2" + "@db.acme.io/shop", true},
		{"url: postgres://app%3A" + Placeholder + "%40db.acme.io/shop", false},
		{"url: https://" + Placeholder + "@git.acme.io/acme/shop.git" + "@v1.2.3 by ops" + "@acme.io", false},
		{"note: " + Placeholder + " was replaced, ask ops" + "@acme.io", false},
	} {
		if got := leftUserinfo(c.in); got != c.want {
			t.Errorf("leftUserinfo(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

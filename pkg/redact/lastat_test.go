// tests that a URL whose userinfo alone is encoded has its password replaced to the last @ before the URL ends, whatever stop the password holds, and that what follows the URL on the line is kept

package redact

import (
	"math"
	"runtime"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/racebuild"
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
		if !strings.HasPrefix(out, "name: shop\n") || !strings.HasSuffix(out, "\ninterval: 5m") {
			t.Errorf("scrub(%q) = %q, want only the url line changed", in, out)
		}
	}
}

// check that what follows a URL whose password ends at an encoded @, an email, another URL or a flag, is kept, only the password replaced
func TestURLLastAtKeepsTheRest(t *testing.T) {
	const pw = "s3cretpwZq9"
	for _, c := range []struct{ in, want string }{
		{"DATABASE_URL: postgres://app%3A" + pw + "%40db.acme.io/shop # owner ops" + "@acme.io",
			"DATABASE_URL: postgres://app%3A" + Placeholder + "%40db.acme.io/shop # owner ops" + "@acme.io"},
		{`{"db":"postgres://app%3A` + pw + `%40db.acme.io/shop","owner":"ops` + `@acme.io"}`,
			`{"db":"postgres://app%3A` + Placeholder + `%40db.acme.io/shop","owner":"ops` + `@acme.io"}`},
		{"urls: postgres://app%3A" + pw + "%40db.acme.io/shop https://git.acme.io/acme/shop.git" + "@v1.2.3",
			"urls: postgres://app%3A" + Placeholder + "%40db.acme.io/shop https://git.acme.io/acme/shop.git" + "@v1.2.3"},
		{"- --db=postgres://app%3A" + pw + "%40db.acme.io/shop --git=git" + "@github.com:acme/shop.git",
			"- --db=postgres://app%3A" + Placeholder + "%40db.acme.io/shop --git=git" + "@github.com:acme/shop.git"},
		{"next: https%3A%2F%2Fapp%3A" + pw + "%40db.acme.io%2Fshop and mail ops" + "@acme.io",
			"next: https%3A%2F%2Fapp%3A" + Placeholder + "%40db.acme.io%2Fshop and mail ops" + "@acme.io"},
		{"url: postgres://app%3A" + pw + "%40db.acme.io/shop?sslmode=require",
			"url: postgres://app%3A" + Placeholder + "%40db.acme.io/shop?sslmode=require"},
	} {
		out := scrub("name: shop\n" + c.in + "\ninterval: 5m")
		if want := "name: shop\n" + c.want + "\ninterval: 5m"; out != want {
			t.Errorf("scrub(%q)\n = %q\nwant %q", c.in, out, want)
		}
	}
}

// check that a password ending at an encoded @ with a host then text and a later @ after it, like an email or a tag, keeps its real host or is replaced whole, its URL never gets a host the value didnt hold
func TestURLLastAtNoNewHost(t *testing.T) {
	const pw = "s3cretpwZq9"
	ins := []string{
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
	}
	for _, in := range ins {
		out := scrub("name: shop\n" + in + "\ninterval: 5m")
		line := strings.Split(out, "\n")[1]
		// checking that the password is gone and the host after the placeholder is the real one, the host after the input's last encoded @ before its first stop
		if strings.Contains(line, pw) || strings.Contains(line, "z7") {
			t.Errorf("scrub(%q) left the password: %q", in, line)
		}
		if got, ok := hostAfter(line, strings.Index(line, Placeholder)+len(Placeholder)); ok {
			if want := realHost(in); got != want {
				t.Errorf("scrub(%q) = %q, host %q, want %q or the value replaced whole", in, line, got, want)
			}
		}
		// checking that scrubbing the output again changes nothing
		if again := scrub(out); again != out {
			t.Errorf("scrub(scrub(%q)) = %q, want %q", in, again, out)
		}
	}
}

// hostAfter takes a line and a place and gives back the host after the @ there, plain, %40 or %2540, up to what ends a host, and whether an @ is there
func hostAfter(l string, k int) (string, bool) {
	if k < 0 || k > len(l) {
		return "", false
	}
	n := atLen(l[k:])
	if n == 0 {
		return "", false
	}
	h := l[k+n:]
	if e := strings.IndexAny(h, " \t/?#;,&\"<>`)]}%:@"); e >= 0 {
		h = h[:e]
	}
	return h, true
}

// realHost takes a value with one URL whose password ends at an encoded @ and gives back its host, after the last %40 when the run to it holds no stop, else after the first @
func realHost(in string) string {
	p := strings.Index(in, "%3A") + 3
	first := -1
	for k := p; k < len(in); k++ {
		if atLen(in[k:]) > 0 {
			first = k
			break
		}
	}
	last := strings.LastIndex(in, "%40")
	if strings.ContainsAny(in[first:last], " \t/?#;,&\"<>`)]}") {
		last = first
	}
	h, _ := hostAfter(in, last)
	return h
}

// check that a URL whose password is the placeholder already, with an email after it, isnt judged a password again, so scrubbing what scrub gave back changes nothing
func TestURLLastAtPlaceholder(t *testing.T) {
	for _, in := range []string{
		"url: postgres://app%3A" + Placeholder + "%40db.acme.io/shop mail ops" + "@acme.io",
		"url: postgres://app%3A" + Placeholder + "%40db.acme.io/shop?notify=ops" + "@acme.io",
		"url: postgres://app%3A" + Placeholder + "%40db.acme.io/shop owner ops" + "@acme.io\tgit" + "@github.com:acme/shop.git",
	} {
		if why := judge(in); why != "" {
			t.Errorf("judge(%q) = %q, want nothing", in, why)
		}
		v := "name: shop\n" + in + "\ninterval: 5m"
		if out := scrub(v); out != v {
			t.Errorf("scrub(%q) = %q, want it unchanged", v, out)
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
		if want := "name: shop\n" + c.want + "\ninterval: 5m"; out != want {
			t.Errorf("scrub(%q)\n = %q\nwant %q", c.in, out, want)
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
		if want := "name: shop\n" + c.want + "\ninterval: 5m"; out != want {
			t.Errorf("scrub(%q)\n = %q\nwant %q", c.in, out, want)
		}
		if again := scrub(out); again != out {
			t.Errorf("scrub(scrub(%q)) = %q, want %q", c.in, again, out)
		}
	}
}

// check that a line that is only a URL whose password is replaced whole is replaced whole, its scheme isnt read as a key, like postgres:<placeholder>
func TestURLLastAtNoSchemeKey(t *testing.T) {
	for _, in := range []string{
		"postgres://app%3Axxx%40db.acme.io/shop mail ops" + "@acme.io",
		"postgres://app%3A%2A%2A%2A%40db.acme.io/shop mail ops" + "@acme.io",
		"postgres://app%3APa1q%40db.acme.io/shop ops" + "@acme.io and redis://u%3APb2q%40cache.acme.io",
	} {
		out := scrub("name: shop\n" + in + "\ninterval: 5m")
		if want := "name: shop\n" + Placeholder + "\ninterval: 5m"; out != want {
			t.Errorf("scrub(%q)\n = %q\nwant %q", in, out, want)
		}
	}
}

// check that a placeholder before an encoded @ counts as a password left only with another @ before its URL ends, not one later on the line
func TestLeftUserinfoURLEnd(t *testing.T) {
	for _, c := range []struct {
		in   string
		want bool
	}{
		{"DATABASE_URL: postgres://app%3A" + Placeholder + "%40db.acme.io/shop # owner ops" + "@acme.io", false},
		{`{"db":"postgres://app%3A` + Placeholder + `%40db.acme.io/shop","owner":"ops` + `@acme.io"}`, false},
		{"urls: postgres://app%3A" + Placeholder + "%40db.acme.io/shop https://git.acme.io/acme/shop.git" + "@v1.2.3", false},
		{"- --db=postgres://app%3A" + Placeholder + "%40db.acme.io/shop --git=git" + "@github.com:acme/shop.git", false},
		{"next: https%3A%2F%2Fapp%3A" + Placeholder + "%40db.acme.io%2Fshop and mail ops" + "@acme.io", false},
		{"url: postgres://app%3A" + Placeholder + "%40ab mK2" + "%40db.acme.io/shop", true},
		{"url: postgres://app%3A" + Placeholder + "%40ab mK2" + "%2540db.acme.io", true},
		{"url: postgres://app%3A" + Placeholder + "%40ab=mK2 " + "@db.acme.io", true},
	} {
		if got := leftUserinfo(c.in); got != c.want {
			t.Errorf("leftUserinfo(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

// check that leftUserinfo goes through a line of many placeholders before an encoded @ in linear time, a line 8 times longer takes about 8 times as long, a ratio over 24 fails
func TestLeftUserinfoLinear(t *testing.T) {
	// checking if the race detector is on, if so its skipped, the race detector's slowdown is what it would time
	if racebuild.On {
		t.Skip("times the code, the race detector's slowdown would be what it measures")
	}
	const small, large, maxRatio, maxLarge = 1_250, 10_000, 24.0, 10 * time.Second
	// tell times telling n units, the fastest of runs
	tell := func(unit string, n, runs int) time.Duration {
		l := strings.Repeat(unit, n)
		best := time.Duration(math.MaxInt64)
		for range runs {
			runtime.GC()
			start := time.Now()
			leftUserinfo(l)
			best = min(best, time.Since(start))
		}
		return best
	}
	for _, unit := range []string{Placeholder + "%40 ", Placeholder + "%2540 ", Placeholder + "%40/", Placeholder + "%40 a= ", "a%3A%2F%2F" + Placeholder + "%40", "a://" + Placeholder + "%40"} {
		base := max(tell(unit, small, 5), time.Microsecond)
		var took time.Duration
		var ratio float64
		// timing the long line up to 3 times, stopping once its fast enough
		for range 3 {
			took = tell(unit, large, 1)
			ratio = float64(took) / float64(base)
			if took > maxLarge || ratio <= maxRatio {
				break
			}
		}
		t.Logf("%q: %d units %.2fms, %d units %.2fms, ratio %.1f", unit, small, base.Seconds()*1000, large, took.Seconds()*1000, ratio)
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

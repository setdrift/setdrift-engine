// tests that a password assigned in a config file is found whatever characters its value holds, in quotes or not, and that finding it stays linear

package redact_test

import (
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/growth"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// check that a password holding a character code, a list or a comment would start, or a quote, backslash or space, is redacted whole in a ConfigMap's config text
// and that a call reading a value, closed or cut at its quote, is still read as code
func TestAssignedValueCharacters(t *testing.T) {
	const tail = "W2vLr5Tn9Kp3"
	for _, c := range []string{"(", ")", "[", `"`, "'", `\`, ";", "#", " "} {
		pw := "Zq8x" + c + tail
		forms := map[string]string{
			"double": `password: "` + strings.ReplaceAll(strings.ReplaceAll(pw, `\`, `\\`), `"`, `\"`) + `"`,
			"single": `password: '` + strings.ReplaceAll(pw, `'`, `''`) + `'`,
			"json":   `"password": "` + strings.ReplaceAll(strings.ReplaceAll(pw, `\`, `\\`), `"`, `\"`) + `",`,
		}
		// a value the format leaves unquoted can hold the character too, all but a space, quote, # or ; that ends it
		if !strings.ContainsAny(c, ` "'#;`) {
			forms["yaml"] = "password: " + pw
			forms["env"] = "PASSWORD=" + pw
			forms["flag"] = "app --password=" + pw
		}
		for form, line := range forms {
			text := "host: db\n" + line + "\nport: 5432\n"
			v, paths := redact.Values(map[string]any{"app.conf": text})
			got := v.(map[string]any)["app.conf"].(string)
			if len(paths) != 1 || strings.Contains(got, tail) || strings.Contains(got, "Zq8x") || !strings.Contains(got, "port: 5432") {
				t.Errorf("%q in %s: got %q, paths %v", c, form, got, paths)
			}
		}
	}
	// calls a script makes to read a value, not values
	for _, line := range []string{`PASSWORD = os.getenv("SHOP_DB_PASSWORD")`, `password = getenv("DB")`, `password = vault.read_secret()`, `token = sign(payload, key)`, `auth = (USERNAME, PASSWORD)`} {
		if k := redact.CredentialKind("import os\n" + line + "\n"); k != "" {
			t.Errorf("%q read as %s", line, k)
		}
	}
}

// check each way a value is read, on lines no other check reads, a quoted value is a string whatever it looks like, and code is judged by its whole
func TestAssignedValueCode(t *testing.T) {
	for _, c := range []struct {
		name, text string
		// secret is what must not survive, empty for code, which is kept as written
		secret string
	}{
		{"a doubled quote", `x --password='ab''cd9X' --v`, "cd9X"},
		{"an escaped quote", `x --password="ab\"cd9X" --v`, "cd9X"},
		{"few runs around a (", `x --password=a(bcdefgh)Z9 --v`, "bcdefgh"},
		{"a string like a call", `password = "load(Zq8xW2)"`, "Zq8xW2"},
		{"a quoted line like a call", "host: db\ndb_pass = \"load(Zq8xW2)\"\n[x]", "Zq8xW2"},
		// part way through a line only the config file pattern reads the name
		{"few runs, read by the pattern alone", `login with password: a(bcdefgh)Z`, "bcdefgh"},
		{"a string like a call, read by the pattern alone", `login with password: "load(Zq8xW2)"`, "Zq8xW2"},
		{"a call cut at its space", `password=load( x )`, ""},
		{"a call cut at its comma", `password=sign(payload, key)`, ""},
		{"a call with a quoted argument", `password = get_password(user, "x)y")`, ""},
		{"a call closed", `password = load()`, ""},
		{"a call cut at its quote", `password = load("x")`, ""},
		{"a lookup", `password = secrets["db"]`, ""},
		{"a tuple", `token = (user, secret)`, ""},
		{"an environment's member", `password = env.DB_PASSWORD`, ""},
		{"a call then more", `password = load(cfg) if cfg else None`, ""},
	} {
		v, _ := redact.Values(map[string]any{"run": c.text})
		got := v.(map[string]any)["run"].(string)
		if c.secret == "" && got != c.text || c.secret != "" && strings.Contains(got, c.secret) {
			t.Errorf("%s: %q read as %q", c.name, c.text, got)
		}
	}
}

// check that finding an assigned password stays linear on a long value, a quote or ( that never closes, or many assignments, a 1 MB value judged well under a second of CPU
// 16 times longer takes about 16 times as long in linear time and 256 times in quadratic time, so a ratio over 64 fails, between the two
func TestAssignedValueLinear(t *testing.T) {
	const small, large, maxRatio, maxLarge = 64 << 10, 1 << 20, 64.0, time.Second
	shapes := map[string]func(n int) string{
		"open double quote": func(n int) string { return "password: \"" + strings.Repeat("a", n) },
		"open single quote": func(n int) string { return "password: '" + strings.Repeat("a", n) },
		"open paren":        func(n int) string { return "password: Zq8x(" + strings.Repeat("a", n) },
		"escapes":           func(n int) string { return "password: \"" + strings.Repeat(`\"`, n/2) },
		"many assignments":  func(n int) string { return strings.Repeat("password: \"$(x\" ", n/16) },
		"many parens":       func(n int) string { return strings.Repeat("token=a(", n/8) },
		"many lines":        func(n int) string { return strings.Repeat("password: '(\n", n/13) },
		"open expansions":   func(n int) string { return "password: " + strings.Repeat("${A:-", n/5) },
		"nested expansions": func(n int) string {
			return "password: " + strings.Repeat("${A:-", n/6) + "x" + strings.Repeat("}", n/6)
		},
		"many expansions": func(n int) string { return "password: " + strings.Repeat("${A:-Zq8x}", n/10) },
		"open actions":    func(n int) string { return "password: " + strings.Repeat(`{{ default "x" `, n/15) },
		"many maps":       func(n int) string { return "password = " + strings.Repeat(`{"a": `, n/6) },
	}
	// judge times judging a value, the fastest of runs
	judge := func(v string, runs int) time.Duration {
		// invoking growth.PerCall for the CPU time a call takes, not the wall clock, so a loaded machine doesnt fail it, its defined in internal/growth/growth.go
		return growth.PerCall(func() {
			redact.Values(map[string]any{"app.conf": v})
		}, runs)
	}
	for name, shape := range shapes {
		base := max(judge(shape(small), 3), time.Microsecond)
		var took time.Duration
		var ratio float64
		// timing the long value up to 3 times, stopping once its fast enough
		for range 3 {
			took = judge(shape(large), 1)
			ratio = float64(took) / float64(base)
			if took < maxLarge && ratio <= maxRatio {
				break
			}
		}
		t.Logf("%s: 64 KiB %.1fms, 1 MiB %.1fms, ratio %.1f", name, base.Seconds()*1000, took.Seconds()*1000, ratio)
		if ratio > maxRatio || took > maxLarge {
			t.Errorf("%s took %.1fms at 1 MiB, %.1f times as long as at 64 KiB, the limits %v and %.0f", name, took.Seconds()*1000, ratio, maxLarge, maxRatio)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

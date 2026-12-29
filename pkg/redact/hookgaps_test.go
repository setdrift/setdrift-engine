// tests that webhook URLs written in the shapes found leaking in review lose their token, each judged as a webhook URL, not by entropy

package redact

import (
	"math/rand/v2"
	"strings"
	"testing"
)

// randomHex makes n hex digits, random but the same each run, the shape of a git object's ID or an old GitHub token
func randomHex(r *rand.Rand, n int) string {
	const digits = "0123456789abcdef"
	b := make([]byte, n)
	// picking each digit
	for i := range b {
		b[i] = digits[r.IntN(len(digits))]
	}
	return string(b)
}

// check that each shape is judged as a webhook URL, alone and on one line of two, and the token doesnt survive the scrub
func TestHookGaps(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	slack, mixed, lower, hex := randomToken(r, 24), randomToken(r, 32), strings.ToLower(randomToken(r, 32)), randomHex(r, 40)
	const slackWhy, hookWhy = "a Slack webhook URL", "a webhook URL token"
	cases := []struct{ name, value, token, why string }{
		{"JSON-escaped Slack", `https:\/\/hooks.slack.com\/services\/T0SHOP0\/B0SHOP0\/` + slack, slack, slackWhy},
		{"JSON-escaped hooks host", `https:\/\/hooks.shop.example\/notify\/` + mixed, mixed, hookWhy},
		{"JSON-escaped Make", `https:\/\/hook.eu1.make.com\/` + lower, lower, hookWhy},
		{"proxied Make", "https://proxy.shop.example/forward/hook.eu1.make.com/" + lower, lower, hookWhy},
		{"proxied Make without a scheme", "/forward/hook.eu1.make.com/" + lower, lower, hookWhy},
		{"proxied Slack", "https://proxy.shop.example/forward/hooks.slack.com/services/T0SHOP0/B0SHOP0/" + slack, slack, slackWhy},
		{"trailing-dot Make", "hook.eu1.make.com./" + lower, lower, hookWhy},
		{"trailing-dot Make with a scheme", "https://hook.eu1.make.com./" + lower, lower, hookWhy},
		{"trailing-dot hooks host", "https://hooks.shop.example./" + mixed, mixed, hookWhy},
		{"trailing-dot Slack", "hooks.slack.com./services/T0SHOP0/B0SHOP0/" + slack, slack, slackWhy},
		{"commit/id= git ID", "https://hooks.shop.example/commit/id=" + hex, hex, hookWhy},
		{"upper-case Slack", "HOOKS.SLACK.COM/services/T0SHOP0/B0SHOP0/" + slack, slack, slackWhy},
		{"upper-case Slack with a scheme", "https://HOOKS.SLACK.COM/services/T0SHOP0/B0SHOP0/" + slack, slack, slackWhy},
		{"commit) git ID", "https://hooks.shop.example/commit)/" + hex, hex, hookWhy},
		{"commit);x git ID", "https://hooks.shop.example/commit);x/" + hex, hex, hookWhy},
		{"token between equals signs", "https://hooks.shop.example/a=" + mixed + "=b=c", mixed, hookWhy},
		{"Make token between equals signs", "https://hook.eu1.make.com/a=" + lower + "=b=c", lower, hookWhy},
	}
	// a token right after each separator, on a hooks host and on Make
	for _, sep := range []string{",", ":", "+", "!", "*", "$", "@"} {
		cases = append(cases,
			struct{ name, value, token, why string }{"after " + sep, "https://hooks.shop.example/notify" + sep + mixed, mixed, hookWhy},
			struct{ name, value, token, why string }{"Make after " + sep, "https://hook.eu1.make.com/notify" + sep + lower, lower, hookWhy})
	}
	// going through the cases
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// checking what its judged as, matchValue is defined in patterns.go
			if got := matchValue(c.value); got != c.why {
				t.Errorf("matchValue(%q) = %q, want %q", c.value, got, c.why)
			}
			// checking the token doesnt survive on one line of two
			v := "region: us-east-1\nurl: " + c.value
			if out := FieldValue("data.config", v).(string); strings.Contains(out, c.token) {
				t.Errorf("the token was kept in %q", out)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

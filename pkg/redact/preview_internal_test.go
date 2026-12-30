// tests that the collector finds the base64 runs the gatekeeper decodes, by hand, as a regular expression does

package redact

import (
	"encoding/base64"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// check that piecesIn finds the runs [A-Za-z0-9+/]{40,}={0,2} does, in random text of base64 characters, padding and others on one line
func TestPreviewRunsMatchRegexp(t *testing.T) {
	re := regexp.MustCompile(`[A-Za-z0-9+/]{40,}={0,2}`)
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 31))
	const alphabet = "Aa0+/===-_ \t"
	for range 20_000 {
		b := make([]byte, r.IntN(400))
		for i := range b {
			// mostly base64 characters, so runs of 40 and more are common
			if r.IntN(20) == 0 {
				b[i] = alphabet[5+r.IntN(len(alphabet)-5)]
			} else {
				b[i] = alphabet[r.IntN(5)]
			}
		}
		s := string(b)
		var want [][2]int
		for _, at := range re.FindAllStringIndex(s, 7) {
			want = append(want, [2]int{at[0], at[1]})
		}
		var got [][2]int
		for _, p := range piecesIn(s) {
			got = append(got, [2]int{p.start, p.end})
		}
		if len(got) > 7 {
			got = got[:7]
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%q: got %v, want %v", s, got, want)
		}
	}
}

// check that piecesIn reads base64 wrapped into lines of one width as one piece, joined, so a value split across a line break is read whole, and lines of a width thats no multiple of 4 alone too
func TestPiecesJoinWrappedLines(t *testing.T) {
	text := strings.Repeat("line of the shop's settings, region us-east-1\n", 4)
	e := base64.StdEncoding.EncodeToString([]byte(text))
	for _, width := range []int{20, 64, 76} {
		var lines []string
		for rest := e; rest != ""; {
			n := min(width, len(rest))
			lines = append(lines, "    "+rest[:n])
			rest = rest[n:]
		}
		got := piecesIn("settings: |\n" + strings.Join(lines, "\n") + "\n")
		if len(got) != 1 || got[0].text != e {
			t.Errorf("width %d: got %d pieces, want the block joined", width, len(got))
		}
	}
	// lines of 70, no multiple of 4, are read joined and alone
	var lines []string
	for rest := e; rest != ""; {
		n := min(70, len(rest))
		lines = append(lines, rest[:n])
		rest = rest[n:]
	}
	if got := piecesIn(strings.Join(lines, "\n")); len(got) < 2 || got[0].text != e {
		t.Errorf("width 70: got %d pieces, want the block joined then its lines", len(got))
	}
}

// check that previewInflate reads a string once more after it replaced a piece, so a piece that only forms once another is replaced, the placeholder's REDACTED and the text after it, is read too
// the first piece holds a credential, the 32 characters after its = are base64 of another that the gatekeeper reads only joined to REDACTED, so the string is replaced whole
func TestPreviewReadsAgain(t *testing.T) {
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 37))
	key := func() string {
		const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
		b := []byte("AKIA")
		for range 16 {
			b = append(b, alphabet[r.IntN(len(alphabet))])
		}
		return string(b)
	}
	first := base64.StdEncoding.EncodeToString([]byte("aws_access_key_id = " + key() + "\n"))
	second := base64.StdEncoding.EncodeToString([]byte(" " + key() + "   "))
	if !strings.HasSuffix(first, "=") || len(second) != 32 || strings.Contains(second, "=") {
		t.Fatalf("the pieces arent the shape the test needs: %q %q", first, second)
	}
	obj := map[string]any{"data": map[string]any{"blob": first + second}}
	var whys []string
	previewInflate(obj, maxFieldInflate, func(_, why string) { whys = append(whys, why) })
	if got := obj["data"].(map[string]any)["blob"]; got != Placeholder || len(whys) != 1 {
		t.Fatalf("got %q, %v, want the string replaced whole", got, whys)
	}
}

// check that unshownShape finds each shape the unescaped string holds that the string as it is doesnt show, by its text, and none it shows already
func TestUnshownShape(t *testing.T) {
	// key is an AWS access key ID's shape, made at run time, and esc writes it as \u escapes
	key := "AKIA" + strings.Repeat("Q", 16)
	esc := func(s string) string {
		var b strings.Builder
		for _, c := range s {
			b.WriteString(`\u00` + strings.ToLower(strconv.FormatInt(int64(c), 16)))
		}
		return b.String()
	}
	// example is a key shown as it is, of an AWS access key ID's shape and no one's, AWS's documented example is no shape at all
	example := "AKIA" + "SHOPDEMO7KEY2345"
	many := strings.Repeat(example+" ", maxShown+1)
	// a webhook URL shown with \/ for its slashes, its span holds the escapes, made at run time
	webhook := `https:\/\/hooks.slack` + `.com\/services\/T0ABCDEF1\/B0ABCDEF2\/` + strings.Repeat("Qx7", 8)
	for name, c := range map[string]struct {
		s    string
		want bool
	}{
		"nothing shown, a key under escapes":          {esc(key), true},
		"an example shown, a key under escapes":       {example + " " + esc(key), true},
		"a key under escapes, then an example":        {esc(key) + " " + example, true},
		"an example broken by an escape after it":     {example + `\u0041 ` + esc(key), true},
		"an example shown, escapes elsewhere":         {example + ` see https:\/\/acme.io`, false},
		"an example shown, the same example escaped":  {example + " " + esc(example), true},
		"a webhook URL shown with \\/":                {"see " + webhook + " for alerts", false},
		"a webhook URL shown with \\/, a key escaped": {webhook + " " + esc(key), true},
		"past maxShown shown, a key under escapes":    {many + esc(key), true},
		"past maxShown shown, the rest is judged":     {many + `\/`, true},
	} {
		t.Run(name, func(t *testing.T) {
			u, _ := unescapedAll(c.s)
			if got := unshownShape(c.s, u, unescapeShown) != ""; got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

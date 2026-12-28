// tests that a string whose hex escapes a fold splits, three strings deep, still opens the gate that parses the strings in it

package collect

import (
	"fmt"
	"strings"
	"testing"

	yaml "go.yaml.in/yaml/v3"
)

// laughs gives back flow yaml whose nested aliases expand to 9 to the power of 8 nodes
func laughs() string {
	var b strings.Builder
	b.WriteString("{l0: &l0 [x,x,x,x,x,x,x,x,x]")
	for i := 1; i < 8; i++ {
		fmt.Fprintf(&b, ", l%d: &l%d [%s]", i, i, strings.TrimSuffix(strings.Repeat(fmt.Sprintf("*l%d,", i-1), 9), ","))
	}
	b.WriteString("}")
	return b.String()
}

// decoded gives back the string yaml.v3 decodes s to
func decoded(t *testing.T, s string) string {
	t.Helper()
	var v string
	if err := yaml.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("it doesn't decode: %v", err)
	}
	return v
}

// check that the laughs, written with \x26 and \x2a in a double-quoted string, each \x split by an escaped line break in the string around that, and each of those breaks written with trailing spaces or a tab and a blank line in the string around that, single-quoted or double-quoted, is counted as over three strings deep
func TestLineFoldSplitsEscape(t *testing.T) {
	s4 := laughs()
	s3 := `"` + strings.NewReplacer("&", `\x26`, "*", `\x2a`).Replace(s4) + `"`
	s2 := `"` + strings.NewReplacer(`"`, `\"`, `\x26`, "\\\\\\\nx26", `\x2a`, "\\\\\\\nx2a").Replace(s3) + `"`
	for _, pad := range []string{"", "  ", "\t"} {
		single := `'` + strings.ReplaceAll(s2, "\\\n", "\\"+pad+"\n\n") + `'`
		double := `"` + strings.ReplaceAll(strings.NewReplacer(`\`+"\n", "\x00", `\`, `\\`, `"`, `\"`).Replace(s2), "\x00", `\\`+pad+"\n\n") + `"`
		for name, s1 := range map[string]string{"single": single, "double": double} {
			t.Run(fmt.Sprintf("%s, pad %q", name, pad), func(t *testing.T) {
				if decoded(t, s1) != s2 || decoded(t, s2) != s3 || decoded(t, s3) != s4 {
					t.Fatal("the strings don't decode one to the next")
				}
				if strings.Contains(s1, `\x`) || strings.ContainsAny(s1, "&*") {
					t.Fatal("the outer string shows a hex escape, a & or a *")
				}
				if !mayHide([]byte(s1)) {
					t.Error("mayHide passed it, want it parsed")
				}
				if _, over := stringAdds(s1, nestedDepth, checked{}); !over {
					t.Error("got it under the budget, want it over")
				}
			})
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

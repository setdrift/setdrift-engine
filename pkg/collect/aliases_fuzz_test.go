// fuzzes the alias check against a plain count of the nodes yaml.v3 expands to, so no input passes the check while expanding past the budget

package collect_test

import (
	"bytes"
	"strings"
	"testing"

	yaml "go.yaml.in/yaml/v3"

	"setdrift.io/setdrift-engine/pkg/collect"
)

// oracleCap is past the million nodes a file's aliases may add, where the plain count stops
const oracleCap = 1_100_000

// expanded counts n's nodes with each alias followed, the plain way, stopping once left runs out, and gives back what is left
func expanded(n *yaml.Node, left int) int {
	if left <= 0 || n == nil {
		return left
	}
	if n.Kind == yaml.AliasNode {
		return expanded(n.Alias, left)
	}
	left--
	for _, c := range n.Content {
		if left = expanded(c, left); left <= 0 {
			return left
		}
	}
	return left
}

// written counts n's nodes without following an alias
func written(n *yaml.Node) int {
	c := 1
	for _, x := range n.Content {
		c += written(x)
	}
	return c
}

// oracleAdds gives back the nodes aliases add to the documents yaml.v3 decodes from data, up to oracleCap
func oracleAdds(data []byte) int {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	total := 0
	for {
		var n yaml.Node
		if dec.Decode(&n) != nil {
			return total
		}
		w := written(&n)
		left := expanded(&n, w+oracleCap)
		total += w + oracleCap - left - w
		if total > oracleCap {
			return total
		}
	}
}

// FuzzAliasesAdd checks that data the check passes never expands past a million added nodes as yaml.v3 decodes it
func FuzzAliasesAdd(f *testing.F) {
	for _, seed := range [][]byte{
		[]byte(aliasBomb(7, "")),
		encode(breakBomb(7, "\u2028"), 2, true, true),
		encode(breakBomb(7, "\u2029"), 2, false, true),
		encode(breakBomb(7, "\u0085"), 2, true, false),
		[]byte("a: &a [x, *a]\n"),
		[]byte("defaults: &d {a: 1}\nx: {<<: *d}\n"),
		// a flow list sigs.k8s.io/yaml reads the first node of, with a last line yaml.v3 refuses, plain and after a separator kyaml refuses
		[]byte(" [&a " + strings.Repeat("x", 64) + strings.Repeat(", *a", 100) + "]\n: *\n"),
		[]byte(" [&a " + strings.Repeat("x", 64) + strings.Repeat(", *a", 100) + "]\n--- : *\n"),
		// json in a ConfigMap's string a replacement parses as structured data
		[]byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: shop\ndata:\n  cfg: |\n    {\"a\": &s \"" + strings.Repeat("x", 64) + "\", \"b\": [" + strings.TrimSuffix(strings.Repeat("*s, ", 100), ", ") + "]}\n"),
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 8<<10 {
			return
		}
		_, err := collect.AliasesAdd("shop.yaml", data)
		if err == nil {
			if got := oracleAdds(data); got > 1_000_000 {
				t.Errorf("the check passed yaml whose aliases add %d nodes", got)
			}
		}
		// checking that FileAdds refuses all AliasesAdd does, and that each string in a file it passes, parsed as a replacement parses it, adds no more than the budget
		_, ferr := collect.FileAdds("shop.yaml", data)
		if err != nil && ferr == nil {
			t.Errorf("FileAdds passed yaml AliasesAdd refused: %v", err)
		}
		if ferr == nil {
			var n yaml.Node
			if yaml.Unmarshal(data, &n) == nil {
				scalars(&n, func(s string) {
					if got := oracleAdds([]byte(s)); got > 1_000_000 {
						t.Errorf("the check passed yaml holding a string whose aliases add %d nodes", got)
					}
				})
			}
		}
	})
}

// scalars calls f with each scalar's value in n as written, without following an alias
func scalars(n *yaml.Node, f func(string)) {
	if n.Kind == yaml.ScalarNode {
		f(n.Value)
	}
	for _, c := range n.Content {
		scalars(c, f)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

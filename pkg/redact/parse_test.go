// tests that a yaml parse error is described without the content it quotes

package redact

import (
	"strings"
	"testing"

	yamlv3 "go.yaml.in/yaml/v3"
	"sigs.k8s.io/yaml"
)

// check ParseError keeps the line and drops the parser's text, for each parser SetDrift reads files with
func TestParseError(t *testing.T) {
	// split so the scanners dont read it as a real token
	v := "ghp_" + "Zx9Qk2Lm" + "Wv7Rt4Np" + "Ys3Hd8Fb" + "Jc6Ue1Ga"
	var m map[string]any
	var s map[string]string
	var n yamlv3.Node
	var ints map[string]int
	cases := []struct {
		name string
		err  error
		line string
	}{
		{"complex key", yaml.Unmarshal([]byte("? {"+v+": x}\n: y\n"), &m), ""},
		{"syntax", yaml.Unmarshal([]byte("a: b\n"+v+"\n"), &m), "at line 3"},
		{"duplicate key", yaml.UnmarshalStrict([]byte("a: "+v+"\na: b\n"), &s), "at line 2"},
		{"v3 syntax", yamlv3.Unmarshal([]byte("a: [\""+v+"\n"), &n), "at line 2"},
		{"v3 type", yamlv3.Unmarshal([]byte("a: "+v+"\n"), &ints), "at line 1"},
	}
	for _, c := range cases {
		if c.err == nil {
			t.Fatalf("%s: parsed", c.name)
		}
		// invoking ParseError, its defined in parse.go
		got := ParseError(c.err).Error()
		if strings.Contains(got, v[4:12]) || !strings.Contains(got, "yaml doesn't parse "+c.line) {
			t.Errorf("%s: got %q from %q", c.name, got, c.err)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

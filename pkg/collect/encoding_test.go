// tests that yaml in utf-16 or utf-32 is checked as a parser decodes it, so a name's bytes in a wider encoding cant hide an alias from the check

package collect_test

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	yaml "go.yaml.in/yaml/v3"

	"setdrift.io/setdrift-engine/pkg/collect"
)

// breakBomb gives back an alias bomb of levels levels, each anchor's name ended by brk, a unicode line break, rather than a space
func breakBomb(levels int, brk string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "l0: &l0%s  [lol, lol, lol, lol, lol, lol, lol, lol, lol]\n", brk)
	for i := 1; i <= levels; i++ {
		p := fmt.Sprintf("*l%d", i-1)
		fmt.Fprintf(&b, "l%d: &l%d%s  [%s]\n", i, i, brk, strings.Repeat(p+", ", 8)+p)
	}
	return b.String()
}

// encode gives back s in utf-16, when width is 2, or utf-32, when its 4, big-endian when big is set, with a byte order mark when bom is set
func encode(s string, width int, big, bom bool) []byte {
	var units []uint32
	if bom {
		units = append(units, 0xfeff)
	}
	for _, r := range s {
		if width == 2 {
			for _, u := range utf16.Encode([]rune{r}) {
				units = append(units, uint32(u))
			}
			continue
		}
		units = append(units, uint32(r))
	}
	var out []byte
	for _, u := range units {
		for k := range width {
			shift := 8 * k
			if big {
				shift = 8 * (width - 1 - k)
			}
			out = append(out, byte(u>>shift))
		}
	}
	return out
}

// check that a bomb in utf-16 or utf-32, either byte order, with or without a byte order mark, its names ended by U+2028, U+2029 or U+0085, is refused in under a second and 64 MiB
// one yaml.v3 decodes, utf-16 with a byte order mark, is an AliasError, and one it cant decode is refused or doesnt parse, so it cant expand either
func TestRefuseAliasesWideEncodings(t *testing.T) {
	for _, brk := range []string{"\u2028", "\u2029", "\u0085", " "} {
		for _, width := range []int{2, 4} {
			for _, big := range []bool{false, true} {
				for _, bom := range []bool{true, false} {
					name := fmt.Sprintf("U+%04X utf-%d big %v bom %v", []rune(brk)[0], 8*width, big, bom)
					t.Run(name, func(t *testing.T) {
						data := encode(breakBomb(7, brk), width, big, bom)
						var err error
						took, alloc := measure(func() { err = collect.RefuseAliases("shop.yaml", data) })
						if took > time.Second || alloc > 64<<20 {
							t.Errorf("took %v and allocated %d MiB, want under 1s and 64 MiB", took, alloc>>20)
						}
						var n yaml.Node
						parses := yaml.Unmarshal(data, &n) == nil
						var aerr *collect.AliasError
						switch {
						case parses && !errors.As(err, &aerr):
							t.Errorf("yaml.v3 decodes it, got %v, want an AliasError", err)
						case !parses && err == nil:
							t.Errorf("got no error, want it refused or as not parsing")
						}
						if width == 2 && bom && !parses {
							t.Errorf("yaml.v3 doesnt decode utf-16 with a byte order mark, the test's input is wrong")
						}
					})
				}
			}
		}
	}
}

// check that the same file in utf-8 and an ordinary file in utf-16 with anchors still pass
func TestRefuseAliasesWideEncodingsPass(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"utf-16be anchors", encode("defaults: &d {tier: gold}\u2028x: {<<: *d}\n", 2, true, true)},
		{"utf-16le anchors", encode("defaults: &d {tier: gold}\u2029x: {<<: *d}\n", 2, false, true)},
		{"utf-16be no aliases", encode(configMap, 2, true, true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := collect.RefuseAliases("shop.yaml", tc.data); err != nil {
				t.Errorf("got %v, want it to pass", err)
			}
		})
	}
}

// check that a !!binary patch decoding to a utf-16be bomb, its names ended by U+2028, is refused in a Kustomization and in an inline PatchTransformer
func TestCheckKustomizationBinaryUTF16(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString(encode(breakBomb(7, "\u2028"), 2, true, true))
	for _, tc := range []struct{ name, k string }{
		{"patches", "patches:\n- patch: !!binary " + b64 + "\n"},
		{"inline transformer", "transformers:\n- |\n  apiVersion: builtin\n  kind: PatchTransformer\n  metadata:\n    name: p\n  target:\n    kind: Deployment\n  patch: !!binary " + b64 + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			took, alloc := measure(func() { _, err = collect.CheckKustomization("kustomization.yaml", []byte(tc.k)) })
			if err == nil || !strings.Contains(err.Error(), "holds a string whose yaml aliases expand past") {
				t.Errorf("got %v, want an alias refusal", err)
			}
			if took > time.Second || alloc > 64<<20 {
				t.Errorf("took %v and allocated %d MiB, want under 1s and 64 MiB", took, alloc>>20)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

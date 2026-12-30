// tests that every credential shape the gatekeeper refuses is replaced by the collector in every place a snapshot holds it, through the agent's whole pipeline, a ConfigMap, an annotation, a CRD's description, a property's name and the groups left alone
// the values are built from the gatekeeper's own patterns (contract.Shapes), the two detectors are compared value by value in pkg/redact's TestDetectorParity, this test adds the places

package redactparity_test

import (
	"math/rand/v2"
	"regexp/syntax"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
)

// shapeValue is one value built from a shape's pattern, under is true when a repeat in it is one short of its least, so the shape may not refuse it
type shapeValue struct {
	s     string
	under bool
}

// sides are the characters tried on either side of a shape, where its pattern takes any character but some, the ones that join a token to text around it
const sides = " _-./:=+@,;'\"\t\n\\"

// longest is how many past its least an unbounded repeat runs at its longest
const longest = 64

// shapeBuilder builds the values of a pattern, picking its random characters from r
type shapeBuilder struct {
	r *rand.Rand
}

// chars gives back the printable ASCII characters and the whitespace a character class takes
func chars(re *syntax.Regexp) []rune {
	var out []rune
	for c := rune(9); c < 127; c++ {
		if (c >= 32 || c == '\t' || c == '\n' || c == '\r' || c == '\f') && classHas(re, c) {
			out = append(out, c)
		}
	}
	return out
}

// classHas tells if a character class takes c
func classHas(re *syntax.Regexp, c rune) bool {
	for i := 0; i+1 < len(re.Rune); i += 2 {
		if c >= re.Rune[i] && c <= re.Rune[i+1] {
			return true
		}
	}
	return false
}

// wide tells if a class takes any character but some, like [^A-Za-z0-9], its the text around a token, not the token
func wide(re *syntax.Regexp) bool { return classHas(re, 0x10FFFF) }

// pick gives back one character a class takes, a letter or digit when its wide, so a run of them reads as a token
func (b shapeBuilder) pick(re *syntax.Regexp) string {
	set := chars(re)
	if wide(re) {
		set = []rune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789")
	}
	return string(set[b.r.IntN(len(set))])
}

// base gives back the plainest value of re, each repeat at its least or once, each alternative the first, a wide class a space
func (b shapeBuilder) base(re *syntax.Regexp) string {
	return b.values(re)[0].s
}

// once gives back re's base value for a repeat, one random pick of a class each time it repeats
func (b shapeBuilder) once(re *syntax.Regexp) string {
	if re.Op == syntax.OpCharClass {
		return b.pick(re)
	}
	return b.base(re)
}

// values gives back the values of re, the first its base and each other one a single change from it, a repeat at its longest or one short of its least, another alternative, prefix or side character
func (b shapeBuilder) values(re *syntax.Regexp) []shapeValue {
	switch re.Op {
	case syntax.OpLiteral:
		return []shapeValue{{s: string(re.Rune)}}
	case syntax.OpCharClass:
		// a wide class not under a repeat is the character beside a token, each of sides it takes is a value, a small class, like the [sr] of sk_ and rk_, gives each of its own
		if wide(re) {
			out := []shapeValue{}
			for _, c := range sides {
				if classHas(re, c) {
					out = append(out, shapeValue{s: string(c)})
				}
			}
			if len(out) == 0 {
				out = append(out, shapeValue{s: b.pick(re)})
			}
			return out
		}
		set := chars(re)
		if len(set) <= 8 {
			out := make([]shapeValue, len(set))
			for i, c := range set {
				out[i] = shapeValue{s: string(c)}
			}
			return out
		}
		return []shapeValue{{s: b.pick(re)}}
	case syntax.OpAnyCharNotNL, syntax.OpAnyChar:
		return []shapeValue{{s: "a"}}
	case syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText, syntax.OpEmptyMatch, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return []shapeValue{{s: ""}}
	case syntax.OpCapture:
		return b.values(re.Sub[0])
	case syntax.OpAlternate:
		var out []shapeValue
		for _, sub := range re.Sub {
			out = append(out, b.values(sub)...)
		}
		return out
	case syntax.OpConcat:
		parts := make([][]shapeValue, len(re.Sub))
		for i, sub := range re.Sub {
			parts[i] = b.values(sub)
		}
		join := func(at, j int) shapeValue {
			var v shapeValue
			for i, p := range parts {
				c := p[0]
				if i == at {
					c = p[j]
				}
				v.s += c.s
				v.under = v.under || c.under
			}
			return v
		}
		out := []shapeValue{join(-1, 0)}
		for i, p := range parts {
			for j := 1; j < len(p); j++ {
				out = append(out, join(i, j))
			}
		}
		return out
	case syntax.OpStar:
		return b.repeat(re.Sub[0], 0, -1)
	case syntax.OpPlus:
		return b.repeat(re.Sub[0], 1, -1)
	case syntax.OpQuest:
		return b.repeat(re.Sub[0], 0, 1)
	case syntax.OpRepeat:
		return b.repeat(re.Sub[0], re.Min, re.Max)
	}
	panic("a pattern op the shapes test doesnt build: " + re.Op.String())
}

// repeat gives back the values of sub repeated min to max times, max -1 for no end, at its least or once, its longest, one short of its least, and once with each of sub's own values
func (b shapeBuilder) repeat(sub *syntax.Regexp, least, most int) []shapeValue {
	run := func(n int) string {
		var s strings.Builder
		for range n {
			s.WriteString(b.once(sub))
		}
		return s.String()
	}
	n := max(least, 1)
	out := []shapeValue{{s: run(n)}}
	if most == -1 {
		out = append(out, shapeValue{s: run(least + longest)})
	} else if most > n {
		out = append(out, shapeValue{s: run(most)})
	}
	if least == 0 {
		out = append(out, shapeValue{s: ""})
	} else {
		out = append(out, shapeValue{s: run(least - 1), under: true})
	}
	for _, v := range b.values(sub)[1:] {
		out = append(out, shapeValue{s: v.s + run(n-1), under: v.under})
	}
	return out
}

// shapePlaces gives back the objects with v in each place, the whole value of a CRD's description, a ConfigMap's data, an annotation and a custom resource's list, and the places the collector leaves alone but for credentials
func shapePlaces(v string) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, place := range []string{"description", "data", "annotation", "list"} {
		out[place] = placed(place, v)
	}
	for place, obj := range skipPlaces(v) {
		out[place] = obj
	}
	return out
}

// check that each value at a gatekeeper shape's bounds that the gatekeeper refuses as it is, in every place, is replaced by the collector, so the snapshot it sends passes
// and that the values one short of a bound pass the gatekeeper once the collector is done with them too, whether or not they were a shape
func TestGatekeeperShapesCaught(t *testing.T) {
	r := rand.New(rand.NewPCG(97, 101))
	now := time.Now()
	for _, shape := range contract.Shapes() {
		re, err := syntax.Parse(shape.Pattern, syntax.Perl)
		if err != nil {
			t.Fatalf("%s: %v", shape.Rule, err)
		}
		values := shapeBuilder{r}.values(re)
		refused := 0
		for i, v := range values {
			was := false
			for place, obj := range shapePlaces(v.s) {
				// a property's name is a key, a value across lines isnt one
				if place == "a property's name" && strings.ContainsAny(v.s, "\n") {
					continue
				}
				raw := direct(t, now, obj)
				if !v.under && raw == nil {
					t.Errorf("%s value %d in %s: the gatekeeper passes it as it is, the shapes test built it wrong: %q", shape.Rule, i, place, v.s)
					continue
				}
				was = was || raw != nil
				s := memSnapshot(t, now, obj)
				if _, got := contract.Check(t.Context(), gapBody(t, s), now); got != nil {
					t.Errorf("%s value %d in %s: the gatekeeper locked down on what the collector sent: %v, value %q", shape.Rule, i, place, got, v.s)
				}
			}
			if was {
				refused++
			}
		}
		if refused == 0 {
			t.Errorf("%s: no value built refused", shape.Rule)
		}
		t.Logf("%s: %d values, %d refused as they are", shape.Rule, len(values), refused)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

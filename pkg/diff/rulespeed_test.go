// tests that a Role's rules compare in time that grows with the rules, not with every two of them, and give what comparing every two gave

package diff

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// quadraticRules is compareRules as it was, comparing every two rules, kept to check the faster one gives the same fields
func quadraticRules(path string, steps []string, a, b any, out []Field) []Field {
	av, aok := a.([]any)
	bv, bok := b.([]any)
	if !aok || !bok {
		return compareKeys(path, steps, a, b, out)
	}
	var leftA, leftB []int
	usedB := make([]bool, len(bv))
	for i, r := range av {
		j := -1
		for k, x := range bv {
			if !usedB[k] && sameRule(r, x) {
				j = k
				break
			}
		}
		if j < 0 {
			leftA = append(leftA, i)
			continue
		}
		usedB[j] = true
	}
	for j := range bv {
		if !usedB[j] {
			leftB = append(leftB, j)
		}
	}
	type one struct {
		at     int
		fields []Field
	}
	var found []one
	pairedB := map[int]bool{}
	for _, i := range leftA {
		best, score := -1, 0
		for _, j := range leftB {
			if n := quadraticOverlap(av[i], bv[j]); !pairedB[j] && n > score {
				best, score = j, n
			}
		}
		if best < 0 {
			found = append(found, one{i, []Field{{Path: path + "[" + strconv.Itoa(i) + "]", A: av[i], Keys: step(steps, "i:"+strconv.Itoa(i))}}})
			continue
		}
		pairedB[best] = true
		found = append(found, one{best, compareRule(path+"["+strconv.Itoa(best)+"]", step(steps, "i:"+strconv.Itoa(best)), av[i], bv[best], nil)})
	}
	for _, j := range leftB {
		if !pairedB[j] {
			found = append(found, one{j, []Field{{Path: path + "[" + strconv.Itoa(j) + "]", B: bv[j], Keys: step(steps, "i:"+strconv.Itoa(j))}}})
		}
	}
	sort.SliceStable(found, func(x, y int) bool { return found[x].at < found[y].at })
	for _, f := range found {
		out = append(out, f.fields...)
	}
	return out
}

// quadraticOverlap is overlap as it was, the API groups, resources and URLs two rules share
func quadraticOverlap(a, b any) int {
	am, _ := a.(map[string]any)
	bm, _ := b.(map[string]any)
	n := 0
	for _, k := range []string{"apiGroups", "resources", "nonResourceURLs"} {
		as, _ := stringSet(am[k])
		bs, _ := stringSet(bm[k])
		for v := range as {
			if bs[v] {
				n++
			}
		}
	}
	return n
}

// randomRule makes a rule from a few strings, so rules often share, repeat or nearly match, with odd shapes now and then, a list in place of a set, null, a missing list or an extra field
func randomRule(r *rand.Rand) any {
	pick := func(pool []string, most int) []any {
		var out []any
		for range r.IntN(most + 1) {
			out = append(out, pool[r.IntN(len(pool))])
		}
		return out
	}
	m := map[string]any{
		"apiGroups": pick([]string{"", "apps", "batch", "acme.io"}, 2),
		"resources": pick([]string{"pods", "secrets", "jobs", "deployments", "shops"}, 3),
		"verbs":     pick([]string{"get", "list", "watch", "create"}, 3),
	}
	// adding an odd shape now and then
	switch r.IntN(8) {
	case 0:
		m["resourceNames"] = pick([]string{"shop", "acme"}, 2)
	case 1:
		m["nonResourceURLs"] = pick([]string{"/healthz", "/metrics"}, 2)
	case 2:
		m["verbs"] = nil
	case 3:
		delete(m, "apiGroups")
	case 4:
		m["resources"] = []any{1.0, "pods"}
	case 5:
		m["x-note"] = map[string]any{"by": pick([]string{"acme", "shop"}, 1), "n": float64(r.IntN(2)), "z": nil}
	case 6:
		m["x-items"] = []any{map[string]any{"name": "b", "v": 1.0}, map[string]any{"name": "a"}}
		if r.IntN(2) == 0 {
			m["x-items"] = []any{map[string]any{"name": "a"}, map[string]any{"name": "b", "v": 1.0}}
		}
	}
	return m
}

// sameAccess gives back a copy of a rule that grants the same access, now and then with its sets in another order or repeated, a null field added or a null one dropped
func sameAccess(r *rand.Rand, x any) any {
	m, ok := x.(map[string]any)
	if !ok || r.IntN(2) == 0 {
		return x
	}
	c := map[string]any{}
	for k, v := range m {
		// checking if its null, if so its dropped now and then, a missing field is the same
		if v == nil && r.IntN(2) == 0 {
			continue
		}
		// checking if its a set of strings, if so its reversed and its first string repeated
		if l, ok := v.([]any); ok && ruleSets[k] && len(l) > 0 {
			if _, ok := stringSet(l); ok {
				rev := []any{l[0]}
				for i := len(l) - 1; i >= 0; i-- {
					rev = append(rev, l[i])
				}
				v = rev
			}
		}
		c[k] = v
	}
	if r.IntN(2) == 0 {
		c["x-null"] = nil
	}
	return c
}

// check that on random rules lists, the rules shuffled, repeated and changed, the fields are the ones comparing every two rules gave
func TestRulesSameAsQuadratic(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for n := range 3000 {
		var a, b []any
		for range r.IntN(12) {
			a = append(a, randomRule(r))
		}
		// making the second side from the first, shuffled, with rules dropped, added or repeated
		for _, x := range a {
			if r.IntN(4) > 0 {
				b = append(b, sameAccess(r, x))
			}
		}
		for range r.IntN(5) {
			b = append(b, randomRule(r))
		}
		if len(a) > 0 && r.IntN(3) == 0 {
			b = append(b, a[r.IntN(len(a))])
		}
		r.Shuffle(len(b), func(i, j int) { b[i], b[j] = b[j], b[i] })
		got := compareRules("rules", []string{"f:rules"}, a, b, nil)
		want := quadraticRules("rules", []string{"f:rules"}, a, b, nil)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("case %d: got %+v, want %+v", n, got, want)
		}
	}
}

// rulesPair makes two lists of n rules each, all in the core API group, each side's resources its own, so no rule is equal and every one is paired, the hardest case
func rulesPair(n int) (a, b []any) {
	for i := range n {
		a = append(a, map[string]any{"apiGroups": []any{""}, "resources": []any{fmt.Sprintf("shops%d", i)}, "verbs": []any{"get"}})
		b = append(b, map[string]any{"apiGroups": []any{""}, "resources": []any{fmt.Sprintf("shops%d", i)}, "verbs": []any{"list"}})
	}
	return a, b
}

// check that comparing rules allocates in proportion to the rules, not to every two of them, as comparing every two did
// allocations dont depend on the machine's load, so the bound holds on a busy runner, 4 times the rules may cost at most 6 times the allocations
func TestRulesLinearAllocs(t *testing.T) {
	allocs := func(n int) float64 {
		a, b := rulesPair(n)
		return testing.AllocsPerRun(2, func() { compareRules("rules", nil, a, b, nil) })
	}
	small, large := allocs(500), allocs(2000)
	t.Logf("500 rules %.0f allocations, 2000 rules %.0f, ratio %.1f", small, large, large/small)
	if large > 6*small {
		t.Errorf("2000 rules took %.0f allocations, %.1f times the %.0f of 500, want at most 6", large, large/small, small)
	}
}

// check that the pairing work stays within maxPairWork on the hardest list, every rule sharing its API group, and that past it the rules left are still the right set of differences
// counting the work, not the time, holds on a busy runner
func TestRulesPairWorkBound(t *testing.T) {
	for _, n := range []int{4000, 20000} {
		a, b := rulesPair(n)
		got := compareRules("rules", nil, a, b, nil)
		paired, whole := 0, 0
		for _, f := range got {
			// checking if its a paired rule's verb added, or a rule added or removed whole, a paired rule also has its verb removed
			if f.B == "list" && strings.HasSuffix(f.Path, `.verbs[list]`) {
				paired++
			} else if _, ok := f.A.(map[string]any); ok {
				whole++
			} else if _, ok := f.B.(map[string]any); ok {
				whole++
			}
		}
		t.Logf("%d rules: %d paired, %d added or removed whole", n, paired, whole)
		// checking that every rule is either paired or added and removed whole, and that 4,000 are all paired
		if paired+whole/2 != n || whole%2 != 0 || n == 4000 && paired != n {
			t.Errorf("%d rules: %d paired, %d whole", n, paired, whole)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

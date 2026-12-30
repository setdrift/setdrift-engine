// tests that the prescan guesses what a check reads closely enough to let every real-looking snapshot through and turn a crafted one away early, naming why and where but never a value

package contract

import (
	"encoding/base32"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/internal/testguard"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// costliest gives back a ConfigMap as large as a manifest may be with the shape that makes a check read the most for its size, as the round 6 review found it:
// base32 of base32 of base32 of settings text, wrapped at 64 with \n and a tail of 1 mod 4 so its lines are read alone too, in an annotation, with \/ and %41 so its read twice more
func costliest(t *testing.T, i int) *snapshotv1alpha1.Resource {
	t.Helper()
	enc := base32.StdEncoding.WithPadding(base32.NoPadding)
	s := prose((MaxManifest - 1024) * 125 / 1000 / 2)
	for range 3 {
		s = enc.EncodeToString([]byte(s))
	}
	var b strings.Builder
	for len(s) > 64 {
		b.WriteString(s[:64])
		b.WriteString("\n")
		s = s[64:]
	}
	b.WriteString(s)
	// a tail that makes the joined block 1 mod 4, so the gatekeeper reads its lines alone too
	for (len(strings.ReplaceAll(b.String(), "\n", "")))%4 != 1 {
		b.WriteString("A")
	}
	b.WriteString(` see https:\/\/acme.io\/shop?q=%41`)
	r := configMap(t, map[string]any{"color": "teal"}, map[string]any{"acme.io/state": b.String()})
	name := fmt.Sprintf("web-%02d", i)
	r.ManifestJson = strings.Replace(r.ManifestJson, `"name":"web"`, `"name":"`+name+`"`, 1)
	r.Name = name
	return r
}

// widestCopy is widest with its value in an annotation, which is read once more for a Secret's copy, a layer at a time, Kubernetes caps an object's annotations at 256 KiB, so only a crafted snapshot holds it, costliest too
func widestCopy(t *testing.T, i int) *snapshotv1alpha1.Resource {
	t.Helper()
	r := configMap(t, map[string]any{"color": "teal"}, map[string]any{"acme.io/state": thrice(prose((MaxManifest - 256) * 27 / 64))})
	name := fmt.Sprintf("web-%02d", i)
	r.ManifestJson = strings.Replace(r.ManifestJson, `"name":"web"`, `"name":"`+name+`"`, 1)
	r.Name = name
	return r
}

// escapedThrice gives back a ConfigMap with as much data as Kubernetes allows, its value base64 of base64 of settings text written as \u escapes, so each layer is read again unescaped
func escapedThrice(t *testing.T, i int) *snapshotv1alpha1.Resource {
	t.Helper()
	var b strings.Builder
	for _, c := range prose((realData - 1024) * 9 / 16 / 6) {
		fmt.Fprintf(&b, `\u%04x`, c)
	}
	v := b.String()
	for range 2 {
		v = base64.StdEncoding.EncodeToString([]byte(v))
	}
	r := configMap(t, map[string]any{"blob": v}, nil)
	name := fmt.Sprintf("web-%02d", i)
	r.ManifestJson = strings.Replace(r.ManifestJson, `"name":"web"`, `"name":"`+name+`"`, 1)
	r.Name = name
	return r
}

// many gives back a snapshot of as many copies of one manifest as fit the contract
func many(t *testing.T, make func(*testing.T, int) *snapshotv1alpha1.Resource) *snapshotv1alpha1.Snapshot {
	t.Helper()
	return clean(func(s *snapshotv1alpha1.Snapshot) {
		s.Resources = nil
		for i := 0; ; i++ {
			r := make(t, i)
			if size(s)+len(r.ManifestJson)+1024 > MaxDecompressed {
				break
			}
			s.Resources = append(s.Resources, r)
		}
	})
}

// guessOf gives back what the prescan guesses a snapshot's check reads, all of it, past the budget too
func guessOf(s *snapshotv1alpha1.Snapshot) float64 {
	g := &guess{inflate: MaxSnapshotInflate}
	for _, r := range s.GetResources() {
		scanStrings(r.GetManifestJson(), func(v string, annotation bool, _ func() string) bool {
			cost, _ := g.field(v, annotation)
			g.total += cost
			return true
		})
	}
	return g.total
}

// check that the prescan's guess of one manifest of each shape is within a quarter of what its check reads, and that the snapshots of as many as fit fall on the right side of the budget
func TestPrescanGuess(t *testing.T) {
	testguard.Heavy(t)
	for name, c := range map[string]struct {
		make func(*testing.T, int) *snapshotv1alpha1.Resource
		pass bool
	}{
		"the largest real-looking":                                    {widest, true},
		"the same in annotations, past the 256 KiB Kubernetes allows": {widestCopy, false},
		"base64 of base64 of \\u escapes":                             {escapedThrice, true},
		"the costliest crafted":                                       {costliest, false},
	} {
		t.Run(name, func(t *testing.T) {
			one := clean(func(s *snapshotv1alpha1.Snapshot) { s.Resources = []*snapshotv1alpha1.Resource{c.make(t, 0)} })
			b := body(t, one)
			g := guarded(t, oneCeiling, oneTime)
			_, v, read := check(g.Ctx, b, now)
			t.Logf("the heap grew %d MiB at most", g.Stop(t)>>20)
			if v != nil {
				t.Fatalf("one manifest: %v", v)
			}
			got := guessOf(one)
			t.Logf("one manifest reads %.1f MiB, guessed %.1f MiB", float64(read)/(1<<20), got/(1<<20))
			if got < float64(read)*0.75 || got > float64(read)*1.25 {
				t.Errorf("the guess %.1f MiB is more than a quarter off the %.1f MiB read", got/(1<<20), float64(read)/(1<<20))
			}
			s := many(t, c.make)
			total := guessOf(s)
			t.Logf("%d of them guessed %.0f MiB, the budget is %d MiB", len(s.Resources), total/(1<<20), prescanBudget>>20)
			if (total <= prescanBudget) != c.pass {
				t.Errorf("guessed %.0f MiB, want it on the other side of %d MiB", total/(1<<20), prescanBudget>>20)
			}
		})
	}
}

// check that strings outside the manifests count too, many findings whose messages are base32 three deep are refused before their check
func TestPrescanCountsMessages(t *testing.T) {
	enc := base32.StdEncoding.WithPadding(base32.NoPadding)
	m := prose(MaxString * 125 / 1000 / 2)
	for range 3 {
		m = enc.EncodeToString([]byte(m))
	}
	s := clean(func(s *snapshotv1alpha1.Snapshot) {
		r := s.Resources[0]
		for range 4000 {
			r.Findings = append(r.Findings, &snapshotv1alpha1.Finding{Code: "SHOP_NOTE", Message: m[:min(len(m), MaxString)]})
		}
	})
	restore := SetPrescanBudget(16 << 20)
	defer restore()
	if v := prescan(s); v == nil || v.Rule != RuleCostly || !strings.HasPrefix(v.Where, "snapshot.resources[") {
		t.Fatalf("got %v, want %s at a finding", v, RuleCostly)
	}
}

// stringBytes gives back the bytes of every string of a snapshot's manifests, all a prescan that never stopped would go over
func stringBytes(s *snapshotv1alpha1.Snapshot) int {
	n := 0
	for _, r := range s.GetResources() {
		scanStrings(r.GetManifestJson(), func(v string, _ bool, _ func() string) bool {
			n += len(v)
			return true
		})
	}
	return n
}

// check that the crafted snapshot is refused early, as check-too-costly, naming the object and field and why, never a value, and that the largest real-looking one passes the prescan
// how early is told by the work done, never by the time it took, which a busy machine or the race detector stretches: the check reads nothing in full, the prescan goes over under half the snapshot's strings, and the heap stays under its ceiling
func TestPrescanRefusesCrafted(t *testing.T) {
	crafted := many(t, costliest)
	b := body(t, crafted)
	g := guarded(t, craftedCeiling, craftedTime)
	var v *Violation
	var read int
	took, _ := testguard.Spent(func() { _, v, read = check(g.Ctx, b, now) })
	t.Logf("the heap grew %d MiB at most, its ceiling is %d MiB", g.Stop(t)>>20, craftedCeiling>>20)
	if v == nil || v.Rule != RuleCostly || !v.Refuse() || v.Retry() {
		t.Fatalf("got %v, want %s", v, RuleCostly)
	}
	// the body is decompressed and unmarshaled before the prescan, both bounded by MaxDecompressed, so the work past them is the prescan's
	if read != 0 {
		t.Errorf("the check read %d MiB in full, want nothing read before the refusal", read>>20)
	}
	// the crafted snapshot is guessed at about three times the budget, so a prescan that stops at the budget goes over about a third of it, invoking prescanSeen and stringBytes, theyre defined in prescan.go and above
	_, seen := prescanSeen(crafted)
	all := stringBytes(crafted)
	t.Logf("the prescan went over %.1f of the %.1f MiB of strings", float64(seen)/(1<<20), float64(all)/(1<<20))
	if seen > all/2 {
		t.Errorf("the prescan went over %d of %d bytes of strings before refusing, want under half", seen, all)
	}
	// an annotation's key is shown as checkObject shows it, by shownKey
	if !strings.Contains(v.Where, "ConfigMap shop/web-") || !strings.Contains(v.Where, "metadata.annotations."+shownKey("acme.io/state")) {
		t.Errorf("the place: %s", v.Where)
	}
	if !strings.Contains(v.Reason(), "looks encoded 3 layers deep") || strings.Contains(v.Reason(), "ConfigMap") {
		t.Errorf("the reason: %s", v.Reason())
	}
	if strings.Contains(v.Where, "MZXW") || strings.Contains(v.Where, "teal") {
		t.Errorf("a value reached Where: %s", v.Where)
	}
	t.Logf("refused in %s of CPU: %s", took, v.Where)
	for name, s := range map[string]*snapshotv1alpha1.Snapshot{"the largest real-looking snapshot": largest(t), "a typical 10 MB snapshot": typical(t, 10<<20)} {
		took, _ := testguard.Spent(func() {
			if v := prescan(s); v != nil {
				t.Errorf("%s: %v", name, v)
			}
		})
		t.Logf("%s passed the prescan in %s of CPU", name, took)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

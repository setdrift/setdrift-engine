// Package foundmatrix holds every way a reported value can move between the report and a later capture, for the engine's tests and the platform's to run the same cases
// the values are fakes, made at run time, a short plain one a detector misses and a long random-looking one
package foundmatrix

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// fake keys shaped like an ID, names redact shows as stand-ins, their first digit sets their order, put together at run time so no scanner reads them as keys
var (
	idKey1 = "1a2b3c4d" + "5e6f7081"
	idKey5 = "5a2b3c4d" + "5e6f7085"
)

// SecretLookingKeys are the fake ID-shaped keys the cases use, a record must never name one
var SecretLookingKeys = []string{idKey1, idKey5}

// Case is one way a value moves, V in the manifests standing for the value and V2 for it rotated
type Case struct {
	Name string
	// Reported is the manifest the customer reported from, Captured the one captured later
	Reported, Captured string
	// Keys are the field's steps in Reported, as diff gives them
	Keys []string
	// Kept are values that must stay when the value is marked, the ones around it the steps as written dont reach, a mark never blanks less than no mark
	Kept []string
}

// Cases gives back every way a value can move
func Cases() []Case {
	return []Case{
		{"an arg inserted before it", `{"args":["--password","V","--color","teal"]}`,
			`{"args":["--verbose","--password","V","--color","teal"]}`, []string{"f:args", "i:1"}, []string{"--verbose", "teal"}},
		{"an arg deleted before it", `{"args":["--verbose","--password","V","--color","teal"]}`,
			`{"args":["--password","V","--color","teal"]}`, []string{"f:args", "i:2"}, []string{"--password", "teal"}},
		{"the args reordered", `{"args":["--password","V","--color","teal"]}`,
			`{"args":["--color","teal","--password","V"]}`, []string{"f:args", "i:1"}, []string{"--password"}},
		{"the list shrunk past it", `{"args":["--color","teal","--password","V"]}`,
			`{"args":["--password","V"]}`, []string{"f:args", "i:3"}, nil},
		{"the value rotated in place", `{"args":["--password","V","--color","teal"]}`,
			`{"args":["--password","V2","--color","teal"]}`, []string{"f:args", "i:1"}, []string{"--password", "teal"}},
		{"a named item inserted before it", `{"items":[{"name":"db","value":"V"}]}`,
			`{"items":[{"name":"color","value":"teal"},{"name":"db","value":"V"}]}`, []string{"f:items", "i:0", "f:value"}, []string{"db"}},
		{"an unnamed item inserted before it", `{"items":[{"value":"V"}]}`,
			`{"items":[{"value":"teal"},{"value":"V"}]}`, []string{"f:items", "i:0", "f:value"}, nil},
		{"an env item inserted before it", `{"env":[{"name":"` + idKey5 + `","value":"V"}]}`,
			`{"env":[{"name":"` + idKey1 + `","value":"teal"},{"name":"` + idKey5 + `","value":"V"}]}`, []string{"f:env", "n:" + idKey5, "f:value"}, nil},
		{"a stand-in then an index", `{"spec":{"` + idKey5 + `":["V","x"],"color":"teal"}}`,
			`{"spec":{"` + idKey1 + `":["teal"],"` + idKey5 + `":["x","V"],"color":"teal"}}`, []string{"f:spec", "f:" + idKey5, "i:0"}, []string{"teal"}},
		{"a key added before a stand-in", `{"data":{"color":"teal","` + idKey5 + `":"V"}}`,
			`{"data":{"` + idKey1 + `":"teal","color":"teal","` + idKey5 + `":"V"}}`, []string{"f:data", "f:" + idKey5}, []string{"teal"}},
		{"the value moved to another key", `{"data":{"PASSWORD":"V","color":"teal"}}`,
			`{"data":{"DB_PASS":"V","color":"teal"}}`, []string{"f:data", "f:PASSWORD"}, []string{"teal"}},
		{"a key added before a stand-in label key", `{"metadata":{"name":"web","labels":{"app":"web","` + idKey5 + `":"V"}}}`,
			`{"metadata":{"name":"web","labels":{"app":"web","` + idKey1 + `":"teal","` + idKey5 + `":"V"}}}`, []string{"f:metadata", "f:labels", "f:" + idKey5}, []string{"web"}},
		{"the value moved to another container", `{"spec":{"containers":[{"name":"web","env":[{"name":"DB_PASSWORD","value":"V"},{"name":"COLOR","value":"teal"}]},{"name":"side","env":[{"name":"COLOR","value":"teal"}]}]}}`,
			`{"spec":{"containers":[{"name":"web","env":[{"name":"COLOR","value":"teal"}]},{"name":"side","env":[{"name":"COLOR","value":"teal"},{"name":"DB_PASSWORD","value":"V"}]}]}}`,
			[]string{"f:spec", "f:containers", "n:web", "f:env", "n:DB_PASSWORD", "f:value"}, []string{"teal", "web", "side", "DB_PASSWORD"}},
		{"the value moved into an annotation, the data removed", `{"metadata":{"name":"web"},"data":{"PASSWORD":"V","color":"teal"}}`,
			`{"metadata":{"name":"web","annotations":{"note":"V"}},"binaryData":{"logo":"eA=="}}`, []string{"f:data", "f:PASSWORD"}, []string{"web", "eA=="}},
	}
}

// Unusable is a mark that cant be used, why it cant and the key the value is blanked with
type Unusable struct {
	Name string
	// Value is the value reported, its mark changed or not
	Value agentprotocol.ReportedValue
	// Key is the key blanking is given
	Key []byte
	// Reason is the Fallback reason every fallback must give
	Reason string
}

// Unusables gives back every way the mark of v, made under key, cant be trusted, other a second 32-byte key: no key, a key of each wrong length, another key, a check that isnt, another key's check, a hash that isnt, anchors that dont match the steps, inner hashes that arent a pair of hashes, and another key's empty mark
// an empty mark made under key is no such way, it tells nothing and its value is followed as with no mark
func Unusables(v agentprotocol.ReportedValue, key, other []byte) ([]Unusable, error) {
	if v.Mark == nil {
		return nil, fmt.Errorf("the value isnt marked")
	}
	with := func(change func(m *agentprotocol.ReportedMark)) agentprotocol.ReportedValue {
		x := v
		m := *v.Mark
		m.Anchors = append([]string(nil), m.Anchors...)
		change(&m)
		x.Mark = &m
		return x
	}
	otherEmpty, ok := redact.EmptyMark(other)
	if !ok {
		return nil, fmt.Errorf("no empty mark")
	}
	long := append(append([]byte(nil), key...), 1)
	return []Unusable{
		{"no key", v, nil, redact.FallbackMarkUnverifiable},
		{"a 16-byte key", v, key[:16], redact.FallbackMarkUnverifiable},
		{"a 31-byte key", v, key[:31], redact.FallbackMarkUnverifiable},
		{"a 33-byte key", v, long, redact.FallbackMarkUnverifiable},
		{"another key", v, other, redact.FallbackMarkUnverifiable},
		{"no check", with(func(m *agentprotocol.ReportedMark) { m.Check = "" }), key, redact.FallbackMarkUnverifiable},
		{"a check in capitals", with(func(m *agentprotocol.ReportedMark) { m.Check = strings.ToUpper(m.Check) }), key, redact.FallbackMarkUnverifiable},
		{"another key's check", with(func(m *agentprotocol.ReportedMark) { m.Check = otherEmpty.Check }), key, redact.FallbackMarkUnverifiable},
		{"a hash that isnt", with(func(m *agentprotocol.ReportedMark) { m.Sum = "not-a-hash" }), key, redact.FallbackMarkMalformed},
		{"anchors too few", with(func(m *agentprotocol.ReportedMark) { m.Anchors = []string{""} }), key, redact.FallbackMarkMalformed},
		{"an anchor that isnt", with(func(m *agentprotocol.ReportedMark) {
			m.Anchors = make([]string, len(v.Keys))
			m.Anchors[len(m.Anchors)-1] = "x"
		}), key, redact.FallbackMarkMalformed},
		{"one inner hash", with(func(m *agentprotocol.ReportedMark) { m.Inner = []string{m.Check} }), key, redact.FallbackMarkMalformed},
		{"an inner hash that isnt", with(func(m *agentprotocol.ReportedMark) { m.Inner = []string{m.Check, "x"} }), key, redact.FallbackMarkMalformed},
		{"another key's empty mark", with(func(m *agentprotocol.ReportedMark) { *m = *otherEmpty }), key, redact.FallbackMarkUnverifiable},
	}, nil
}

// Values gives back a fake value of each kind, by kind
func Values() map[string]string {
	sum := sha256.Sum256([]byte("acme-shop-fake"))
	return map[string]string{"low entropy": "pw1", "high entropy": hex.EncodeToString(sum[:])[:24]}
}

// Rotated is the value a case's V2 stands for
func Rotated(val string) string { return val + "-rotated" }

// Manifests gives back the case's manifests with val in them
func (c Case) Manifests(val string) (reported, captured string) {
	fill := func(m string) string { return strings.ReplaceAll(strings.ReplaceAll(m, "V2", Rotated(val)), "V", val) }
	return fill(c.Reported), fill(c.Captured)
}

// Moves tells if the value moved between the manifests, a value rotated in place hasnt
func (c Case) Moves() bool { return !strings.Contains(c.Captured, "V2") }

// Report gives back the value a customer reports against the manifest reported, its steps as ingest stores them, marked under key when key isnt nil
func (c Case) Report(reported string, key []byte) (agentprotocol.ReportedValue, error) {
	var root any
	if err := json.Unmarshal([]byte(reported), &root); err != nil {
		return agentprotocol.ReportedValue{}, err
	}
	steps := redact.ReportedKeys(root, c.Keys)
	v := agentprotocol.ReportedValue{Kind: "ConfigMap", Namespace: "shop", Name: "web", Keys: steps, Path: redact.RecordPath(root, c.Keys)}
	if key != nil {
		mark, ok := redact.MarkReported(reported, steps, key)
		if !ok {
			return v, fmt.Errorf("%s: the report couldnt be marked", c.Name)
		}
		v.Mark = mark
	}
	return v, nil
}

// Drifts tells if any of the report's steps can drift, an index or a stand-in
func Drifts(keys []string) bool {
	for _, k := range keys {
		if strings.HasPrefix(k, "i:") || strings.HasPrefix(k, "f:redacted-key") || strings.HasPrefix(k, "n:redacted-key") {
			return true
		}
	}
	return false
}

// Snapshot gives back a snapshot of the one ConfigMap the cases report on, its manifest m, its hash recorded
func Snapshot(m string) *snapshotv1alpha1.Snapshot {
	return &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "web", ManifestJson: m, Sha256: "x"}}}
}

// Problems gives back what is wrong with r once val was blanked: a form of the value left, a field blanked without a record of its own, a record path not in its one form or naming a secret-looking key
func Problems(r *snapshotv1alpha1.Resource, val string) []string {
	var out []string
	got := r.GetManifestJson()
	for _, v := range []string{val, Rotated(val)} {
		if strings.Contains(got, `"`+v+`"`) {
			out = append(out, "the reported value went out unblanked")
		}
	}
	// a field of binaryData holds the placeholder as base64
	blanks := strings.Count(got, redact.Placeholder) + strings.Count(got, base64.StdEncoding.EncodeToString([]byte(redact.Placeholder)))
	if len(r.GetRedactions()) != blanks {
		out = append(out, fmt.Sprintf("%d fields blanked, %d records", blanks, len(r.GetRedactions())))
	}
	seen := map[string]bool{}
	for _, red := range r.GetRedactions() {
		p := red.GetPath()
		if seen[p] {
			out = append(out, "two records share a path")
		}
		seen[p] = true
		if redact.SafePath(p) != p || strings.Contains(p, ".redacted-key") {
			out = append(out, "a record path isnt in its one form")
		}
		for _, k := range SecretLookingKeys {
			if strings.Contains(p, k) {
				out = append(out, "a record names a secret-looking key")
			}
		}
	}
	return out
}

// Unkept gives back the values of c.Kept that r doesnt hold
func (c Case) Unkept(r *snapshotv1alpha1.Resource) []string {
	var out []string
	for _, k := range c.Kept {
		if !strings.Contains(r.GetManifestJson(), `"`+k+`"`) {
			out = append(out, k)
		}
	}
	return out
}

// Pair is two values reported in one object, whose order must never change what is blanked
type Pair struct {
	Name string
	// Reported is the manifest both were reported from, Captured the one captured later, <A> and <B> standing for the two values
	Reported, Captured string
	// Keys are each value's steps in Reported, as diff gives them
	Keys [2][]string
	// Blanked is how many fields blanking both blanks, the steps as written of each included, Kept the values that must stay
	Blanked int
	Kept    []string
	// Prior marks the second value from Reported with the first blanked in it already, a stored copy the rewrite blanked before the second was reported
	Prior bool
}

// pair values, fakes put together at run time
var (
	pairA = "fake-acme-" + "a1a1"
	pairB = "fake-acme-" + "b2b2"
)

// PairValues are the two fake values a pair's manifests hold, a record or a manifest blanked must hold neither
func PairValues() [2]string { return [2]string{pairA, pairB} }

// Pairs gives back every pair the order tests run
func Pairs() []Pair {
	adjacent := `{"args":["--a","<A>","<B>","--keep","kept"]}`
	env := `{"env":[{"name":"DB","value":"<A>"},{"name":"LOG","value":"info"},{"name":"API","value":"<B>"}]}`
	return []Pair{
		{Name: "two args side by side", Reported: adjacent, Captured: adjacent,
			Keys: [2][]string{{"f:args", "i:1"}, {"f:args", "i:2"}}, Blanked: 2, Kept: []string{"--a", "--keep", "kept"}},
		{Name: "two args side by side, an arg inserted before them", Reported: adjacent, Captured: `{"args":["--verbose","--a","<A>","<B>","--keep","kept"]}`,
			Keys: [2][]string{{"f:args", "i:1"}, {"f:args", "i:2"}}, Blanked: 3, Kept: []string{"--verbose", "--keep", "kept"}},
		{Name: "two args side by side, the second marked with the first blanked", Reported: adjacent, Captured: adjacent,
			Keys: [2][]string{{"f:args", "i:1"}, {"f:args", "i:2"}}, Blanked: 2, Kept: []string{"--a", "--keep", "kept"}, Prior: true},
		{Name: "two args side by side reversed, an arg inserted", Reported: `{"args":["--f","<B>","<A>","--keep","kept"]}`,
			Captured: `{"args":["-v","--f","<B>","<A>","--keep","kept"]}`,
			Keys:     [2][]string{{"f:args", "i:2"}, {"f:args", "i:1"}}, Blanked: 3, Kept: []string{"-v", "--keep", "kept"}},
		{Name: "two env values, an item inserted before them", Reported: env,
			Captured: `{"env":[{"name":"TZ","value":"utc"},{"name":"DB","value":"<A>"},{"name":"LOG","value":"info"},{"name":"API","value":"<B>"}]}`,
			Keys:     [2][]string{{"f:env", "i:0", "f:value"}, {"f:env", "i:2", "f:value"}}, Blanked: 4},
	}
}

// fill puts the pair's values in m
func (p Pair) fill(m string) string {
	return strings.ReplaceAll(strings.ReplaceAll(m, "<A>", pairA), "<B>", pairB)
}

// Manifests gives back the pair's manifests with the values in them
func (p Pair) Manifests() (reported, captured string) { return p.fill(p.Reported), p.fill(p.Captured) }

// Report gives back both values as a customer reports them against the manifest reported, marked under key
func (p Pair) Report(key []byte) ([2]agentprotocol.ReportedValue, error) {
	var out [2]agentprotocol.ReportedValue
	reported, _ := p.Manifests()
	for i, keys := range p.Keys {
		body := reported
		// checking if the second is marked from a copy with the first blanked in it, if so the first is blanked there first
		if i == 1 && p.Prior {
			s := Snapshot(reported)
			if _, err := redact.BlankFound(s, out[:1], key); err != nil {
				return out, err
			}
			body = s.GetResources()[0].GetManifestJson()
		}
		v, err := Case{Name: p.Name, Keys: keys}.Report(body, key)
		if err != nil {
			return out, err
		}
		out[i] = v
	}
	return out, nil
}

// Check gives back what is wrong with r once both values were blanked: a value left, a count of fields other than the pair's, a value kept blanked, or a problem Problems finds
func (p Pair) Check(r *snapshotv1alpha1.Resource) []string {
	var out []string
	got := r.GetManifestJson()
	for _, v := range PairValues() {
		out = append(out, Problems(r, v)...)
	}
	if n := strings.Count(got, redact.Placeholder); n != p.Blanked {
		out = append(out, fmt.Sprintf("%d fields blanked, the pair is %d", n, p.Blanked))
	}
	for _, k := range p.Kept {
		if !strings.Contains(got, `"`+k+`"`) {
			out = append(out, k+" was blanked")
		}
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

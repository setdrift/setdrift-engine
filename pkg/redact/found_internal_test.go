// tests that blanking found values hashes each string of an object once, however many values are about it

package redact

import (
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that with many marked values about one object, each of its strings is hashed once a pass, not once a value
func TestFoundHashesOnce(t *testing.T) {
	key := []byte("acme-shop-fake-mark-key-32-bytes")
	const strs, rules = 200, 20
	var data []string
	for i := range strs {
		data = append(data, fmt.Sprintf(`"k%03d":"acme-value-%03d"`, i, i))
	}
	m := `{"data":{` + strings.Join(data, ",") + `}}`
	var values []agentprotocol.ReportedValue
	for i := range rules {
		keys := []string{"f:data", fmt.Sprintf("f:k%03d", i)}
		mark, ok := MarkReported(m, keys, key)
		if !ok {
			t.Fatal("not marked")
		}
		values = append(values, agentprotocol.ReportedValue{Kind: "ConfigMap", Namespace: "shop", Name: "web", Keys: keys, Mark: mark})
	}
	r := &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "web", ManifestJson: m}
	mk := newMarker(key)
	f, err := blankObject(r, values, mk)
	if err != nil || f.Fields != rules {
		t.Fatalf("blanked %d: %v", f.Fields, err)
	}
	// every string once, and the value each rule reaches checked once a round, two rounds
	if limit := strs + 2*rules; mk.values > limit {
		t.Errorf("%d value hashes for %d strings and %d values, at most %d", mk.values, strs, rules, limit)
	}
}

// check that a key of 16 bytes marks nothing and checks no mark, even one made and checked under that same key, so a short key never finds a value by a mark
func TestFoundShortKeySameOnBothSides(t *testing.T) {
	key := []byte("acme-shop-16-byt")
	if len(key) != 16 {
		t.Fatal("not 16 bytes")
	}
	val := "fake-acme-" + "pw1secret"
	reported := `{"data":{"PASSWORD":"` + val + `","color":"teal"}}`
	captured := `{"data":{"DB_PASS":"` + val + `","color":"teal"}}`
	keys := []string{"f:data", "f:PASSWORD"}
	if _, ok := MarkReported(reported, keys, key); ok {
		t.Error("a 16-byte key marked a value")
	}
	if _, ok := EmptyMark(key); ok {
		t.Error("a 16-byte key made an empty mark")
	}
	if MarkChecks(strings.Repeat("0", 64), key) {
		t.Error("a 16-byte key checked a mark")
	}
	// a mark made by hand under the same 16-byte key the blanking gets
	m := &marker{h: hmac.New(sha256.New, key)}
	mark := &agentprotocol.ReportedMark{Sum: m.sum(markValueDomain, val), Check: m.sum(markCheckDomain, "")}
	if MarkChecks(mark.Check, key) {
		t.Error("a 16-byte key checked its own mark")
	}
	r := &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "web", ManifestJson: captured}
	f, err := BlankObjectFound(r, []agentprotocol.ReportedValue{{Kind: "ConfigMap", Namespace: "shop", Name: "web", Keys: keys, Mark: mark}}, key)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Fallbacks) != 1 || f.Fallbacks[0].Reason != FallbackMarkUnverifiable || f.Fallbacks[0].Path != WholeObjectPath || strings.Contains(r.GetManifestJson(), val) {
		t.Errorf("a 16-byte mark was used: %+v %s", f.Fallbacks, r.GetManifestJson())
	}
}

// check that a value blanked already is marked by its anchors alone, the way the platform marks it again from a copy it blanked after the key changed, and with no anchor isnt marked
func TestMarkBlankedByAnchors(t *testing.T) {
	key := []byte("acme-shop-fake-mark-key-32-bytes")
	args := `{"args":["--password","` + Placeholder + `","--color","teal"]}`
	mark, ok := MarkReported(args, []string{"f:args", "i:1"}, key)
	if !ok || mark.Sum != "" || len(mark.Anchors) != 2 || mark.Anchors[1] == "" || !MarkChecks(mark.Check, key) {
		t.Fatalf("blanked arg: %+v %v", mark, ok)
	}
	if checkMark(mark, []string{"f:args", "i:1"}, newMarker(key)) != "" {
		t.Error("an anchors-only mark cant be used")
	}
	if _, ok := MarkReported(`{"data":{"PASSWORD":"`+Placeholder+`"}}`, []string{"f:data", "f:PASSWORD"}, key); ok {
		t.Error("a blanked value with no anchor was marked")
	}
	if MarkChecks(mark.Check, []byte("acme-shop-other-mark-key-32-byte")) {
		t.Error("another key checked the mark")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests that blanking found values hashes each string of an object once, however many values are about it

package redact

import (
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

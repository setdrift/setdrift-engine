// tests blanking the fields a customer reported as secrets, with fake values only

package redact_test

import (
	"encoding/json"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// fakeValue is an obviously fake credential, never a real one
const fakeValue = "fake-shop-db-password-0000"

func shopSnapshot() *snapshotv1alpha1.Snapshot {
	return &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{
		{ApiVersion: "apps/v1", Kind: "Deployment", Namespace: "shop", Name: "shop-web",
			ManifestJson: `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"shop-web","namespace":"shop"},"spec":{"replicas":3,"template":{"spec":{"containers":[{"env":[{"name":"MODE","value":"fast"},{"name":"DB_URL","value":"postgres://shop:` + fakeValue + `@db/shop?a=1&b=<2>"}],"image":"acme/shop:1.42","name":"web"}]}}}}`},
		{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "shop-config",
			ManifestJson: `{"apiVersion":"v1","binaryData":{"key.bin":"ZmFrZQ=="},"data":{"app.properties":"` + fakeValue + `","color":"blue"},"kind":"ConfigMap","metadata":{"name":"shop-config","namespace":"shop"}}`},
	}}
}

var envValue = agentprotocol.ReportedValue{Kind: "Deployment", Namespace: "shop", Name: "shop-web",
	Keys: []string{"f:spec", "f:template", "f:spec", "f:containers", "n:web", "f:env", "n:DB_URL", "f:value"},
	Path: "spec.template.spec.containers[web].env[DB_URL].value"}

var dottedKey = agentprotocol.ReportedValue{Kind: "ConfigMap", Namespace: "shop", Name: "shop-config",
	Keys: []string{"f:data", "f:app.properties"}, Path: `data["app.properties"]`}

func TestBlankReported(t *testing.T) {
	s := shopSnapshot()
	// sealing first, so each object records a hash like a stored snapshot does
	if _, err := snapshot.Seal(s, snapshot.Chain{Sequence: 1}); err != nil {
		t.Fatal(err)
	}
	n, err := redact.BlankReported(s, []agentprotocol.ReportedValue{envValue, dottedKey})
	if err != nil || n != 2 {
		t.Fatalf("blanked %d, err %v, want 2", n, err)
	}
	for _, r := range s.GetResources() {
		if strings.Contains(r.GetManifestJson(), fakeValue) {
			t.Fatalf("%s still holds the fake value", r.GetName())
		}
		if !strings.Contains(r.GetManifestJson(), redact.Placeholder) {
			t.Fatalf("%s has no placeholder", r.GetName())
		}
		if r.GetSha256() != snapshot.ObjectSHA256(r) {
			t.Fatalf("%s hash not recomputed", r.GetName())
		}
		if len(r.GetRedactions()) != 1 || r.GetRedactions()[0].GetReason() != snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE {
			t.Fatalf("%s redactions %v", r.GetName(), r.GetRedactions())
		}
	}
	// the rest of the manifest is kept byte for byte, numbers and unescaped characters included
	web := s.GetResources()[0].GetManifestJson()
	if !strings.Contains(web, `"replicas":3`) || !strings.Contains(web, `{"name":"MODE","value":"fast"}`) {
		t.Fatalf("other fields changed: %s", web)
	}
}

// the agent blanks a fresh capture and the platform blanks the stored copy: the same bytes and hash either way, so a diff across the redaction shows nothing
func TestBlankReportedSameBothSides(t *testing.T) {
	stored, fresh := shopSnapshot(), shopSnapshot()
	if _, err := snapshot.Seal(stored, snapshot.Chain{Sequence: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := redact.BlankReported(stored, []agentprotocol.ReportedValue{envValue}); err != nil {
		t.Fatal(err)
	}
	// the agent blanks before sealing, Seal then hashes the blanked manifest
	if _, err := redact.BlankReported(fresh, []agentprotocol.ReportedValue{envValue}); err != nil {
		t.Fatal(err)
	}
	if _, err := snapshot.Seal(fresh, snapshot.Chain{Sequence: 2}); err != nil {
		t.Fatal(err)
	}
	a, b := stored.GetResources()[0], fresh.GetResources()[0]
	if a.GetManifestJson() != b.GetManifestJson() || a.GetSha256() != b.GetSha256() {
		t.Fatalf("stored and fresh differ:\n%s\n%s", a.GetManifestJson(), b.GetManifestJson())
	}
	// blanking again changes nothing and records nothing more
	n, err := redact.BlankReported(stored, []agentprotocol.ReportedValue{envValue})
	if err != nil || n != 0 || len(a.GetRedactions()) != 1 {
		t.Fatalf("second blank: n %d, err %v, redactions %d", n, err, len(a.GetRedactions()))
	}
}

func TestBlankReportedBinaryData(t *testing.T) {
	s := shopSnapshot()
	v := agentprotocol.ReportedValue{Kind: "ConfigMap", Namespace: "shop", Name: "shop-config", Keys: []string{"f:binaryData", "f:key.bin"}, Path: `binaryData["key.bin"]`}
	if n, err := redact.BlankReported(s, []agentprotocol.ReportedValue{v}); err != nil || n != 1 {
		t.Fatalf("n %d err %v", n, err)
	}
	if !strings.Contains(s.GetResources()[1].GetManifestJson(), `"key.bin":"U0VURFJJRlRfUkVEQUNURUQ="`) {
		t.Fatalf("binaryData not blanked as base64: %s", s.GetResources()[1].GetManifestJson())
	}
}

func TestBlankReportedMisses(t *testing.T) {
	for name, v := range map[string]agentprotocol.ReportedValue{
		"other object":   {Kind: "Deployment", Namespace: "shop", Name: "shop-api", Keys: envValue.Keys},
		"no such field":  {Kind: "Deployment", Namespace: "shop", Name: "shop-web", Keys: []string{"f:spec", "f:paused"}},
		"no such item":   {Kind: "Deployment", Namespace: "shop", Name: "shop-web", Keys: []string{"f:spec", "f:template", "f:spec", "f:containers", "n:api", "f:image"}},
		"index past end": {Kind: "Deployment", Namespace: "shop", Name: "shop-web", Keys: []string{"f:spec", "f:template", "f:spec", "f:containers", "i:3", "f:image"}},
		"bad step":       {Kind: "Deployment", Namespace: "shop", Name: "shop-web", Keys: []string{"spec"}},
	} {
		s := shopSnapshot()
		before := s.GetResources()[0].GetManifestJson()
		n, err := redact.BlankReported(s, []agentprotocol.ReportedValue{v})
		if err != nil || n != 0 || s.GetResources()[0].GetManifestJson() != before {
			t.Errorf("%s: n %d err %v", name, n, err)
		}
	}
}

// a core ConfigMap and a CRD kind named ConfigMap, with one name and the same field
func groupSnapshot() *snapshotv1alpha1.Snapshot {
	return &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{
		{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "shop-config",
			ManifestJson: `{"apiVersion":"v1","data":{"app.properties":"` + fakeValue + `"},"kind":"ConfigMap","metadata":{"name":"shop-config","namespace":"shop"}}`},
		{ApiVersion: "shop.acme.io/v1", Kind: "ConfigMap", Namespace: "shop", Name: "shop-config",
			ManifestJson: `{"apiVersion":"shop.acme.io/v1","data":{"app.properties":"` + fakeValue + `"},"kind":"ConfigMap","metadata":{"name":"shop-config","namespace":"shop"}}`},
	}}
}

func TestBlankReportedGroup(t *testing.T) {
	core, custom := "", "shop.acme.io"
	for name, c := range map[string]struct {
		group *string
		want  []bool
	}{
		"no group":    {nil, []bool{true, true}},
		"core group":  {&core, []bool{true, false}},
		"CRD group":   {&custom, []bool{false, true}},
		"other group": {ptr("apps"), []bool{false, false}},
	} {
		s := groupSnapshot()
		v := dottedKey
		v.Group = c.group
		if _, err := redact.BlankReported(s, []agentprotocol.ReportedValue{v}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for i, r := range s.GetResources() {
			if got := !strings.Contains(r.GetManifestJson(), fakeValue); got != c.want[i] {
				t.Errorf("%s: %s blanked %v, want %v", name, r.GetApiVersion(), got, c.want[i])
			}
		}
	}
}

func ptr(s string) *string { return &s }

func TestReportedValueGroupJSON(t *testing.T) {
	// an ingest without groups leaves the field out, so it matches every group
	var v agentprotocol.ReportedValue
	if err := json.Unmarshal([]byte(`{"kind":"ConfigMap","namespace":"shop","name":"shop-config","keys":["f:data"],"path":"data"}`), &v); err != nil || v.Group != nil {
		t.Fatalf("no group: %v %v", v.Group, err)
	}
	// the core group is sent as empty, which is a group, not a missing one
	if err := json.Unmarshal([]byte(`{"group":"","kind":"ConfigMap"}`), &v); err != nil || v.Group == nil || *v.Group != "" {
		t.Fatalf("core group: %v %v", v.Group, err)
	}
	// a value without a group is sent without the field, as before
	b, err := json.Marshal(dottedKey)
	if err != nil || strings.Contains(string(b), "group") {
		t.Fatalf("marshal %s %v", b, err)
	}
}

func TestAPIGroup(t *testing.T) {
	for in, want := range map[string]string{"v1": "", "apps/v1": "apps", "shop.acme.io/v1beta1": "shop.acme.io", "": ""} {
		if got := redact.APIGroup(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestValidReportedKeys(t *testing.T) {
	for keys, want := range map[string]bool{
		"f:data|f:a.b": true,
		"n:web|i:0":    true,
		"":             false,
		"f:":           false,
		"x:data":       false,
		"i:-1":         false,
		"i:01":         false,
		"i:1e3":        false,
		"f:data|data":  false,
	} {
		var ks []string
		if keys != "" {
			ks = strings.Split(keys, "|")
		}
		if got := redact.ValidReportedKeys(ks); got != want {
			t.Errorf("%q: got %v", keys, got)
		}
	}
	if redact.ValidReportedKeys(make([]string, redact.MaxReportedKeys+1)) {
		t.Error("too many steps passed")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

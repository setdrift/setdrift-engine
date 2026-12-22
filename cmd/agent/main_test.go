// tests the checks on the agent's flags

package main

import (
	"testing"

	"setdrift.io/setdrift-engine/pkg/collect"
)

// check that the default reads Secrets as every release so far did, and the limit flags are checked
func TestLimits(t *testing.T) {
	l, err := limits(options{secrets: string(defaultSecrets), configMaps: "values"})
	if err != nil || l.Secrets != collect.SecretValues || l.ConfigMaps != collect.ConfigMapValues || !l.NoHelmDecode {
		t.Fatalf("the default limits are %+v, %v", l, err)
	}
	l, err = limits(options{secrets: "none", configMaps: "keys", excludeNamespaces: []string{"vault", "vault"}, excludeKinds: []string{"Certificate.cert-manager.io"}})
	if err != nil || l.Secrets != collect.SecretNone || l.ConfigMaps != collect.ConfigMapKeys || len(l.ExcludeNamespaces) != 1 || len(l.ExcludeKinds) != 1 {
		t.Fatalf("limits are %+v, %v", l, err)
	}
	for _, bad := range []options{{secrets: "off", configMaps: "values"}, {secrets: "keys", configMaps: "values"}, {secrets: "none", configMaps: "none"},
		{secrets: "none", configMaps: "values", excludeNamespaces: []string{"Vault"}}, {secrets: "none", configMaps: "values", excludeKinds: []string{"9x"}}} {
		if _, err := limits(bad); err == nil {
			t.Errorf("%+v was taken", bad)
		}
	}
}

// check that --ingest-url takes only an https:// base URL with a host and no user or password
func TestCheckIngestURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://ingest.acme.com/":                  true,
		"https://ingest.acme.com:8443":              true,
		"http://ingest.acme.com":                    false,
		"https://":                                  false,
		"https://agent:" + "x" + "@ingest.acme.com": false,
		"https://ingest.acme.com/?a=b":              false,
	} {
		got, err := checkIngestURL(raw)
		if (err == nil) != ok {
			t.Errorf("%q: %v, want ok %v", raw, err, ok)
		}
		if ok && got[len(got)-1] == '/' {
			t.Errorf("%q gave %q, with a trailing slash", raw, got)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

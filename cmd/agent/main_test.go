// tests the checks on the agent's flags

package main

import (
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/pkg/collect"
)

// check that the agent never reads Secrets, whatever the flags, and the limit flags are checked
func TestLimits(t *testing.T) {
	l, err := limits(options{configMaps: "values"})
	if err != nil || !l.NoSecrets || l.ConfigMaps != collect.ConfigMapValues || !l.NoHelmDecode {
		t.Fatalf("the default limits are %+v, %v", l, err)
	}
	l, err = limits(options{configMaps: "keys", excludeNamespaces: []string{"vault", "vault"}, excludeKinds: []string{"Certificate.cert-manager.io"}})
	if err != nil || !l.NoSecrets || l.ConfigMaps != collect.ConfigMapKeys || len(l.ExcludeNamespaces) != 1 || len(l.ExcludeKinds) != 1 {
		t.Fatalf("limits are %+v, %v", l, err)
	}
	for _, bad := range []options{{configMaps: "none"},
		{configMaps: "values", excludeNamespaces: []string{"Vault"}}, {configMaps: "values", excludeKinds: []string{"9x"}}} {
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

// check that --cloud needs a provider, is refused for a collector, and allows only the agent's own S3 path
func TestCloudReader(t *testing.T) {
	for _, c := range []struct {
		name string
		o    options
		err  string
	}{
		{name: "off", o: options{}},
		{name: "no provider", o: options{cloud: true, cloudTimeout: time.Minute}, err: "--cloud-provider aws, azure or gcp"},
		{name: "collector", o: options{cloud: true, cloudProvider: "aws", destination: "gate", cloudTimeout: time.Minute}, err: "Guarded install"},
		{name: "no timeout", o: options{cloud: true, cloudProvider: "aws"}, err: "--cloud-timeout"},
		{name: "aws to s3", o: options{cloud: true, cloudProvider: "aws", destination: "s3", cloudTimeout: time.Minute}},
	} {
		c.o.s3.Bucket, c.o.s3.Prefix = "acme-snapshots", "clusters/shop"
		r, err := cloudReader(c.o, nil)
		switch {
		case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
			t.Errorf("%s: got %v, want %q", c.name, err, c.err)
		case c.err == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.name == "off" && r != nil:
			t.Errorf("off gave a reader")
		case c.name == "aws to s3" && r.S3.Bucket != "acme-snapshots":
			t.Errorf("the S3 allowlist is %+v", r.S3)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

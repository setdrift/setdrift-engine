package main

import (
	"testing"

	"setdrift.io/setdrift-engine/internal/rawerr"
)

// check main.go never prints or logs an error as it is, each goes through redact.Scrub or errclass.Replace, so what an API server, a webhook or the network sent never reaches stdout, stderr or the logs
func TestMainPrintsNoRawError(t *testing.T) {
	// invoking rawerr.Find, its defined in internal/rawerr/rawerr.go
	found, err := rawerr.Find("main.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range found {
		t.Errorf("an error printed as it is: %s", f)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

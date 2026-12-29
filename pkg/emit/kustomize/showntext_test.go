package kustomize

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that shownText replaces a credential in a cluster's error, alone, quoted or after a key, and keeps the rest
func TestShownText(t *testing.T) {
	// fake values, put together so no scanner reads them as real ones
	token, key := "ghp_"+"A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q7r8", "AKIA"+"QX4TZ7NMB2LK9WPD"
	got := shownText(`conversion webhook failed: token=` + token + ` key "` + key + `", ok`)
	if strings.Contains(got, token) || strings.Contains(got, key) || strings.Count(got, redact.Placeholder) != 2 || !strings.HasPrefix(got, "conversion webhook failed:") {
		t.Errorf("shownText = %q", got)
	}
}

// check that shownText replaces the value after a key that holds a credential, however its written, a JSON field, a header, a data key or a flag
// word by word, each of these got through, the key and the value are two words, or the value reads as nothing on its own
func TestShownTextAfterKeys(t *testing.T) {
	// made-up values, the base64 one put together so no scanner reads it as a real one
	b64 := "bWFkZS11" + "cC12YWx1ZQ=="
	for msg, leak := range map[string]string{
		`webhook said {"password": "hunter2-x"} is invalid`:         "hunter2-x",
		`webhook sent Authorization: Bearer x-made-up-1 and failed`: "x-made-up-1",
		"denied data.key=" + b64 + " in the request":                b64,
		`exec failed: tool --password made-up-2 --verbose`:          "made-up-2",
		`exec failed: tool --password=made-up-3`:                    "made-up-3",
		`got passwd: made-up-4, token='made-up-5' apiKey=made-up-6`: "made-up-4 made-up-5 made-up-6",
		`retry with secret=made-up-7; authorization="made-up-8"`:    "made-up-7 made-up-8",
		`the header was Bearer made-up-9`:                           "made-up-9",
	} {
		got := shownText(msg)
		for _, l := range strings.Fields(leak) {
			if strings.Contains(got, l) {
				t.Errorf("shownText(%q) = %q, has %q", msg, got, l)
			}
		}
		if !strings.Contains(got, redact.Placeholder) {
			t.Errorf("shownText(%q) = %q, no placeholder", msg, got)
		}
	}
	// checking words that only look like the keys are kept
	for _, msg := range []string{"Secrets weren't listed in 2 namespaces: shop, web", "may not list 2 types: secrets, configmaps", "kube-secret store ok", "tokens=3 and basic auth"} {
		if got := shownText(msg); got != msg {
			t.Errorf("shownText(%q) = %q, want it kept", msg, got)
		}
	}
}

// check that a finding is shown as finding.Safe words it, on the terminal as in README.md, so a cluster's error text never reaches either
func TestListedShowsSafeWording(t *testing.T) {
	var o Overview
	o.listed(&snapshotv1alpha1.Finding{Code: "LIST_FAILED", Message: `acme.io/v1, Resource=widgets: conversion webhook failed: {"password": "hunter2-x"}`}, "")
	o.listed(&snapshotv1alpha1.Finding{Code: "SOMETHING_NEW", Message: `exec said Authorization: Bearer made-up-1`}, "ConfigMap shop/settings")
	if len(o.Incomplete) != 1 || o.Incomplete[0] != "acme.io/v1, Resource=widgets couldn't be listed (webhook failed) (LIST_FAILED)" {
		t.Errorf("Incomplete = %q", o.Incomplete)
	}
	if len(o.Warnings) != 1 || o.Warnings[0] != "ConfigMap shop/settings: exec said Authorization: Bearer "+redact.Placeholder+" (SOMETHING_NEW)" {
		t.Errorf("Warnings = %q", o.Warnings)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

package kustomize

import (
	"strings"
	"testing"
)

// check each webhook service gets a wait for its endpoints to exist before the wait for an address
// a wait on endpoints that aren't there yet fails at once, so the order matters
func TestWebhookStepsWaitForCreate(t *testing.T) {
	p := &playbook{}
	webhookSteps(p, []string{"external-secrets/external-secrets-webhook", "external-secrets/external-secrets-webhook"})
	got := string(p.render())
	create := `kubectl --context "$DST" -n external-secrets wait --for=create endpoints/external-secrets-webhook --timeout=300s`
	address := `kubectl --context "$DST" -n external-secrets wait --for=jsonpath='{.subsets[0].addresses[0].ip}' endpoints/external-secrets-webhook --timeout=300s`
	i, j := strings.Index(got, create), strings.Index(got, address)
	if i < 0 || j < 0 || i > j {
		t.Fatalf("want the create wait, then the address wait, once each, got:\n%s", got)
	}
	// the repeated service is waited for once
	if strings.Count(got, "--for=create") != 1 {
		t.Errorf("want one create wait for the repeated service, got:\n%s", got)
	}
	// the reader with an older kubectl is told what to do instead
	note := "The first wait needs kubectl 1.31 or later. With an older kubectl, skip it\nand run the second again until it stops saying `NotFound`."
	if k := strings.Index(got, note); k < j {
		t.Errorf("want the kubectl 1.31 note after the waits, got:\n%s", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests that Config Sync's commit in a target profile is kept, and only there and only as a commit

package redact

import (
	"strings"
	"testing"
)

// check that Values keeps configmanagement.gke.io/token in a Service's set in a target profile when its a Git commit, and judges every near miss as before
func TestProfileSyncToken(t *testing.T) {
	const commit = "4f1c2a9e7b3d5c8a0e6f2b4d9c1a7e3f5b8d0c2a"
	// profile builds a profile's objects part with one object, its key, the part of it the setting is in and the setting
	profile := func(object, part, key, value string) map[string]any {
		return map[string]any{"objects": map[string]any{object: map[string]any{part: map[string]any{key: value}}}}
	}
	svc := "Service/monitoring/prometheus-acm"
	for _, tc := range []struct {
		name string
		v    map[string]any
		kept bool
	}{
		{"a commit in a Service's set", profile(svc, "set", syncTokenSetting, commit), true},
		{"39 hex digits", profile(svc, "set", syncTokenSetting, commit[:39]), false},
		{"41 hex digits", profile(svc, "set", syncTokenSetting, commit+"a"), false},
		{"64 hex digits", profile(svc, "set", syncTokenSetting, commit+commit[:24]), false},
		{"upper-case hex", profile(svc, "set", syncTokenSetting, strings.ToUpper(commit)), false},
		{"one upper-case digit", profile(svc, "set", syncTokenSetting, "F"+commit[1:]), false},
		{"a letter past f", profile(svc, "set", syncTokenSetting, "g"+commit[1:]), false},
		{"a password", profile(svc, "set", syncTokenSetting, "hunter2-Xk9vQ2mPz7"), false},
		{"another key with token", profile(svc, "set", "metadata.annotations.configsync.gke.io/token", commit), false},
		{"the annotation without its path", profile(svc, "set", "configmanagement.gke.io/token", commit), false},
		{"an Ingress's set", profile("Ingress/monitoring/prometheus-acm", "set", syncTokenSetting, commit), false},
		{"a cluster-scoped object's set", profile("Service/prometheus-acm", "set", syncTokenSetting, commit), false},
		{"another part of the object", profile(svc, "keep", syncTokenSetting, commit), false},
		{"outside objects", map[string]any{"target": map[string]any{svc: map[string]any{"set": map[string]any{syncTokenSetting: commit}}}}, false},
		{"one level deeper", map[string]any{"objects": map[string]any{svc: map[string]any{"set": map[string]any{"extra": map[string]any{syncTokenSetting: commit}}}}}, false},
		{"at the top", map[string]any{syncTokenSetting: commit}, false},
		{"the live annotation", map[string]any{"metadata": map[string]any{"annotations": map[string]any{"configmanagement.gke.io/token": commit}}}, false},
	} {
		_, paths := Values(tc.v)
		if kept := len(paths) == 0; kept != tc.kept {
			t.Errorf("%s: kept %v, want %v, redacted %v", tc.name, kept, tc.kept, paths)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

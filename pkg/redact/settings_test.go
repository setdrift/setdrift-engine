// tests that Config Sync's commit in a target profile is kept, and only there and only as a commit

package redact

import (
	"strings"
	"testing"
)

const syncCommit = "4f1c2a9e7b3d5c8a0e6f2b4d9c1a7e3f5b8d0c2a"

// syncSet gives back a Service's set as target-profile writes it for an object Config Sync synced, with the token given
func syncSet(token string) map[string]any {
	return map[string]any{
		syncTokenSetting:      token,
		syncResourceIDSetting: "_service_monitoring_prometheus-acm",
		syncGitContextSetting: `{"repo":"https://github.com/acme/shop","branch":"main","rev":"HEAD"}`,
		syncManagerSetting:    ":root",
	}
}

// check that ProfileValues keeps configmanagement.gke.io/token in a Service's set in a target profile when its a Git commit beside Config Sync's annotations, and judges every near miss as before
func TestProfileSyncToken(t *testing.T) {
	// profile builds a profile's objects part with one object, its key, the part of it the set is in and the set
	profile := func(object, part string, set map[string]any) map[string]any {
		return map[string]any{"objects": map[string]any{object: map[string]any{part: set}}}
	}
	svc := "Service/monitoring/prometheus-acm"
	// without gives back the set with the keys given taken out
	without := func(set map[string]any, keys ...string) map[string]any {
		for _, k := range keys {
			delete(set, k)
		}
		return set
	}
	// with gives back the set with a key set to a value
	with := func(set map[string]any, k string, v any) map[string]any {
		set[k] = v
		return set
	}
	for _, tc := range []struct {
		name string
		v    map[string]any
		kept bool
	}{
		{"a commit in a Service's set", profile(svc, "set", syncSet(syncCommit)), true},
		{"with only the Git context beside it", profile(svc, "set", without(syncSet(syncCommit), syncManagerSetting)), true},
		{"with only the manager beside it", profile(svc, "set", without(syncSet(syncCommit), syncGitContextSetting)), true},
		{"39 hex digits", profile(svc, "set", syncSet(syncCommit[:39])), false},
		{"41 hex digits", profile(svc, "set", syncSet(syncCommit+"a")), false},
		{"64 hex digits", profile(svc, "set", syncSet(syncCommit+syncCommit[:24])), false},
		{"upper-case hex", profile(svc, "set", syncSet(strings.ToUpper(syncCommit))), false},
		{"one upper-case digit", profile(svc, "set", syncSet("F"+syncCommit[1:])), false},
		{"a letter past f", profile(svc, "set", syncSet("g"+syncCommit[1:])), false},
		{"a password", profile(svc, "set", syncSet("hunter2-Xk9vQ2mPz7")), false},
		{"no siblings", profile(svc, "set", map[string]any{syncTokenSetting: syncCommit}), false},
		{"no resource ID", profile(svc, "set", without(syncSet(syncCommit), syncResourceIDSetting)), false},
		{"another Service's resource ID", profile(svc, "set", with(syncSet(syncCommit), syncResourceIDSetting, "_service_monitoring_web")), false},
		{"a resource ID thats not a string", profile(svc, "set", with(syncSet(syncCommit), syncResourceIDSetting, 1)), false},
		{"neither Git context nor manager", profile(svc, "set", without(syncSet(syncCommit), syncGitContextSetting, syncManagerSetting)), false},
		{"another key with token", profile(svc, "set", map[string]any{"metadata.annotations.configsync.gke.io/token": syncCommit, syncResourceIDSetting: "_service_monitoring_prometheus-acm", syncManagerSetting: ":root"}), false},
		{"an Ingress's set", profile("Ingress/monitoring/prometheus-acm", "set", syncSet(syncCommit)), false},
		{"a cluster-scoped object's set", profile("Service/prometheus-acm", "set", syncSet(syncCommit)), false},
		{"a dot in the Service's key", profile("Service/monitoring/prometheus-acm.set", "set", syncSet(syncCommit)), false},
		{"another part of the object", profile(svc, "keep", syncSet(syncCommit)), false},
		{"objects and the Service in one key", map[string]any{"objects.Service/monitoring/prometheus-acm": map[string]any{"set": syncSet(syncCommit)}}, false},
		{"the Service and set in one key", map[string]any{"objects": map[string]any{"Service/monitoring/prometheus-acm.set": syncSet(syncCommit)}}, false},
		{"the whole path in one key", map[string]any{"objects.Service/monitoring/prometheus-acm.set": syncSet(syncCommit)}, false},
		{"outside objects", map[string]any{"target": map[string]any{svc: map[string]any{"set": syncSet(syncCommit)}}}, false},
		{"one level deeper", map[string]any{"objects": map[string]any{svc: map[string]any{"set": map[string]any{"extra": syncSet(syncCommit)}}}}, false},
		{"objects one level deeper", map[string]any{"spec": profile(svc, "set", syncSet(syncCommit))}, false},
		{"at the top", syncSet(syncCommit), false},
		{"the live annotation", map[string]any{"metadata": map[string]any{"annotations": map[string]any{"configmanagement.gke.io/token": syncCommit}}}, false},
	} {
		out, paths := ProfileValues(tc.v)
		if kept := len(paths) == 0; kept != tc.kept {
			t.Errorf("%s: kept %v, want %v, redacted %v", tc.name, kept, tc.kept, paths)
		}
		// checking that a kept commit is put back where it was
		if tc.kept {
			set := out.(map[string]any)["objects"].(map[string]any)[svc].(map[string]any)["set"].(map[string]any)
			if set[syncTokenSetting] != syncCommit {
				t.Errorf("%s: token %v, want the commit back", tc.name, set[syncTokenSetting])
			}
		}
	}
}

// check that Values and FieldValue, which see live objects and fields, never keep the commit, even in the shape a target profile keeps it in
func TestSyncTokenOnlyInProfiles(t *testing.T) {
	shape := func() map[string]any {
		return map[string]any{"objects": map[string]any{"Service/monitoring/prometheus-acm": map[string]any{"set": syncSet(syncCommit)}}}
	}
	if _, paths := Values(shape()); len(paths) != 1 || !strings.Contains(paths[0], "set.") {
		t.Errorf("Values redacted %v, want the token alone", paths)
	}
	out := FieldValue("spec", shape())
	set := out.(map[string]any)["objects"].(map[string]any)["Service/monitoring/prometheus-acm"].(map[string]any)["set"].(map[string]any)
	if set[syncTokenSetting] == syncCommit {
		t.Errorf("FieldValue kept the commit")
	}
	if FieldValue("metadata.annotations.configmanagement.gke.io/token", syncCommit) == any(syncCommit) {
		t.Errorf("FieldValue kept the live annotation")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests which redacted values the export can move into a Secret, and the finding that says so

package redact_test

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// check that env values and command or args items of a Pod spec can move, and anything else cant
func TestMovable(t *testing.T) {
	for _, c := range []struct {
		group, kind, path string
		want              bool
	}{
		{"apps", "Deployment", "spec.template.spec.containers[api].env[DB_PASSWORD].value", true},
		{"apps", "StatefulSet", "spec.template.spec.initContainers[setup].args[3]", true},
		{"batch", "CronJob", "spec.jobTemplate.spec.template.spec.containers[job].command[1]", true},
		{"", "Pod", "spec.containers[api].env[TOKEN].value", true},
		// a probe header, an annotation, a ConfigMap key and a Pod spec where the kind has none
		{"apps", "Deployment", "spec.template.spec.containers[api].livenessProbe.httpGet.httpHeaders[Authorization].value", false},
		{"apps", "Deployment", "metadata.annotations.note", false},
		{"", "ConfigMap", "data.application.properties", false},
		{"", "Pod", "spec.template.spec.containers[api].env[TOKEN].value", false},
		// an env var whose name cant be a Secret key moves too, the export gives it a valid key
		{"apps", "Deployment", "spec.template.spec.containers[api].env[DB:PASS].value", true},
	} {
		// invoking Movable, its defined in moved.go
		if _, got := redact.Movable(c.group, c.kind, c.path); got != c.want {
			t.Errorf("Movable(%s %s, %s) = %v, want %v", c.group, c.kind, c.path, got, c.want)
		}
	}
}

// check that a long workload name gives a Secret name within the limit
func TestMovedSecretName(t *testing.T) {
	// checking the usual form
	if got := redact.MovedSecretName("Deployment", "api"); got != "api-deployment-secrets" {
		t.Errorf("MovedSecretName = %q", got)
	}
	// checking a name at the limit is cut
	if got := redact.MovedSecretName("StatefulSet", strings.Repeat("a", 253)); len(got) > 253 || !strings.HasSuffix(got, "-statefulset-secrets") {
		t.Errorf("MovedSecretName(long) = %q (%d)", got, len(got))
	}
}

// check that a probe's Cookie header isnt redacted, an Authorization header still is, and the finding says which Secret a movable value goes to
func TestProbeHeadersAndMovedFinding(t *testing.T) {
	// a frontend whose readiness probe sends a fixed cookie, like online boutique's
	o := process(t, `{
	  "apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": "frontend", "namespace": "shop"},
	  "spec": {"template": {"spec": {"containers": [{"name": "server", "image": "app:1",
	    "readinessProbe": {"httpGet": {"path": "/", "port": 8080, "httpHeaders": [{"name": "Cookie", "value": "shop_session-id=x-readiness-probe"}]}}
	  }]}}}}`)
	// checking nothing was redacted
	if len(o.Redactions) != 0 || len(o.Findings) != 0 {
		t.Errorf("Cookie header redacted: %v, %v", paths(o), o.Findings)
	}
	// a Deployment whose probe sends a password, which no Secret reference can replace
	o = process(t, `{
	  "apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": "admin", "namespace": "shop"},
	  "spec": {"template": {"spec": {"containers": [{"name": "server", "image": "app:1",
	    "env": [{"name": "DB_PASSWORD", "value": "hunter2hunter2"}],
	    "livenessProbe": {"httpGet": {"path": "/", "port": 8080, "httpHeaders": [{"name": "Authorization", "value": "Basic aHVudGVyOmh1bnRlcjJodW50ZXIy"}]}}
	  }]}}}}`)
	// checking the header is redacted and the finding says the resource is kept out
	if len(o.Findings) != 1 || !strings.Contains(o.Findings[0].Message, "kept out of the applied manifests") {
		t.Errorf("Authorization header: %v, %v", paths(o), o.Findings)
	}
	// an api Deployment with only an env password, which moves
	o = process(t, `{
	  "apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": "api", "namespace": "shop"},
	  "spec": {"template": {"spec": {"containers": [{"name": "api", "image": "app:1",
	    "env": [{"name": "DB_PASSWORD", "value": "hunter2hunter2"}]}]}}}}`)
	// checking the finding is a warning naming the Secret to create, and never the value
	if len(o.Findings) != 1 || o.Findings[0].Severity.String() != "SEVERITY_WARNING" ||
		!strings.Contains(o.Findings[0].Message, "reads it from the Secret api-deployment-secrets") || strings.Contains(o.Findings[0].Message, "hunter2") {
		t.Errorf("moved finding: %v", o.Findings)
	}
}

// check that a value using $(VAR) or $$ is marked, an env value, an args item and one with $$, so the export keeps the workload in place, and a value without either isnt
func TestMovedExpands(t *testing.T) {
	for _, c := range []struct {
		name, container string
		want            bool
	}{
		{"env value", `"env": [{"name": "DB_HOST", "value": "db"}, {"name": "DATABASE_URL", "value": "postgres://app:hunter2hunter2@$(DB_HOST):5432/app"}]`, true},
		{"args item", `"env": [{"name": "DB_HOST", "value": "db"}], "args": ["--db-password", "hunter2hunter2$(DB_HOST)"]`, true},
		{"dollar escape", `"env": [{"name": "DB_PASSWORD", "value": "hunter2$$hunter2"}]`, true},
		{"plain", `"env": [{"name": "DB_PASSWORD", "value": "hunter2hunter2"}]`, false},
	} {
		o := process(t, `{
		  "apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": "api", "namespace": "shop"},
		  "spec": {"template": {"spec": {"containers": [{"name": "api", "image": "app:1", `+c.container+`}]}}}}`)
		var marked int
		// counting the redactions marked as using $(VAR) or $$
		for _, r := range o.Redactions {
			// checking if its marked
			if r.Expands {
				marked++
			}
		}
		// checking one value was redacted, marked when it should be, and the finding says if it moves, never with the value
		moved := len(o.Findings) == 1 && strings.Contains(o.Findings[0].Message, "reads it from the Secret")
		if len(o.Redactions) != 1 || (marked == 1) != c.want || moved == c.want || strings.Contains(o.Findings[0].Message, "hunter2") {
			t.Errorf("%s: %v, %v", c.name, paths(o), o.Findings)
		}
		// checking the finding says why a marked value stays, $(VAR) or $$ as the value used
		dollarOnly := c.name == "dollar escape"
		if c.want && (strings.Contains(o.Findings[0].Message, "$(VAR), which") == dollarOnly || strings.Contains(o.Findings[0].Message, "single $ for each $$") != dollarOnly) {
			t.Errorf("%s: finding = %v", c.name, o.Findings)
		}
	}
}

// check that a workload kept for a value using $(VAR) and for a value no Secret reference can replace names both reasons
func TestMovedExpandsAndUnmovable(t *testing.T) {
	o := process(t, `{
	  "apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": "admin", "namespace": "shop"},
	  "spec": {"template": {"spec": {"containers": [{"name": "server", "image": "app:1",
	    "env": [{"name": "DB_HOST", "value": "db"}, {"name": "DATABASE_URL", "value": "postgres://app:hunter2hunter2@$(DB_HOST):5432/app"}],
	    "livenessProbe": {"httpGet": {"path": "/", "port": 8080, "httpHeaders": [{"name": "Authorization", "value": "Basic aHVudGVyOmh1bnRlcjJodW50ZXIy"}]}}
	  }]}}}}`)
	// checking one finding names the $(VAR) value and the field no Secret reference can replace, never the value
	if len(o.Findings) != 1 {
		t.Fatalf("findings = %v", o.Findings)
	}
	msg := o.Findings[0].Message
	for _, want := range []string{"$(VAR), which", "a field the export can't read from a Secret", "kept out of the applied manifests"} {
		if !strings.Contains(msg, want) {
			t.Errorf("finding lacks %q: %s", want, msg)
		}
	}
	if strings.Contains(msg, "hunter2") || strings.Contains(msg, "single $ for each $$") {
		t.Errorf("finding = %s", msg)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests that a list item name or map key that looks like a secret is never shown in a path or finding, and ordinary names still are

package redact_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/racebuild"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
)

// made-up values, the AWS documentation's example key and a random-looking token
const (
	awsExample = "AKIAIOSFODNN7EXAMPLE"
	randomName = "Zq8xT2vLm9Rk4Wc7Np3Hb6Yd"
)

// check that ordinary names are kept and secret-looking ones get the fixed stand-in, which holds nothing derived from them
func TestLabel(t *testing.T) {
	// going through names that must stay readable
	for _, name := range []string{"web", "DB_PASSWORD", "spec", "kubectl.kubernetes.io/last-applied-configuration", "shop-api-6d4cf56db6", "AmazonEKSWorkerNodePolicy", redact.Placeholder} {
		if got := redact.Label(name); got != name {
			t.Errorf("Label(%q) = %q, want it kept", name, got)
		}
	}
	// going through names that look like secrets, each gives the same fixed stand-in
	for _, name := range []string{awsExample, randomName, "x-" + randomName} {
		if got := redact.Label(name); got != "redacted-key" {
			t.Errorf("Label(secret) = %q", got)
		}
	}
}

// check that a Labeler numbers different secret-looking names in the order seen, and gives one name the same stand-in each time
func TestLabeler(t *testing.T) {
	var l redact.Labeler
	got := []string{l.Label(randomName), l.Label("web"), l.Label(awsExample), l.Label(randomName)}
	if strings.Join(got, " ") != "redacted-key web redacted-key-2 redacted-key" {
		t.Errorf("Labeler = %v", got)
	}
}

// check that SiblingLabels numbers the secret-looking names in sorted order, whatever order theyre given in
func TestSiblingLabels(t *testing.T) {
	got := redact.SiblingLabels([]string{randomName, "mode", awsExample, randomName})
	// AKIA sorts before Zq8x
	if len(got) != 2 || got[awsExample] != "redacted-key" || got[randomName] != "redacted-key-2" {
		t.Errorf("SiblingLabels = %v", got)
	}
}

// check that PairLabels numbers side B's secret-looking names as SiblingLabels does, and the ones only side A has after them
func TestPairLabels(t *testing.T) {
	// AKIA sorts first but only side A has it
	got := redact.PairLabels([]string{awsExample, "mode"}, []string{randomName, "mode"})
	want := map[string]string{randomName: "redacted-key", awsExample: "redacted-key-2"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("PairLabels = %v, want %v", got, want)
	}
	// checking side B alone gives what SiblingLabels gives
	if got, want := redact.PairLabels(nil, []string{randomName, awsExample}), redact.SiblingLabels([]string{randomName, awsExample}); !reflect.DeepEqual(got, want) {
		t.Errorf("PairLabels(nil, b) = %v, want %v", got, want)
	}
}

// check that SafePath replaces only the parts that look like secrets, and two different ones in a path dont look the same
func TestSafePath(t *testing.T) {
	for in, want := range map[string]string{
		"spec.template.spec.containers[web].env[DB_PASSWORD].value": "spec.template.spec.containers[web].env[DB_PASSWORD].value",
		"data.tls.crt":       "data.tls.crt",
		"data." + awsExample: "data.redacted-key",
		`metadata.annotations["shop.io/` + randomName + `"]`:          `metadata.annotations["shop.io/redacted-key"]`,
		"spec.containers[" + randomName + "].env[" + awsExample + "]": "spec.containers[redacted-key].env[redacted-key-2]",
		"spec.containers[" + randomName + "].env[" + randomName + "]": "spec.containers[redacted-key].env[redacted-key]",
	} {
		if got := redact.SafePath(in); got != want {
			t.Errorf("SafePath(%q) = %q, want %q", in, got, want)
		}
	}
}

// keysWithSecrets are map keys that hold a made-up credential between dots and slashes, a JWT, a URL with a password, an AWS secret key's shape and a token
var keysWithSecrets = []string{
	"eyJ" + "hbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9" + ".eyJ" + "zdWIiOiIxMjM0NTY3ODkwIn0" + "." + "dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U",
	"https://admin:Hunter2Hunter2@db.example.com/x",
	"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
	"shop.io/" + randomName,
}

// secretParts are the parts of keysWithSecrets that must never be shown
var secretParts = []string{"eyJ", "dozj", "Hunter2", "wJalr", "bPxRfi", randomName}

// check that a key holding a credential between its dots or slashes is never shown in part, by Path, by PathIn with the object and by Key
// Path has no object to tell where a key ends, so it can hide a part beside it too, PathIn hides the key and only the key
func TestPathWholeKey(t *testing.T) {
	obj := map[string]any{"data": map[string]any{}}
	for _, k := range keysWithSecrets {
		obj["data"].(map[string]any)[k] = "x"
		var l redact.Labeler
		for name, got := range map[string]string{"Path": l.Path("data." + k), "PathIn": l.PathIn(obj, "data."+k), "SafePath": redact.SafePath("data." + k)} {
			for _, part := range secretParts {
				if strings.Contains(got, part) {
					t.Errorf("%s(data.%s) = %q, shows part of it", name, k, got)
				}
			}
		}
		// checking if PathIn and Key hide the whole key, not only the part that looks like a secret
		var l2 redact.Labeler
		if got := l2.PathIn(obj, "data."+k); got != "data.redacted-key" {
			t.Errorf("PathIn(data.%s) = %q, want data.redacted-key", k, got)
		}
		var l3 redact.Labeler
		if got := l3.Key(k); got != "redacted-key" {
			t.Errorf("Key(%q) = %q", k, got)
		}
	}
	// checking if ordinary keys with dots and slashes are kept
	plain := map[string]any{"metadata": map[string]any{"annotations": map[string]any{"app.kubernetes.io/name": "x"}}, "data": map[string]any{"app.env": "x"}}
	var l redact.Labeler
	for _, p := range []string{"metadata.annotations.app.kubernetes.io/name", "data.app.env"} {
		if got := l.PathIn(plain, p); got != p {
			t.Errorf("PathIn(%q) = %q, want it kept", p, got)
		}
		if got := l.Key(p); got != p {
			t.Errorf("Key(%q) = %q, want it kept", p, got)
		}
	}
}

// check that an env var named like a secret is labelled by its index in the redactions and the finding, and an ordinary name by itself
func TestSecretLookingItemName(t *testing.T) {
	o := process(t, `{
	  "apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": "api", "namespace": "shop"},
	  "spec": {"template": {"spec": {"containers": [{"name": "api", "image": "app:1", "env": [
	    {"name": "DB_PASSWORD", "value": "hunter2hunter2"},
	    {"name": "`+randomName+`", "value": "hunter2hunter2"}
	  ]}]}}}}`)
	got := strings.Join(paths(o), " ")
	// checking the ordinary name is kept and the secret-looking one is labelled by its index
	if !strings.Contains(got, "env[DB_PASSWORD].value") || !strings.Contains(got, "env[1].name") {
		t.Errorf("paths = %v", got)
	}
	// checking the name reaches no path, finding or the manifest
	for _, f := range o.Findings {
		got += " " + f.GetMessage()
	}
	env := o.Object["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)["env"].([]any)
	got += " " + env[1].(map[string]any)["name"].(string)
	if strings.Contains(got, randomName) {
		t.Errorf("secret-looking name shown: %s", got)
	}
	// checking the finding says the workload is held back, the value cant move to a Secret key without its name
	if len(o.Findings) != 1 || !strings.Contains(o.Findings[0].GetMessage(), "kept out of the applied manifests") {
		t.Errorf("findings = %v", o.Findings)
	}
}

// check that an env var labelled by its index cant move, there is no name to find it or key it by
func TestMovableIndexLabel(t *testing.T) {
	for _, path := range []string{
		"spec.template.spec.containers[api].env[1].value",
		"spec.template.spec.containers[0].env[TOKEN].value",
	} {
		if _, ok := redact.Movable("apps", "Deployment", path); ok {
			t.Errorf("Movable(%s) = true", path)
		}
	}
}

// check that a ConfigMap key that looks like a secret keeps its key in the redaction, which lookups use, but not in the finding or a scan hit
func TestSecretLookingMapKey(t *testing.T) {
	manifest := `{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "app", "namespace": "shop"},
	  "data": {"` + randomName + `": "` + awsExample + `", "mode": "fast"}}`
	o := process(t, manifest)
	// checking the redaction path keeps the key as written, as in the manifest
	if p := paths(o); len(p) != 1 || p[0] != "data."+randomName {
		t.Fatalf("paths = %v", p)
	}
	// checking the finding shows the stand-in
	if len(o.Findings) != 1 || strings.Contains(o.Findings[0].GetMessage(), randomName) || !strings.Contains(o.Findings[0].GetMessage(), redact.Label(randomName)) {
		t.Errorf("findings = %v", o.Findings)
	}
	// checking Scan's hit shows the stand-in, and an ordinary key is shown as is
	m := map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "app"},
		"data": map[string]any{randomName: awsExample, "aws": awsExample}}
	hits := redact.Scan(m)
	var shown []string
	for _, h := range hits {
		shown = append(shown, h.Path)
	}
	// the key itself is a hit too, as the redactor keeps keys
	if strings.Join(shown, " ") != "data."+redact.Label(randomName)+" data.aws data."+redact.Label(randomName) {
		t.Errorf("Scan paths = %v", shown)
	}
}

// check that Values gives a secret-looking key as its stand-in
func TestValuesSecretLookingKey(t *testing.T) {
	_, got := redact.Values(map[string]any{"agent": map[string]any{randomName: awsExample}})
	if len(got) != 1 || got[0] != "agent."+redact.Label(randomName) {
		t.Errorf("Values paths = %v", got)
	}
}

// check that a name holding a credential joined to other text, by a dot, space, comma, colon, @, tab, | or _, is hidden by Label, Key and Path, the heading of a rule uses Label
func TestLabelJoinedParts(t *testing.T) {
	for _, sep := range []string{".", " ", ",", ":", "@", "\t", "|", "_", ".old one."} {
		for _, name := range []string{"DB_PASSWORD" + sep + randomName, "shop" + sep + randomName, "x" + sep + awsExample} {
			if got := redact.Label(name); got != "redacted-key" {
				t.Errorf("Label(%q) = %q", name, got)
			}
			var l redact.Labeler
			if got := l.Key(name); got != "redacted-key" {
				t.Errorf("Key(%q) = %q", name, got)
			}
			if got := redact.SafePath("data." + name + ".value"); strings.Contains(got, randomName) || strings.Contains(got, awsExample) {
				t.Errorf("SafePath(%q) = %q", name, got)
			}
		}
	}
}

// check that Path hides the rest of a key after a run that looks like a secret, so the end of a credential that doesnt look like one alone isnt shown
func TestPathHidesRest(t *testing.T) {
	tail := "/OP" + "+QR" + "=="
	key := "AccountKey=ab+cd/ef9+Gh2/ij+KL7/mn+op/qr+st/uv+wx" + tail
	if got := redact.SafePath("data2.a.a.a." + key); strings.Contains(got, tail) || got != "data2.a.a.a.redacted-key" {
		t.Errorf("SafePath = %q", got)
	}
	if got := redact.SafePath("spec.env[" + key + "].value"); got != "spec.env[redacted-key].value" {
		t.Errorf("SafePath = %q", got)
	}
}

// check that a hex, UUID or short mixed part is hidden, and a name of words with digits isnt
func TestLabelIDShapes(t *testing.T) {
	for _, name := range []string{"password." + "9f86d081884c7d65" + "9a2feaa0c55ad015", "token-" + "3f2c9a1e-7b4d-4e8a-" + "9c61-2d5f8e7a1b30", "password." + "zz63FfkC" + "zJr4i0B3"} {
		if got := redact.Label(name); got != "redacted-key" {
			t.Errorf("Label(%q) = %q", name, got)
		}
	}
	for _, name := range []string{"clusterFingerprint", "AmazonEKSWorkerNodePolicy", "shop-api-6d4cf56db6", "kubernetes.io/service-account-token"} {
		if got := redact.Label(name); got != name {
			t.Errorf("Label(%q) = %q, want it kept", name, got)
		}
	}
}

// check that a key of a megabyte of dotted parts is hidden whole and judged quickly, a key or path that long is never judged by its runs of parts, the cap is 10 seconds
func TestLongKeyLinear(t *testing.T) {
	// checking if the race detector is on, if so its skipped, the race detector's slowdown is what it would time
	if racebuild.On {
		t.Skip("times the code, the race detector's slowdown would be what it measures")
	}
	const maxTook = 10 * time.Second
	key := strings.Repeat("a.", 1<<19)
	start := time.Now()
	// checking the path is hidden whole, its too long to judge
	if got := redact.SafePath("spec." + key); got != "redacted-key" {
		t.Errorf("SafePath gave %d bytes, want redacted-key", len(got))
	}
	// checking Object redacts the value and its finding hides the key
	o := resource.New(&unstructured.Unstructured{Object: map[string]any{"apiVersion": "acme.io/v1", "kind": "Shop", "metadata": map[string]any{"name": "shop"},
		"spec": map[string]any{key: "password=Hunter2Hunter2x"}}})
	redact.Object(o)
	for _, f := range o.Findings {
		if strings.Contains(f.GetMessage(), "a.a.a.a.") {
			t.Errorf("finding shows the key, %d bytes", len(f.GetMessage()))
		}
	}
	// checking Scan hides the key
	for _, h := range redact.Scan(map[string]any{"apiVersion": "acme.io/v1", "kind": "Shop", "metadata": map[string]any{"name": "shop"}, "spec": map[string]any{key: "shop"}}) {
		if strings.Contains(h.Path, "a.a.a.a.") {
			t.Errorf("Scan path shows the key, %d bytes", len(h.Path))
		}
	}
	if took := time.Since(start); took > maxTook {
		t.Errorf("a %d byte key took %.2fs, the cap is %s", len(key), took.Seconds(), maxTook)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

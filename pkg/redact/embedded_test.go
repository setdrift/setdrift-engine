// tests the detection of secret values outside Secrets, in env vars, ConfigMaps, custom resources and documents that arent Kubernetes objects

package redact_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
)

// process takes a JSON manifest, parses it and runs it through the redactor, giving back the object
func process(t *testing.T, manifest string) *resource.Object {
	t.Helper()
	u := &unstructured.Unstructured{}
	// checking if the manifest parses as JSON
	if err := json.Unmarshal([]byte(manifest), &u.Object); err != nil {
		t.Fatal(err)
	}
	o := resource.New(u)
	// invoking Process to run the redactor on the one object, its defined in redact.go
	if _, _, err := (redact.SecretRedactor{}).Process(context.Background(), []*resource.Object{o}); err != nil {
		t.Fatal(err)
	}
	return o
}

// paths takes an object and lists the paths of its redactions, in the order they were recorded
func paths(o *resource.Object) []string {
	var out []string
	// collecting the path of each redaction
	for _, r := range o.Redactions {
		out = append(out, r.Path)
	}
	return out
}

// check that secret env values are redacted by pattern or name, while references, files, ttls and secret names are kept
func TestEmbeddedSecretsRedacted(t *testing.T) {
	// an api Deployment with secret env values and values that only look secret-like
	o := process(t, `{
	  "apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": "api", "namespace": "shop"},
	  "spec": {"template": {"spec": {"containers": [{"name": "api", "image": "app:1", "env": [
	    {"name": "DB_PASSWORD", "value": "hunter2hunter2"},
	    {"name": "stripeApiKey", "value": "sk_live_abcdef"},
	    {"name": "DATABASE_URL", "value": "postgres://app:hunter2@db:5432/app"},
	    {"name": "LOG_LEVEL", "value": "info"},
	    {"name": "TOKEN_TTL", "value": "3600"},
	    {"name": "DB_PASSWORD_FILE", "value": "/run/secrets/db"},
	    {"name": "API_TOKEN", "value": "$(TOKEN_FROM_SECRET)"},
	    {"name": "SECRET_NAME", "value": "db-creds"},
	    {"name": "REDIS_PASSWORD", "valueFrom": {"secretKeyRef": {"name": "redis", "key": "password"}}}
	  ]}]}}}}`)
	want := []string{
		"spec.template.spec.containers[api].env[DB_PASSWORD].value",
		"spec.template.spec.containers[api].env[stripeApiKey].value",
		"spec.template.spec.containers[api].env[DATABASE_URL].value",
	}
	// invoking paths and checking if exactly the three secret values were redacted, in order
	if got := paths(o); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("redacted:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	b, _ := json.Marshal(o.Object)
	// checking that neither secret value is anywhere in the object
	for _, leak := range []string{"hunter2", "sk_live_abcdef"} {
		// checking if this value survived
		if strings.Contains(string(b), leak) {
			t.Errorf("%q survived: %s", leak, b)
		}
	}
	// checking that each non-secret value is still there
	for _, kept := range []string{"info", "3600", "/run/secrets/db", "$(TOKEN_FROM_SECRET)", "db-creds"} {
		// checking if this value was redacted
		if !strings.Contains(string(b), kept) {
			t.Errorf("%q was redacted but is not a secret", kept)
		}
	}
	// checking if the object got the one SECRET_IN_MANIFEST finding
	if len(o.Findings) != 1 || o.Findings[0].Code != "SECRET_IN_MANIFEST" {
		t.Errorf("findings %v", o.Findings)
	}
}

// check that secret values in ConfigMap keys and config files and in custom resource fields are redacted, and certificates and references are not
func TestEmbeddedSecretsInConfigAndCustomResources(t *testing.T) {
	// a ConfigMap with a password in a config file, a private key, an AWS key and a secret-like key, beside a certificate and a variable reference
	cm := process(t, `{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "app"},
	  "data": {
	    "application.properties": "db.url=jdbc:postgresql://db/app\ndb.password=hunter2hunter2\n",
	    "settings.yaml": "password: ${DB_PASSWORD}\nlevel: info\n",
	    "ca.crt": "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----",
	    "key.pem": "-----BEGIN RSA PRIVATE KEY-----\nMIIE\n-----END RSA PRIVATE KEY-----",
	    "aws": "AKIA`+"SHOPDEMO7KEY2345"+`",
	    "apiKey": "abcd1234efgh"
	  }}`)
	want := "data.aws data.apiKey data.application.properties data.key.pem"
	// checking if exactly the four secret keys were redacted, in sorted order
	if got := strings.Join(paths(cm), " "); got != "data.apiKey data.application.properties data.aws data.key.pem" {
		t.Errorf("ConfigMap redacted %q, want the four secret keys (%s)", got, want)
	}

	// a custom resource with secret fields beside references to Secrets
	cr := process(t, `{"apiVersion": "db.example.com/v1", "kind": "Database", "metadata": {"name": "orders"},
	  "spec": {"adminPassword": "s3cretValue", "passwordSecretRef": {"name": "db"}, "tokenSecretName": "x",
	    "connection": {"clientSecret": "abcdefgh", "clientId": "app"}}}`)
	// checking if only the two secret fields were redacted
	if got := strings.Join(paths(cr), " "); got != "spec.adminPassword spec.connection.clientSecret" {
		t.Errorf("custom resource redacted %q", got)
	}
}

// check that the token shapes ingest also scans for are redacted under any key name, and ordinary values that look a little like them are not
func TestTokenShapesRedacted(t *testing.T) {
	// the values are built here, never written whole in the source, so secret scanners dont flag this file
	r := func(n int, alphabet string) string { return strings.Repeat(alphabet, n/len(alphabet)+1)[:n] }
	const alnum = "aB3dE5gH7jK9mN1pQ"
	tokens := map[string]string{
		"google":    "AI" + "za" + r(35, alnum),
		"stripe":    "sk" + "_live_" + r(30, alnum),
		"stripeRk":  "rk" + "_live_" + r(30, alnum),
		"github":    "github" + "_pat_" + r(60, alnum),
		"npm":       "npm" + "_" + r(36, alnum),
		"sendgrid":  "SG" + "." + r(22, alnum) + "." + r(43, alnum),
		"anthropic": "sk-" + "ant-api03-" + r(90, alnum),
		"openai":    "sk-" + "proj-" + r(48, alnum),
		"azure":     "DefaultEndpointsProtocol=https;AccountName=shop;Account" + "Key=" + r(86, alnum) + "==;EndpointSuffix=core.windows.net",
		"slack":     "https://hooks.slack.com/services/" + "T0ABC/B0DEF/" + r(24, alnum),
	}
	// values that share a prefix or look random, which must be left alone
	plain := map[string]string{
		"region":  "AIza short",
		"mode":    "sk_live_mode",
		"digest":  "sha256:" + r(64, "0123456789abcdef"),
		"package": "npm_config_registry",
		"group":   "SG.shop",
		"url":     "https://hooks.slack.com/",
	}
	data := map[string]any{}
	for k, v := range tokens {
		data[k] = v
	}
	for k, v := range plain {
		data[k] = v
	}
	b, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "shop"}, "data": data})
	if err != nil {
		t.Fatal(err)
	}
	cm := process(t, string(b))
	got := map[string]bool{}
	for _, p := range paths(cm) {
		got[strings.TrimPrefix(p, "data.")] = true
	}
	// checking each token was taken and each plain value left
	for k := range tokens {
		if !got[k] {
			t.Errorf("%s token was not redacted", k)
		}
	}
	for k := range plain {
		if got[k] {
			t.Errorf("plain value %s was redacted", k)
		}
	}
}

// check that SealedSecrets and ExternalSecrets are not scanned, their content is ciphertext or references
func TestSafeKindsNotScanned(t *testing.T) {
	sealed := process(t, `{"apiVersion": "bitnami.com/v1alpha1", "kind": "SealedSecret", "metadata": {"name": "db"},
	  "spec": {"encryptedData": {"password": "AgBy3i4OJSWK+PiTySYZZA=="}}}`)
	es := process(t, `{"apiVersion": "external-secrets.io/v1", "kind": "ExternalSecret", "metadata": {"name": "db"},
	  "spec": {"data": [{"secretKey": "password", "remoteRef": {"key": "prod/db", "property": "password"}}]}}`)
	// checking that neither object was redacted
	for _, o := range []*resource.Object{sealed, es} {
		// checking if this object has any redaction
		if len(o.Redactions) != 0 {
			t.Errorf("%s redacted: %v", o.GetKind(), paths(o))
		}
	}
}

// check that an annotation on an object of a group left alone, a CRD, a SealedSecret or a SecretProviderClass, is judged as on any kind, while its spec stays as it was
// a CRD's schema property named password describes a field, so it stays
func TestSafeKindsAnnotationsJudged(t *testing.T) {
	value := "password=Ns6Tw1Qk8Xr4" + "Vm9Lb2Pz7Hj3Fd5Gy0Ca"
	for _, gv := range [][2]string{
		{"apiextensions.k8s.io/v1", "CustomResourceDefinition"},
		{"bitnami.com/v1alpha1", "SealedSecret"},
		{"secrets-store.csi.x-k8s.io/v1", "SecretProviderClass"},
	} {
		o := process(t, `{"apiVersion": "`+gv[0]+`", "kind": "`+gv[1]+`", "metadata": {"name": "widgets", "annotations": {"acme.io/cfg": "`+value+`"}},
		  "spec": {"versions": [{"schema": {"openAPIV3Schema": {"properties": {"password": {"type": "string", "description": "the database password"}}}}}]}}`)
		if got := o.GetAnnotations()["acme.io/cfg"]; got != redact.Placeholder {
			t.Errorf("%s: annotation %q, want it redacted", gv[1], got)
		}
		if p := paths(o); len(p) != 1 || p[0] != "metadata.annotations.acme.io/cfg" {
			t.Errorf("%s: redactions %v, want only the annotation", gv[1], p)
		}
	}
}

// check that Values uses the manifest detection on a document that isnt an object and gives back the paths it replaced, without a leading dot
func TestValues(t *testing.T) {
	v := map[string]any{
		"agent":    map[string]any{"apiKey": "0123456789abcdef0123456789abcdef", "site": "eu"},
		"replicas": float64(2),
	}
	// invoking Values on a document thats not an object, its defined in embedded.go
	got, paths := redact.Values(v)
	m := got.(map[string]any)["agent"].(map[string]any)
	// checking if only the apiKey was replaced, and its path has no leading dot
	if m["apiKey"] != redact.Placeholder || m["site"] != "eu" || len(paths) != 1 || paths[0] != "agent.apiKey" {
		t.Errorf("%v %v", got, paths)
	}
}

// check that FieldValue hides a live field's value by pattern, by the field's name or by its list item's name, and leaves its input unchanged
func TestFieldValue(t *testing.T) {
	// going through each path and value, with the value FieldValue must give back
	for _, c := range []struct {
		path string
		v    any
		want any
	}{
		{"data.password", "hunter22", redact.Placeholder},
		{"spec.template.spec.containers[web].env[DB_TOKEN].value", "s3cr3tvalue", redact.Placeholder},
		{"data.config", "url: postgres://app:hunter22@db/app", redact.Placeholder},
		{"spec.replicas", float64(3), float64(3)},
		{"data.mode", "debug", "debug"},
		{"data.password", "true", "true"},
	} {
		// invoking FieldValue and checking if it gave back the expected value, its defined in embedded.go
		if got := redact.FieldValue(c.path, c.v); got != c.want {
			t.Errorf("redact.FieldValue(%s, %v) = %v, want %v", c.path, c.v, got, c.want)
		}
	}
	// a map value is searched entry by entry, its keys judged as names
	in := map[string]any{"apiKey": "abcd1234efgh", "region": "eu"}
	out, ok := redact.FieldValue("spec.config", in).(map[string]any)
	// checking if the apiKey in the map was replaced and the region kept
	if !ok || out["apiKey"] != redact.Placeholder || out["region"] != "eu" {
		t.Errorf("a map: %v", out)
	}
	// checking if the caller's map still holds the original value
	if in["apiKey"] != "abcd1234efgh" {
		t.Error("FieldValue changed its input")
	}
}

// check that every value under a key holding protected settings is replaced whatever its name, in spec and in status, and the rest kept
// like AKS ExtensionConfig's protectedParameters, which the collector skips, and a copy of such settings in any other object
func TestProtectedSettingsRedacted(t *testing.T) {
	// values under names that say nothing, which the name and pattern checks alone leave
	o := process(t, `{"apiVersion": "clusterconfig.azure.com/v1beta1", "kind": "ExtensionConfig", "metadata": {"name": "flux", "namespace": "flux-system"},
	  "spec": {"extensionType": "microsoft.flux", "parameter": {"multiTenancy.enforce": "false"},
	    "protectedParameters": {"dapr.issuer.value": "plainvalue-acme-77", "auth.config": "c2hvcDpodW50ZXIy", "replicas": 2},
	    "configurationProtectedSettings": [{"name": "global.value", "value": "shopvalue-acme-88"}]},
	  "status": {"protectedSettings": {"shop.setting": "statusvalue-acme-99"}, "phase": "Installed"}}`)
	b, _ := json.Marshal(o.Object)
	// checking that none of the protected values is anywhere in the object
	for _, leak := range []string{"plainvalue-acme-77", "c2hvcDpodW50ZXIy", "shopvalue-acme-88", "statusvalue-acme-99"} {
		// checking if this value survived
		if strings.Contains(string(b), leak) {
			t.Errorf("%q survived: %s", leak, b)
		}
	}
	// checking that the settings outside them, the keys and the numbers are kept
	for _, kept := range []string{`"multiTenancy.enforce":"false"`, `"dapr.issuer.value"`, `"replicas":2`, `"phase":"Installed"`} {
		// checking if this was replaced
		if !strings.Contains(string(b), kept) {
			t.Errorf("%s was replaced: %s", kept, b)
		}
	}
	// checking that a field diff reads from a live object is hidden the same way
	if got := redact.FieldValue("spec.protectedParameters.dapr.issuer.value", "plainvalue-acme-77"); got != redact.Placeholder {
		t.Errorf("FieldValue gave back %v", got)
	}
	// a name/value list whose name says protected settings, with a string value and a map value
	pairs := process(t, `{"apiVersion": "db.example.com/v1", "kind": "Database", "metadata": {"name": "orders"},
	  "spec": {"settings": [{"name": "protectedSettings", "value": "pairvalue-acme-66"}, {"name": "configurationProtectedSettings", "value": {"k": "mapvalue-acme-55"}}]}}`)
	b, _ = json.Marshal(pairs.Object)
	// checking that neither pair value survived
	for _, leak := range []string{"pairvalue-acme-66", "mapvalue-acme-55"} {
		if strings.Contains(string(b), leak) {
			t.Errorf("%q survived: %s", leak, b)
		}
	}
	// checking that diff hides a dotted protected key the same way and leaves a CRD schema's description of one alone
	if got := redact.FieldValue("spec.values.protected.settings", "plainvalue-acme-77"); got != redact.Placeholder {
		t.Errorf("FieldValue on a dotted key gave back %v", got)
	}
	if got := redact.FieldValue("spec.versions[v1].schema.openAPIV3Schema.properties.spec.properties.protectedSettings.type", "object"); got != "object" {
		t.Errorf("FieldValue on a CRD schema gave back %v", got)
	}
	// checking that a key that only mentions protected isnt taken for protected settings
	plain := process(t, `{"apiVersion": "db.example.com/v1", "kind": "Database", "metadata": {"name": "orders"}, "spec": {"protectedMode": "strict", "protected": "yes-really"}}`)
	if len(plain.Redactions) != 0 {
		t.Errorf("redacted %v", paths(plain))
	}
}

// check that CredentialKind names the pattern a credential matched, agrees with HasCredential, and gives nothing of the value back
func TestCredentialKind(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"key AKIA" + "SHOPDEMO7KEY2345 in the log", "an AWS access key"},
		{"postgres://app:hunter22@db/shop", "a URL with a password"},
		{"-----BEGIN RSA PRIVATE KEY-----", "a private key"},
		{"replicas: 3", ""},
	} {
		got := redact.CredentialKind(c.in)
		if got != c.want {
			t.Errorf("redact.CredentialKind(%q) = %q, want %q", c.in, got, c.want)
		}
		if redact.HasCredential(c.in) != (got != "") {
			t.Errorf("CredentialKind and HasCredential disagree on %q", c.in)
		}
	}
}

// check that a secret in a config file of many lines replaces the value whole, never spliced, so no piece of it is left
// and that the finding names the path but never the value
func TestEmbeddedSecretLineReplaced(t *testing.T) {
	ini := "[security]\nadmin_user = admin\nadmin_password = Hunter2Hunter2\ncookie_samesite = lax\n"
	b, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "grafana", "namespace": "shop"},
		"data": map[string]any{"grafana.ini": ini}})
	if err != nil {
		t.Fatal(err)
	}
	o := process(t, string(b))
	got := o.Object["data"].(map[string]any)["grafana.ini"]
	want := redact.Placeholder
	// checking if the value was replaced whole
	if got != want {
		t.Errorf("grafana.ini = %q, want %q", got, want)
	}
	// checking if the redaction is recorded, so the ConfigMap is kept out of the applied set
	if p := paths(o); len(p) != 1 || p[0] != "data.grafana.ini" {
		t.Errorf("redactions = %v, want [data.grafana.ini]", p)
	}
	// checking if any finding holds the value
	for _, f := range o.Findings {
		if strings.Contains(f.Message, "Hunter2") {
			t.Errorf("finding %s holds the value", f.Code)
		}
	}
}

// check that FieldValue, which verify uses on values read from a cluster, gives back what the redactor leaves in the object, for each env and key case of the corpus
// so a value redacted line by line in the export compares equal to the same value read live
// a value could be a credential under a secret-like name or by its content, an API group, a replica count or a redacted value couldnt
func TestMayHoldSecret(t *testing.T) {
	// going through each path and value, with whether MayHoldSecret must say it could be a credential
	for _, c := range []struct {
		path string
		v    any
		want bool
	}{
		{"spec.template.spec.containers[web].env[DB_TOKEN].value", "true", true},
		{"data.password", "hunter22", true},
		{"data.config", "url: postgres://app:hunter22@db/app", true},
		{"rules[1].apiGroups[0]", "acn.azure.com", false},
		{"spec.template.spec.containers[web].image", "shop/web:1.4", false},
		{"spec.replicas", float64(3), false},
		{"data.mode", "debug", false},
		{"data.password", redact.Placeholder, false},
		{"data.password", "", false},
	} {
		// invoking MayHoldSecret and checking if it gave back the expected answer, its defined in embedded.go
		if got := redact.MayHoldSecret(c.path, c.v); got != c.want {
			t.Errorf("redact.MayHoldSecret(%s, %v) = %v, want %v", c.path, c.v, got, c.want)
		}
	}
}

func TestFieldValueMatchesRedactor(t *testing.T) {
	cases := []struct{ path, name, value string }{
		{"data.grafana.ini", "grafana.ini", "[security]\nadmin_user = admin\nadmin_password = Hunter2Hunter2\n"},
		{"data.app.env", "app.env", "LOG_LEVEL=info\nDB_PASS=Hunter2Hunter2\n"},
		{"data.redis.conf", "redis.conf", "bind 0.0.0.0\nrequirepass Hunter2Hunter2\n"},
		{"data.settings", "settings", "level: info\n"},
		{"data.DB_PASSWORD", "DB_PASSWORD", "Hunter2Hunter2"},
	}
	// going through the cases, each in its own ConfigMap
	for _, c := range cases {
		b, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "shop", "namespace": "shop"},
			"data": map[string]any{c.name: c.value}})
		if err != nil {
			t.Fatal(err)
		}
		o := process(t, string(b))
		// checking if FieldValue gives back what the redactor left
		if got, want := redact.FieldValue(c.path, c.value), o.Object["data"].(map[string]any)[c.name]; got != want {
			t.Errorf("%s: FieldValue = %q, redactor left %q", c.path, got, want)
		}
	}
}

// check that Argo CD's tracking id on an ExternalSecret is kept, its kind followed by a colon isnt an assigned secret, so provenance still finds the app
// and that a tracking id not in Argo CD's form is still searched
func TestArgoTrackingIDKept(t *testing.T) {
	es := process(t, `{"apiVersion": "external-secrets.io/v1", "kind": "ExternalSecret", "metadata": {"name": "shop-db", "namespace": "shop",
	  "annotations": {"argocd.argoproj.io/tracking-id": "shop-config:external-secrets.io/ExternalSecret:shop/shop-db"}},
	  "spec": {"secretStoreRef": {"name": "vault"}}}`)
	// checking if nothing was redacted
	if p := paths(es); len(p) != 0 {
		t.Errorf("redactions = %v, want none", p)
	}
	odd := process(t, `{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "app", "namespace": "shop",
	  "annotations": {"argocd.argoproj.io/tracking-id": "password: Hunter2Hunter2"}}}`)
	// checking if the value that isnt a tracking id was redacted
	if p := paths(odd); len(p) != 1 || p[0] != "metadata.annotations.argocd.argoproj.io/tracking-id" {
		t.Errorf("redactions = %v, want the annotation", p)
	}
}

// check that a Make webhook URL without its scheme is judged for its lower-case token wherever it can start, after any character but a letter, digit, dot, underscore, dash or slash
// a longer match before it, like a Slack URL whose path runs into it, holds it, so the token is found inside that match too, in plain and in JSON-escaped text
// the token is made up, 32 lower-case letters and digits like a Make one, and only whether it survives is shown
func TestMakeHostAfterAnyBoundary(t *testing.T) {
	const token = "k7q2m9x4p8z3w6v1r5t0n2c8a4d6f1h3"
	// going through the text before, the URL before, the character before the Make host and the slash
	for _, prefix := range []string{"", `"url":"`, "x", "a,", "https://proxy.shop.example/forward"} {
		for _, first := range []string{"/hooks.slack.com", "hooks.slack.com", "/hook.us1.make.com"} {
			for _, c := range strings.Split(`= ( % ~ | ^ { } \ , ; & : + ! * $ @`, " ") {
				for _, slash := range []string{"/", `\/`} {
					v := prefix + first + slash + "a" + c + "hook.eu1.make.com" + slash + token
					// checking if the token survived
					if strings.Contains(redact.FieldValue("data.url", v).(string), token) {
						t.Errorf("a Make token after %q, %q and %q with %q slashes was kept", prefix, first, c, slash)
					}
				}
			}
		}
	}
}

// check that a Make host written with a character that matches a letter only without case, a Kelvin sign for k or a long s for s, is still taken for one inside a longer match
// the pattern for a URL without its scheme matches without case, so its token is judged for lower-case letters and digits, the token is made up and only whether it survives is shown
func TestMakeHostFolded(t *testing.T) {
	const token = "k7q2m9x4p8z3w6v1r5t0n2c8a4d6f1h3"
	// going through the text before, the URL before, the character before the host, the hosts and the slash
	for _, prefix := range []string{"", "/", "x/", `"url":"/`, "a,"} {
		for _, first := range []string{"hooks.slack.com/a", "hooks.shop.example/a"} {
			for _, c := range []string{"=", "(", ",", "%", "|"} {
				for _, host := range []string{"hoo\u212A.eu1.make.com", "hook.eu1.ma\u212Ae.com", "hook.us1.make.celoni\u017F.com", "HOO\u212A.EU1.MAKE.COM"} {
					for _, slash := range []string{"/", `\/`} {
						v := prefix + first + c + host + slash + token
						// checking if the token survived
						if strings.Contains(redact.FieldValue("data.url", v).(string), token) {
							t.Errorf("a Make token after %q, %q, %q and a folded host %q with %q slashes was kept", prefix, first, c, host, slash)
						}
					}
				}
			}
		}
	}
}

// check that a webhook URL's token is found after many webhook URLs that hold none, each is judged, so no count of them uses up the search
// the tokens are made up and only whether they survive is shown
func TestWebhookTokenAfterManyURLs(t *testing.T) {
	const mixed, lower = "qZ7xLm2Rt9Wv4Kp8Ns3Jd6Hf1Gc5Yb0E", "k7q2m9x4p8z3w6v1r5t0n2c8a4d6f1h3"
	fillers := []string{`https:\/\/hooks.shop.example\/notify`, `https:\/\/webhook.ns.svc\/validate`, "x/hooks.slack.com/notify", "x/hook.eu1.make.com/notify",
		`hook.eu1.make.com\/notify`, "hook.eu1.make.com./notify", "https://hooks.shop.example/notify", "https://webhook.ns.svc/validate"}
	// going through the URLs before, how many, what joins them and the URL with the token
	for _, filler := range fillers {
		for _, n := range []int{31, 32, 33, 100} {
			for _, join := range []string{" ", "\n", ","} {
				for _, c := range []struct{ url, token string }{{"https://hooks.shop.example/", mixed}, {" hook.eu1.make.com/", lower}} {
					v := strings.Repeat(filler+join, n) + c.url + c.token
					// checking if the token survived
					if strings.Contains(redact.FieldValue("data.url", v).(string), c.token) {
						t.Errorf("a token after %d of %q joined by %q was kept", n, filler, join)
					}
				}
			}
		}
	}
}

// TestWebhookTokenInLines checks a webhook token on one line of many is redacted, the value replaced whole
func TestWebhookTokenInLines(t *testing.T) {
	const token = "qZ7xLm2Rt9Wv4Kp8Ns3Jd6Hf1Gc5Yb0E"
	v := "url: https://hooks.shop.example/notify/" + token + ",KEEP-csv,us-east-1\nregion: us-east-1"
	got := redact.FieldValue("data.config", v).(string)
	// checking if the token survived
	if strings.Contains(got, token) {
		t.Errorf("the token was kept")
	}
	// checking if the value was replaced whole
	if got != redact.Placeholder {
		t.Errorf("got %q, want the value replaced whole", got)
	}
}

// check that a URL password holding a ' is redacted from a ConfigMap value, a line of a config file and a Deployment's env value, under names that dont sound secret
func TestApostrophePasswordRedacted(t *testing.T) {
	// the URL is built here, never written whole in the source, so secret scanners dont flag this file
	dsn := "postgres://app:q'Z7mK2vL9" + "@db.acme.io/shop"
	for _, o := range []*resource.Object{
		resource.New(&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "shop"},
			"data": map[string]any{"endpoint": dsn},
		}}),
		resource.New(&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "shop"},
			"data": map[string]any{"config.ini": "[shop]\nlevel = info\nendpoint = " + dsn + "\nworkers = 4\n"},
		}}),
		resource.New(&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "shop", "namespace": "shop"},
			"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{
				map[string]any{"name": "shop", "image": "shop:1", "env": []any{map[string]any{"name": "ENDPOINT", "value": dsn}}},
			}}}},
		}}),
	} {
		// invoking Object, its defined in redact.go
		redact.Object(o)
		b, _ := json.Marshal(o.Object)
		if strings.Contains(string(b), "Z7mK2vL9") || len(o.Redactions) == 0 {
			t.Errorf("%s: password survived: %s", o.GetKind(), b)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// tests that a secret value an annotation holds under its encodings never survives, a copy of an object an apply tool keeps, other JSON, base64, gzip or several of those
// the tool annotations are named here only as cases, the redactor goes by what a value decodes to

package redact_test

import (
	"bytes"
	"compress/gzip"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"runtime"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/leakfixture"
	"setdrift.io/setdrift-engine/internal/testguard"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// manifestJSON gives back v as JSON text
func manifestJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// strings in gives back every string in decoded JSON, keys too
func allStrings(v any) []string {
	var out []string
	switch n := v.(type) {
	case string:
		out = append(out, n)
	case map[string]any:
		for k, e := range n {
			out = append(out, k)
			out = append(out, allStrings(e)...)
		}
	case []any:
		for _, e := range n {
			out = append(out, allStrings(e)...)
		}
	}
	return out
}

// check that every gap hunt case loses its values in the redactor, and that Scan finds each in the object as it was
func TestGapHuntCases(t *testing.T) {
	for _, c := range leakfixture.Cases() {
		t.Run(c.String(), func(t *testing.T) {
			in := manifestJSON(t, c.Object)
			// invoking process to run the redactor on it, its defined in embedded_test.go
			o := process(t, in)
			if found := leakfixture.Holds(manifestJSON(t, o.Object), c.Values); len(found) > 0 {
				t.Errorf("%d values survived", len(found))
			}
			var obj map[string]any
			if err := json.Unmarshal([]byte(in), &obj); err != nil {
				t.Fatal(err)
			}
			// checking that Scan, which judges an export an older version wrote, finds it, invoking Scan, its defined in embedded.go
			if len(redact.Scan(obj)) == 0 {
				t.Error("Scan found nothing")
			}
		})
	}
}

// check that a copy of an object in an annotation is dropped whatever the annotation is called, and that a Secret records it
// kapp's and wrangler's are the ones the gap hunt found, a third name stands for any other tool
func TestObjectCopiesDropped(t *testing.T) {
	copyOf := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"web"},"data":{"mode":"debug"}}`
	for _, name := range []string{"objectset.rio.cattle.io/applied", "kapp.k14s.io/original", "shop.example.com/applied"} {
		wrapped := base64.StdEncoding.EncodeToString([]byte(copyOf))
		wrapped = wrapped[:40] + "\n" + wrapped[40:]
		for _, value := range []string{copyOf, leakfixture.GzipBase64(copyOf), base64.StdEncoding.EncodeToString([]byte(copyOf)), wrapped} {
			for _, kind := range []string{"ConfigMap", "Secret"} {
				o := process(t, manifestJSON(t, map[string]any{"apiVersion": "v1", "kind": kind,
					"metadata": map[string]any{"name": "web", "namespace": "shop", "annotations": map[string]any{name: value, "shop.example.com/team": "payments"}}}))
				ann := o.GetAnnotations()
				if _, ok := ann[name]; ok {
					t.Errorf("%s on a %s was kept", name, kind)
				}
				if ann["shop.example.com/team"] != "payments" {
					t.Errorf("another annotation on a %s was changed: %v", kind, ann)
				}
				recorded := false
				for _, r := range o.Redactions {
					if r.GetPath() == "metadata.annotations."+name && r.GetReason() == snapshotv1alpha1.RedactionReason_REDACTION_REASON_LAST_APPLIED_CONFIGURATION {
						recorded = true
					}
				}
				// checking that a Secret records the removal and any other kind doesnt, as last-applied is recorded
				if recorded != (kind == "Secret") {
					t.Errorf("%s on a %s: recorded %v", name, kind, recorded)
				}
			}
		}
	}
}

// check that JSON annotations that hold no secret are kept as they are, an ID in them isnt judged by how random it looks
func TestPlainJSONAnnotationsKept(t *testing.T) {
	ann := map[string]any{
		"control-plane.alpha.kubernetes.io/leader": `{"holderIdentity":"web-7f9c4b6d5-x2k9q_3f6c1a2e-8b4d-4e5f-9a1b-2c3d4e5f6a7b","leaseDurationSeconds":15}`,
		"cloud.google.com/neg-status":              `{"network_endpoint_groups":{"80":"k8s1-3a5b9c1d-shop-web-80-9f8e7d6c"},"zones":["us-central1-a"]}`,
		"k8s.v1.cni.cncf.io/network-status":        `[{"name":"cbr0","interface":"eth0","ips":["10.0.0.5"],"mac":"0a:58:0a:00:00:05","default":true}]`,
		"shop.example.com/settings":                base64.StdEncoding.EncodeToString([]byte(`{"replicas":3,"region":"us-east-1"}`)),
	}
	o := process(t, manifestJSON(t, map[string]any{"apiVersion": "v1", "kind": "Service",
		"metadata": map[string]any{"name": "web", "namespace": "shop", "annotations": ann}}))
	if len(o.Redactions) > 0 {
		t.Fatalf("redacted %v", paths(o))
	}
	for k, v := range ann {
		if o.GetAnnotations()[k] != v {
			t.Errorf("%s was changed", k)
		}
	}
}

// layer is one way of wrapping a value, its name for the test's output and how
type layer struct {
	name string
	wrap func(string) string
}

// layers are the encodings and wrappings the fuzz test puts around a secret, in any order
var layers = []layer{
	{"base64", func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }},
	{"base64url", func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }},
	{"base32", func(s string) string { return base32.StdEncoding.EncodeToString([]byte(s)) }},
	{"hex", func(s string) string { return hex.EncodeToString([]byte(s)) }},
	{"gzip", gzipBase64},
	{"json string", func(s string) string { b, _ := json.Marshal(s); return string(b) }},
	{"json object", func(s string) string {
		b, _ := json.Marshal(map[string]any{"blob": s, "replicas": 3})
		return string(b)
	}},
	{"json list", func(s string) string { b, _ := json.Marshal([]any{"web", s}); return string(b) }},
}

// gzipBase64 gives back s gzipped then in base64
func gzipBase64(s string) string {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

// check that a secret wrapped in random layers of base64, base32, hex, gzip and JSON, up to five, never comes out of the redactor, in an annotation of any kind
// each wrapping it went through is looked for too, as each holds the secret, and Scan and FieldValue must find it in the value as it was
func TestLayeredSecretNeverSurvives(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 8))
	pick := func(n int) string {
		const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
		b := make([]byte, n)
		for i := range b {
			b[i] = alphabet[r.IntN(len(alphabet))]
		}
		return string(b)
	}
	for i := range 600 {
		secret := "Zq" + pick(2) + "x9K" + pick(14)
		// the innermost form, a value the redactor finds by its name, its shape or as a copy of an object
		inner := []string{
			`{"password":"` + secret + `"}`,
			`{"env":[{"name":"DB_PASSWORD","value":"` + secret + `"}]}`,
			`{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db"},"stringData":{"token":"` + secret + `"}}`,
			`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"web"},"spec":{"template":{"spec":{"containers":[{"name":"c","env":[{"name":"API_TOKEN","value":"` + secret + `"}]}]}}}}`,
			"password=" + secret,
			"ghp" + "_" + secret + pick(17),
		}[r.IntN(6)]
		forms := []string{inner}
		var how []string
		// wrapping it in up to five layers
		for range 1 + r.IntN(5) {
			l := layers[r.IntN(len(layers))]
			forms = append(forms, l.wrap(forms[len(forms)-1]))
			how = append(how, l.name)
		}
		value := forms[len(forms)-1]
		kind := []string{"ConfigMap", "Secret", "Deployment"}[i%3]
		apiVersion := map[string]string{"ConfigMap": "v1", "Secret": "v1", "Deployment": "apps/v1"}[kind]
		obj := map[string]any{"apiVersion": apiVersion, "kind": kind,
			"metadata": map[string]any{"name": "web", "namespace": "shop", "annotations": map[string]any{"shop.example.com/state": value}}}
		in := manifestJSON(t, obj)
		label := fmt.Sprintf("case %d, %s around a %d-character form, on a %s", i, strings.Join(how, " in "), len(inner), kind)
		// invoking process to run the redactor, its defined in embedded_test.go
		o := process(t, in)
		// checking every string of the result for the secret and each wrapping of it
		for _, s := range allStrings(o.Object) {
			for _, f := range append(forms, secret) {
				if strings.Contains(s, f) {
					t.Fatalf("%s: a form of the secret survived", label)
				}
			}
		}
		var orig map[string]any
		if err := json.Unmarshal([]byte(in), &orig); err != nil {
			t.Fatal(err)
		}
		// invoking Scan and FieldValue, theyre defined in embedded.go, the first judges an older export, the second a live value diff shows
		if len(redact.Scan(orig)) == 0 {
			t.Fatalf("%s: Scan found nothing", label)
		}
		if out := redact.FieldValue("metadata.annotations.shop.example.com/state", value).(string); strings.Contains(out, secret) || out == value {
			t.Fatalf("%s: FieldValue kept it", label)
		}
	}
}

// check that a token in a URL's path is found on any host, once the path names a hook or when a piece looks random, and that a git ID, a UUID, a digest or words are kept
// Discord, Telegram, Mattermost and Teams are named here only as cases
func TestURLPathTokens(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 9))
	pick := func(alphabet string, n int) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = alphabet[r.IntN(len(alphabet))]
		}
		return string(b)
	}
	const mixed, lower, hexd = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_", "abcdefghijklmnopqrstuvwxyz0123456789", "0123456789abcdef"
	discord, telegram, mattermost, share := pick(mixed, 68), "AA"+pick(mixed, 33), pick(lower, 26), "Zq9"+pick(mixed, 29)
	for _, c := range []struct{ name, url, token string }{
		{"Discord", "https://discord.com/api/webhooks/123456789012345678/" + discord, discord},
		{"Discord, older host", "https://discordapp.com/api/webhooks/123456789012345678/" + discord, discord},
		{"Discord in JSON text", `https:\/\/discord.com\/api\/webhooks\/123456789012345678\/` + discord, discord},
		{"Telegram bot", "https://api.telegram.org/bot123456789:" + telegram + "/sendMessage", telegram},
		{"Mattermost", "https://chat.shop.example/hooks/" + mattermost, mattermost},
		{"Teams workflow", "https://shop.webhook.office.com/webhookb2/" + pick(hexd, 32) + "/IncomingWebhook/" + share, share},
		{"random piece", "https://files.shop.example/share/" + share + "/download", share},
	} {
		v := "region: us-east-1\nurl: " + c.url
		if out := redact.FieldValue("data.config", v).(string); strings.Contains(out, c.token) {
			t.Errorf("%s: the token was kept", c.name)
		} else if !strings.Contains(out, "region: us-east-1") {
			t.Errorf("%s: the other line was replaced too", c.name)
		}
	}
	for _, url := range []string{
		"https://github.com/acme/shop/commit/" + pick(hexd, 40),
		"https://oidc.eks.us-east-1.amazonaws.com/id/" + strings.ToUpper(pick(hexd, 32)),
		"https://login.microsoftonline.com/3f6c1a2e-8b4d-4e5f-9a1b-2c3d4e5f6a7b/v2.0",
		"https://ghcr.io/v2/acme/shop/blobs/sha256:" + pick(hexd, 64),
		"https://docs.shop.example/guides/ConfiguringOrderWebhooksV2InKubernetes",
		"https://api.github.com/repos/acme/shop/hooks/123456789",
		"https://shop-webhook.shop.svc:443/" + share,
	} {
		if got := redact.FieldValue("data.url", url); got != url {
			t.Errorf("%s was redacted", url)
		}
	}
}

// check the smaller gap hunt rows: a key-like name holding a random value in a .env file, mysql -p, a fake SecretStore's values and a Secret key that is a value
func TestSmallerGapRows(t *testing.T) {
	value := "ZqE00x9K2mP7vL3qR8tW"
	for _, line := range []string{"STRIPE_KEY=" + value, "OPENAI_KEY=" + value, "HMAC=" + value} {
		if out := redact.FieldValue("data.app.env", "LOG_LEVEL=debug\n"+line+"\n").(string); strings.Contains(out, value) {
			t.Errorf("%s was kept", strings.Split(line, "=")[0])
		}
	}
	// a key-like name holding a word isnt a secret
	if out := redact.FieldValue("data.app.env", "LOG_LEVEL=debug\nCACHE_KEY=user-profile\n"); out != "LOG_LEVEL=debug\nCACHE_KEY=user-profile\n" {
		t.Errorf("a lookup key was redacted: %q", out)
	}
	for _, cmd := range []string{"mysql -uroot -p" + value + " shop", "sh -c 'mariadb -h db -p" + value + "'"} {
		if out := redact.FieldValue("spec.containers[c].command[2]", cmd).(string); strings.Contains(out, value) {
			t.Errorf("%q was kept", cmd)
		}
	}
	if out := redact.FieldValue("spec.containers[c].command[2]", "mysql -uroot -p$MYSQL_PASSWORD shop"); out != "mysql -uroot -p$MYSQL_PASSWORD shop" {
		t.Errorf("a variable was redacted: %q", out)
	}
	o := process(t, manifestJSON(t, map[string]any{"apiVersion": "v1", "kind": "Secret", "type": "Opaque",
		"metadata": map[string]any{"name": "keys", "namespace": "shop"}, "data": map[string]any{value: "eA==", "password": "eA=="}}))
	data, _ := o.Object["data"].(map[string]any)
	if _, ok := data[value]; ok || len(data) != 2 {
		t.Errorf("the key that is a value was kept: %d keys", len(data))
	}
	for _, r := range o.Redactions {
		if strings.Contains(r.GetPath(), value) {
			t.Error("a redaction path holds the key")
		}
	}
}

// fanOut gives back a JSON list of n copies of base64 of gzip of a JSON list of m copies of base64 of gzip of size bytes of text
// each layer is small, but decoded every string in it costs its own size again, n*m*size bytes in all, the third review's annotation
func fanOut(n, m, size int) string {
	inner := gzipBase64(strings.Repeat("a", size))
	mid := make([]string, m)
	for i := range mid {
		mid[i] = inner
	}
	b, _ := json.Marshal(mid)
	outer := make([]string, n)
	for i := range outer {
		outer[i] = gzipBase64(string(b))
	}
	b, _ = json.Marshal(outer)
	return string(b)
}

// spent runs f and gives back how long it took and how many bytes it allocated
func spent(f func()) (time.Duration, uint64) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	before := ms.TotalAlloc
	start := time.Now()
	f()
	took := time.Since(start)
	runtime.ReadMemStats(&ms)
	return took, ms.TotalAlloc - before
}

// check that an annotation that decodes to far more than its size, by fanning out under its layers, is judged in bounded time and memory, and never kept unjudged
// it would decode 1.6 GB without the object's shared budget, it took three minutes and 10 GB before
func TestDecodeFanOutBounded(t *testing.T) {
	bomb := fanOut(8, 200, 1<<20)
	if len(bomb) > 64<<10 {
		t.Fatalf("the annotation is %d bytes", len(bomb))
	}
	in := manifestJSON(t, map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "web", "namespace": "shop", "annotations": map[string]any{
			"shop.example.com/state": bomb, "shop.example.com/owner": "team-web"}}})
	var o *resource.Object
	var took time.Duration
	var alloc uint64
	// under a hard ceiling, so if the shared budget regresses the test fails in seconds rather than decoding gigabytes
	testguard.Run(t, 512<<20, 10*time.Second, func() { took, alloc = spent(func() { o = process(t, in) }) })
	if took > testguard.Within(5*time.Second) || alloc > 256<<20 {
		t.Errorf("took %s and allocated %d MiB", took, alloc>>20)
	}
	// checking that the annotation was dropped or replaced, not kept with what wasnt decoded
	if v, ok := o.GetAnnotations()["shop.example.com/state"]; ok && v != redact.Placeholder {
		t.Error("the annotation was kept unjudged")
	}
	if o.GetAnnotations()["shop.example.com/owner"] != "team-web" {
		t.Error("a plain annotation beside it was changed")
	}
	// the same value shown by diff, and judged by Scan, is bounded too, invoking FieldValue and Scan, theyre defined in embedded.go
	took, alloc = spent(func() {
		if out := redact.FieldValue("metadata.annotations.shop.example.com/state", bomb); out != redact.Placeholder {
			t.Error("FieldValue kept it unjudged")
		}
	})
	if took > testguard.Within(5*time.Second) || alloc > 256<<20 {
		t.Errorf("FieldValue took %s and allocated %d MiB", took, alloc>>20)
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(in), &obj); err != nil {
		t.Fatal(err)
	}
	took, _ = spent(func() {
		if len(redact.Scan(obj)) == 0 {
			t.Error("Scan found nothing")
		}
	})
	if took > testguard.Within(5*time.Second) {
		t.Errorf("Scan took %s", took)
	}
}

// check that YAML in an annotation that isnt a Secret's and holds no secret-like name is kept as it is, a person's notes, a copy of another kind or references to Secrets
func TestPlainYAMLAnnotationsKept(t *testing.T) {
	ann := map[string]any{
		"shop.example.com/notes":    "replicas: 3\nregion: us-east-1\n",
		"shop.example.com/template": "kind: Deployment\nmetadata:\n  name: web\nspec:\n  replicas: 3\n",
		"shop.example.com/data":     "data:\n  mode: debug\n  region: us-east-1\n",
		"shop.example.com/copy":     "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: web\ndata:\n  mode: debug\n",
		"shop.example.com/ref":      "kind: SecretStore\nmetadata:\n  name: vault\n",
		"shop.example.com/from":     `[{"kind":"Secret","name":"values"},{"kind":"ConfigMap","name":"settings"}]`,
		"shop.example.com/fromYAML": "- kind: Secret\n  name: values\n- kind: ConfigMap\n  name: settings\n",
	}
	o := process(t, manifestJSON(t, map[string]any{"apiVersion": "v1", "kind": "Service",
		"metadata": map[string]any{"name": "web", "namespace": "shop", "annotations": ann}}))
	if len(o.Redactions) > 0 {
		t.Fatalf("redacted %v", paths(o))
	}
	for k, v := range ann {
		if o.GetAnnotations()[k] != v {
			t.Errorf("%s was changed", k)
		}
	}
}

// check that an annotation that is only a link with a token in its path is dropped and recorded, and keeps the object in the applied set
// a link to a shared document opens it, so it never leaves the cluster, but its no setting the object needs
func TestLinkAnnotationDropped(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 11))
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	b := make([]byte, 32)
	for i := range b {
		b[i] = alphabet[r.IntN(len(alphabet))]
	}
	link := "https://files.shop.example/share/Zq9" + string(b) + "/download"
	o := process(t, manifestJSON(t, map[string]any{"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{"name": "web", "namespace": "shop", "annotations": map[string]any{"link.shop.example.com/runbook": link}},
		"spec":     map[string]any{"replicas": 2}}))
	if _, ok := o.GetAnnotations()["link.shop.example.com/runbook"]; ok {
		t.Fatal("the link was kept")
	}
	if len(o.Redactions) != 1 || o.Redactions[0].GetReason() != snapshotv1alpha1.RedactionReason_REDACTION_REASON_LAST_APPLIED_CONFIGURATION ||
		o.Redactions[0].GetPath() != "metadata.annotations.link.shop.example.com/runbook" {
		t.Errorf("recorded %v", o.Redactions)
	}
	if len(o.Findings) > 0 {
		t.Errorf("added %d findings", len(o.Findings))
	}
	// a link inside longer text is still redacted where it is, as a value in a setting
	v := "runbook: " + link + "\nowner: team-web"
	o = process(t, manifestJSON(t, map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "web", "namespace": "shop", "annotations": map[string]any{"shop.example.com/notes": v}}}))
	if got := o.GetAnnotations()["shop.example.com/notes"]; strings.Contains(got, string(b)) || !strings.Contains(got, "owner: team-web") {
		t.Error("the link in longer text wasnt redacted where it is")
	}
}

// check that a gzipped value too long to inflate in full is replaced and never judged by its first part, in a ConfigMap's data, binaryData, an annotation and what diff shows
// the setting sits after the first MiB, past where inflating stops, so only replacing the value whole keeps it out
// and that one cut short is judged by what came out before the cut, as nothing past it can be read: a credential there is replaced, settings are kept
func TestGzipPastLimitReplaced(t *testing.T) {
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 17))
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 20)
	for i := range b {
		b[i] = alphabet[r.IntN(len(alphabet))]
	}
	value := "Zq9" + string(b)
	var text strings.Builder
	for i := 0; text.Len() <= 1<<20; i++ {
		fmt.Fprintf(&text, "line %d of the shop's settings, region us-east-1\n", i)
	}
	text.WriteString("password=" + value + "\n")
	long := gzipBase64(text.String())
	// a stream cut short, its first part clean
	clean := gzipBase64(strings.Repeat("region: us-east-1\n", 4096))
	raw, _ := base64.StdEncoding.DecodeString(clean)
	cut := base64.StdEncoding.EncodeToString(raw[:len(raw)-12])
	binary, _ := base64.StdEncoding.DecodeString(long)
	for name, v := range map[string]string{"past the limit": long} {
		o := process(t, manifestJSON(t, map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
			"metadata":   map[string]any{"name": "web", "namespace": "shop", "annotations": map[string]any{"shop.example.com/state": v}},
			"data":       map[string]any{"settings": v, "notes": "owner: team-web\nblob: " + v + "\n"},
			"binaryData": map[string]any{"settings.gz": base64.StdEncoding.EncodeToString(binary)}}))
		out := manifestJSON(t, o.Object)
		if strings.Contains(out, v) || strings.Contains(out, value) {
			t.Errorf("%s: the value was kept", name)
		}
		data, _ := o.Object["data"].(map[string]any)
		if data["settings"] != redact.Placeholder {
			t.Errorf("%s: data wasnt replaced", name)
		}
		if !strings.Contains(data["notes"].(string), "owner: team-web") {
			t.Errorf("%s: the other line was replaced too", name)
		}
		if got := redact.FieldValue("data.settings", v); got != redact.Placeholder {
			t.Errorf("%s: FieldValue kept it", name)
		}
	}
	// a gzipped value that inflates in full and holds nothing is kept, and so is one cut short
	for name, v := range map[string]string{"whole": clean, "cut short": cut} {
		o := process(t, manifestJSON(t, map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
			"metadata": map[string]any{"name": "web", "namespace": "shop"}, "data": map[string]any{"settings": v}}))
		if len(o.Redactions) > 0 {
			t.Errorf("%s: a gzipped value that holds nothing was redacted: %v", name, paths(o))
		}
	}
	// a credential before the cut is replaced, in data and in an annotation
	key := "AKIA" + strings.ToUpper(string(b[:16]))
	key = strings.Map(func(c rune) rune {
		if c < 'A' || c > 'Z' {
			return 'Q'
		}
		return c
	}, key)
	raw, _ = base64.StdEncoding.DecodeString(gzipBase64("aws_access_key_id = " + key + "\n" + strings.Repeat("region: us-east-1\n", 4096)))
	cutKey := base64.StdEncoding.EncodeToString(raw[:len(raw)-12])
	o := process(t, manifestJSON(t, map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "web", "namespace": "shop", "annotations": map[string]any{"shop.example.com/state": cutKey}},
		"data":     map[string]any{"settings": cutKey}}))
	if out := manifestJSON(t, o.Object); strings.Contains(out, cutKey) || strings.Contains(out, key) {
		t.Error("cut short: the credential before the cut was kept")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

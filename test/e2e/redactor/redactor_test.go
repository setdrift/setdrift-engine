package redactor_test

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/test/e2e/redactor"
)

// fakeSecret is a made-up value no bundle may hold, shaped like the one fake/cloud.py plants on kind
const fakeSecret = "sd-fake-s3cr3t-Zq7Lm2Px9Wv4"

var b64 = base64.StdEncoding.EncodeToString([]byte(fakeSecret))

// pem is a made-up private key block, its body the fake secret
var pem = "-----BEGIN PRIVATE KEY-----\nMIIEv" + b64 + "\nQ" + fakeSecret + "\n-----END PRIVATE KEY-----"

// shapes are the shapes a secret comes in, each as the file it is captured in, by name
var shapes = map[string]struct{ name, in string }{
	"a neutral key in JSON":     {"objects.json", `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop"},"data":{"notes":"` + fakeSecret + `"}}`},
	"a neutral key in YAML":     {"source.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: shop\ndata:\n  notes: " + fakeSecret + "\n"},
	"a neutral key, any YAML":   {"values.yaml", "shop:\n  greeting: " + fakeSecret + "\n"},
	"a Secret's data":           {"export/secret.yaml", "apiVersion: v1\nkind: Secret\nmetadata:\n  name: shop-tls\ntype: kubernetes.io/tls\ndata:\n  tls.key: " + b64 + "\n  tls.crt: " + b64 + "\n"},
	"a multi-line block":        {"source.yaml", "apiVersion: v1\nkind: Secret\nmetadata:\n  name: shop\nstringData:\n  config.json: |\n    {\"auths\": {\"r\": {\"auth\": \"" + fakeSecret + "\"}}}\n"},
	"a multi-line ConfigMap":    {"source.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: shop\ndata:\n  app.conf: |\n    listen 8080\n    greeting " + fakeSecret + "\n    done\n"},
	"two documents":             {"overlay.yaml", "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: shop\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: shop\ndata:\n  notes: " + fakeSecret + "\n"},
	"a ConfigMap list":          {"objects.json", `{"apiVersion":"v1","kind":"List","items":[{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop"},"data":{"app.conf":"listen 8080\ngreeting ` + fakeSecret + `\n","b64":"` + b64 + `"}}]}`},
	"a log line":                {"logs/shop.web.log", "2026-12-30T10:11:12Z starting shop with greeting " + fakeSecret + " on 8080\n"},
	"a base64 log word":         {"logs/shop.web.log", "2026-12-30T10:11:12Z loaded " + b64 + "\n"},
	"a JSON log line":           {"logs/shop.web.log", "plain start\n" + `{"msg":"start","greeting":"` + fakeSecret + `"}` + "\n"},
	"a key=value line":          {"apply.log", "connecting with password=" + fakeSecret + " to db\n"},
	"a header":                  {"apply.log", "Authorization: Bearer " + fakeSecret + "\n"},
	"describe of a ConfigMap":   {"describe.txt", "Name:         shop\nNamespace:    sd-gt-1-lb\n\nData\n====\nnotes:\n----\n" + fakeSecret + "\n\nEvents:  <none>\n"},
	"describe of a Pod's env":   {"describe.txt", "Name: shop\n    Environment:\n      GREETING:  " + fakeSecret + "\n"},
	"a PEM":                     {"logs/shop.web.log", "loaded key\n" + pem + "\nready\n"},
	"a PEM in YAML":             {"source.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: shop\ndata:\n  key.pem: |\n    " + strings.ReplaceAll(pem, "\n", "\n    ") + "\n"},
	"a PEM in a JSON log":       {"logs/shop.web.log", `{"key":"` + strings.ReplaceAll(pem, "\n", `\n`) + `"}` + "\n"},
	"a last-applied annotation": {"objects.json", `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"shop","annotations":{"kubectl.kubernetes.io/last-applied-configuration":"{\"stringData\":{\"password\":\"` + fakeSecret + `\"}}"}},"data":{"password":"` + b64 + `"}}`},
	"an env value":              {"objects.json", `{"apiVersion":"v1","kind":"List","items":[{"apiVersion":"v1","kind":"Pod","metadata":{"name":"shop"},"spec":{"containers":[{"name":"c","env":[{"name":"GREETING","value":"` + fakeSecret + `"}]}]}}]}`},
}

// check that no shape a secret comes in keeps it, as is or in base64
func TestNoShapeKeepsTheSecret(t *testing.T) {
	for what, s := range shapes {
		out, err := redactor.Bytes(s.name, []byte(s.in))
		if err != nil {
			t.Errorf("%s: %v", what, err)
			continue
		}
		if strings.Contains(string(out), fakeSecret) || strings.Contains(string(out), b64) || strings.Contains(string(out), "MIIEv") {
			t.Errorf("%s kept the secret:\n%s", what, out)
		}
	}
}

// check that what holds no secret keeps its words, so a capture still explains a failure
func TestPlainWordsStay(t *testing.T) {
	for _, l := range []string{
		"the probe of lb/aks-bare passed\n",
		"    SecretName:  shop-tls\n",
		"  Normal  Scheduled  12s  default-scheduler  Successfully assigned sd-gt-123456-lb/shop-7db6d8ff4d-9xk2m to ip-10-0-1-23.us-east-2.compute.internal\n",
		"Error from server (NotFound): configmaps \"shop\" not found\n",
		// a uid in text is hidden, redact.Scrub, the shared error-text checker, keeps a UUID only where errorUUIDs allows one
		"image registry.k8s.io/pause:3.10 pulled in 1.2s\n",
	} {
		if out, err := redactor.Bytes("events.txt", []byte(l)); err != nil || string(out) != l {
			t.Errorf("a plain line changed to %q, %v", out, err)
		}
	}
	out, err := redactor.Bytes("objects.json", []byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop"},"data":{"port":"8080"}}`))
	if err != nil || !strings.Contains(string(out), `"port":"8080"`) || !strings.Contains(string(out), `"name":"shop"`) {
		t.Errorf("a plain ConfigMap changed: %s, %v", out, err)
	}
	// the ids are put together here, so the secret scan sees no cloud id in the source
	sub := strings.Repeat("0", 8) + "-0000-0000-0000-" + strings.Repeat("0", 8) + "fa4e"
	if out := redactor.Text("/subscriptions/" + sub + "/resourceGroups/rg arn:aws:iam::" + strings.Repeat("0", 12) + ":role/x"); strings.Contains(out, "0000fa4e") || strings.Contains(out, "::000000000000") {
		t.Errorf("a cloud account stayed: %s", out)
	}
}

// check that a file that cant be parsed or judged fails, so its caller keeps Unjudged in its place
func TestUnparsedFailsClosed(t *testing.T) {
	for name, in := range map[string]string{
		"broken.yaml":  "apiVersion: v1\nkind: Secret\ndata:\n  key: [" + fakeSecret + "\n",
		"broken.json":  `{"password": "` + fakeSecret,
		"binary.log":   "\x00\x01" + fakeSecret,
		"manifest.txt": "apiVersion: v1\nkind: Secret\n\tdata: : [" + fakeSecret,
	} {
		if out, err := redactor.Bytes(name, []byte(in)); err == nil {
			t.Errorf("%s was judged: %s", name, out)
		} else if strings.Contains(err.Error(), fakeSecret) {
			t.Errorf("%s: the reason holds the secret: %v", name, err)
		}
	}
}

// check that File redacts in place, replaces what it cant judge with Unjudged, leaves a file only reformatted, and with dry true writes nothing
func TestFileInPlace(t *testing.T) {
	dir := t.TempDir()
	write := func(name, s string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	leak := write("shop.log", "greeting "+fakeSecret+"\n")
	broken := write("broken.json", `{"a": "`+fakeSecret)
	plain := write("plain.json", "{ \"a\": \"b\" }\n")
	if r, err := redactor.File(leak, true); err != nil || !r.Changed {
		t.Errorf("a dry run saw no change: %+v %v", r, err)
	}
	if b, _ := os.ReadFile(leak); !strings.Contains(string(b), fakeSecret) {
		t.Error("a dry run wrote the file")
	}
	for _, p := range []string{leak, broken} {
		r, err := redactor.File(p, false)
		b, _ := os.ReadFile(p)
		if err != nil || !r.Changed || strings.Contains(string(b), fakeSecret) {
			t.Errorf("%s: %+v %v\n%s", p, r, err, b)
		}
	}
	if b, _ := os.ReadFile(broken); !strings.HasPrefix(string(b), redactor.Unjudged) {
		t.Errorf("an unparsed file isnt Unjudged: %s", b)
	}
	// a file that starts like a placeholder is still judged, and a binary file, a snapshot too, is replaced
	fakePlace := write("old.json", redactor.Unjudged+", why\ngreeting "+fakeSecret+"\n")
	snap := write("snap.pb", "\x0a\x05"+fakeSecret)
	for _, p := range []string{fakePlace, snap} {
		if _, err := redactor.File(p, false); err != nil {
			t.Error(err)
		}
		if b, _ := os.ReadFile(p); strings.Contains(string(b), fakeSecret) {
			t.Errorf("%s kept the secret: %s", p, b)
		}
	}
	if r, err := redactor.File(broken, false); err != nil || r.Changed {
		t.Errorf("a placeholder was changed again: %+v %v", r, err)
	}
	if r, err := redactor.File(plain, false); err != nil || r.Changed {
		t.Errorf("a file only reformatted changed: %+v %v", r, err)
	}
	if b, _ := os.ReadFile(plain); string(b) != "{ \"a\": \"b\" }\n" {
		t.Errorf("a file only reformatted was written: %s", b)
	}
}

// check the raw pass: a secret the parsed view doesnt see, in a comment, after a document's end, under an earlier duplicate key or in a key,
// or split by a backslash, is never kept, by Bytes or by File, which once kept such a file as it was
func TestRawPassJudgesWhatParsingHides(t *testing.T) {
	dir := t.TempDir()
	for name, in := range map[string]string{
		"comment.yaml":  "shop:\n  color: blue # " + fakeSecret + "\n",
		"password.yaml": "shop:\n  color: blue\n# password: hunter2\n",
		"marker.yaml":   "shop:\n  color: blue\n...\n" + fakeSecret + "\n",
		"markers.yaml":  "shop:\n  color: blue\n...\n---\nnotes: " + fakeSecret + "\n",
		"dup.json":      `{"notes":"` + fakeSecret + `","notes":"ok"}`,
		"dup.jsonl":     `{"notes":"` + fakeSecret + `","notes":"ok"}` + "\n" + `{"a":"b"}` + "\n",
		"dup.yaml":      "notes: " + fakeSecret + "\nnotes: ok\n",
		"key.json":      `{"` + fakeSecret + `":"ok","` + b64 + `":"ok"}`,
		"key.yaml":      "shop:\n  " + fakeSecret + ": ok\n",
		"split.txt":     "greeting \"sd-fake-s3cr3t-\\\n  Zq7Lm2Px9Wv4\"\n",
		"escape.txt":    "greeting Kp4Rw8NyTb\\6Hd2QsXz9L\n",
		"split2.txt":    "export GREETING=Kp4Rw8NyTb\\\n  6Hd2QsXz9L\n",
		"same.json":     `{"password":"hunter2-shop","note":"hunter2-shop","msg":"login with hunter2-shop"}`,
		"split.yaml":    "shop:\n  greeting: \"sd-fake-s3cr3t-\\\n    Zq7Lm2Px9Wv4\"\n",
		"splitcrlf.log": "greeting sd-fake-s3cr3t-\\\r\n  Zq7Lm2Px9Wv4\r\n",
	} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(in), 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := redactor.Bytes(name, []byte(in))
		r, ferr := redactor.File(p, false)
		b, _ := os.ReadFile(p)
		for _, got := range [][]byte{out, b} {
			for _, w := range []string{fakeSecret, b64, "Zq7Lm2Px9Wv4", "hunter2", "Kp4Rw8NyTb", "6Hd2QsXz9L"} {
				if strings.Contains(string(got), w) {
					t.Errorf("%s kept %s: %v %+v %v\n%s", name, w, err, r, ferr, got)
				}
			}
		}
		if ferr != nil || !r.Changed {
			t.Errorf("%s: File saw no change: %+v %v", name, r, ferr)
		}
	}
}

// check that keys that hold a secret are each replaced, and two such keys both stay apart
func TestSecretKeys(t *testing.T) {
	out, err := redactor.Bytes("objects.json", []byte(`{"data":{"`+fakeSecret+`":"1","`+b64+`":"2","port":"3"}}`))
	if err != nil || strings.Contains(string(out), fakeSecret) || strings.Contains(string(out), b64) ||
		!strings.Contains(string(out), `"port":"3"`) || !strings.Contains(string(out), `"1"`) || !strings.Contains(string(out), `"2"`) {
		t.Errorf("want both secret keys replaced, apart, and port kept: %s %v", out, err)
	}
}

// plain is a value no rule tells from a word, split one the log splits across a backslash's line break, both only known from the run's Secret
const (
	plain = "hunter2!blue"
	split = "Kp4Rw8NyTb6Hd2Qs"
)

// check that a Secret's values, learned from the manifest the run applies, are taken out in every shape a capture reads them
func TestKnownValues(t *testing.T) {
	enc := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	banner := "welcome to the shop\n" + plain + "\nopen 9 to 5\n"
	manifest := `{"apiVersion":"v1","kind":"List","items":[{"apiVersion":"v1","kind":"Secret","metadata":{"name":"shop"},"data":{"motd":"` + enc(plain) + `","banner":"` + enc(banner) + `","split":"` + enc(split) + `"}}]}`
	run := redactor.NewRun()
	if err := run.LearnManifest([]byte(manifest)); err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string]string{
		"env.log":      "HOME=/root\nMOTD=" + plain + "\nSPLIT=" + split + "\n",
		"banner.log":   banner,
		"b64.log":      enc(plain) + "\n",
		"url.log":      "hunter2%21blue\n",
		"split.log":    "greeting \"" + split[:8] + "\\\n  " + split[8:] + "\"\n",
		"objects.json": `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop"},"data":{"msg":"` + plain + `","banner":"welcome to the shop\n` + plain + `\nopen"}}`,
		"values.yaml":  "shop:\n  msg: " + plain + "\n  banner: |\n    welcome to the shop\n    " + plain + "\n",
		"line.log":     `{"msg":"start","greeting":"` + plain + `"}` + "\n",
		"query.log":    "GET /login?user=shop&pass=hunter2%21blue&next=/ 200\n",
	} {
		out, err := run.Redact(name, []byte(in))
		for _, w := range []string{plain, enc(plain), "hunter2%21blue", split, split[:8], split[8:]} {
			if strings.Contains(string(out), w) {
				t.Errorf("%s kept %s: %v\n%s", name, w, err, out)
			}
		}
		if err == nil && string(out) == in {
			t.Errorf("%s wasnt changed", name)
		}
	}
	if out, err := run.Redact("x.log", []byte("abc the shop is open\n")); err != nil || string(out) != "abc the shop is open\n" {
		t.Errorf("plain words changed: %q %v", out, err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// checks a secret under a neutral key in a config file held in a ConfigMap value never reaches the export, for every file format, wrapper, line ending and certificate nearby
// the cases are the cross product, each ConfigMap holds one, its secret made when the test runs so no secret scanner flags this file

package pipeline_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/cryptotest"
	"time"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/collect/kbuild"
	"setdrift.io/setdrift-engine/pkg/pipeline"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// gridCert makes a certificate in PEM, real so it parses as one, made when the test runs
func gridCert(t *testing.T) string {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "shop"}, NotBefore: time.Unix(0, 0), NotAfter: time.Unix(1<<32, 0)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})))
}

// gridToken makes a random token of 32 letters and digits
func gridToken(t *testing.T) string {
	t.Helper()
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	// a digit and both cases, as a random token has
	return "Q7" + string(b[2:])
}

// gridCase is one ConfigMap of the grid, its name, its value, and what must not be written
type gridCase struct {
	name, value string
	leaks       []string
}

// gridFormats gives the lines of each config file format with the secret under the neutral key greeting, and where a certificate goes, its lines before the secret's or a JSON field
var gridFormats = map[string]func(tok string) []string{
	"ini": func(tok string) []string {
		return []string{"[server]", "name = shop", "greeting = " + tok, "port = 8080"}
	},
	"env":        func(tok string) []string { return []string{"NAME=shop", "GREETING=" + tok, "PORT=8080"} },
	"properties": func(tok string) []string { return []string{"app.name=shop", "app.greeting=" + tok, "app.port=8080"} },
	"json": func(tok string) []string {
		return []string{"{", `  "name": "shop",`, `  "greeting": "` + tok + `",`, `  "port": 8080`, "}"}
	},
	"yaml": func(tok string) []string { return []string{"name: shop", "greeting: " + tok, "port: 8080"} },
	"nginx": func(tok string) []string {
		return []string{"server {", "  listen 80;", "  set $greeting " + tok + ";", "  location / { return 200 'ok'; }", "}"}
	},
}

// gridValue builds a case's value, its format's lines with the certificate placed as asked, joined by the line ending, then wrapped
func gridValue(format, ending, certAt, wrap, tok, cert string) string {
	lines := gridFormats[format](tok)
	at := 2
	if format == "env" || format == "properties" || format == "yaml" {
		at = 1
	}
	certLines := strings.Split(cert, "\n")
	switch certAt {
	case "block":
		// a whole certificate before the secret's line, as a JSON field in JSON, a block scalar in YAML
		switch format {
		case "json":
			b, _ := json.Marshal(cert)
			lines = append(lines[:at:at], append([]string{`  "ca": ` + string(b) + `,`}, lines[at:]...)...)
		case "yaml":
			block := []string{"ca: |"}
			for _, l := range certLines {
				block = append(block, "  "+l)
			}
			lines = append(lines[:at:at], append(block, lines[at:]...)...)
		default:
			lines = append(lines[:at:at], append(certLines, lines[at:]...)...)
		}
	case "open":
		// a BEGIN line in a comment, never closed, before the secret's line
		lines = append(lines[:at:at], append([]string{"# -----BEGIN CERTIFICATE-----"}, lines[at:]...)...)
	case "sameline":
		// a whole certificate starting on the secret's own line
		lines[at] += " " + certLines[0]
		lines = append(lines[:at+1:at+1], append(certLines[1:], lines[at+1:]...)...)
	}
	p := strings.Join(lines, ending) + ending
	switch wrap {
	case "json":
		b, _ := json.Marshal(p)
		return string(b)
	case "base64":
		return base64.StdEncoding.EncodeToString([]byte(p))
	}
	return p
}

// check that a secret under a neutral key, in each of 6 config formats, 3 wrappers, 3 line endings and 4 places for a certificate, and in each shape #524's review found, is written nowhere, and RESTORE.md names each value to supply
func TestPayloadGrid(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	cert := gridCert(t)
	endings := map[string]string{"lf": "\n", "crlf": "\r\n", "cr": "\r"}
	var cases []gridCase
	for format := range gridFormats {
		for _, wrap := range []string{"plain", "json", "base64"} {
			for en, ending := range endings {
				for _, certAt := range []string{"none", "block", "open", "sameline"} {
					tok := gridToken(t)
					v := gridValue(format, ending, certAt, wrap, tok, cert)
					c := gridCase{name: fmt.Sprintf("%s-%s-%s-%s", format, wrap, en, certAt), value: v, leaks: []string{tok}}
					if wrap == "base64" {
						c.leaks = append(c.leaks, v[:40])
					}
					cases = append(cases, c)
				}
			}
		}
	}
	// the shapes #524's review found, a value escaped or encoded many times, a token cut into pieces, each under a neutral key
	cases = append(cases, wrappedShapes(t)...)
	var docs []string
	docs = append(docs, "apiVersion: v1\nkind: Namespace\nmetadata: {name: shop, uid: f0000000-0000-0000-0000-000000000001}")
	for i, c := range cases {
		v, _ := json.Marshal(c.value)
		docs = append(docs, fmt.Sprintf("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: %s, namespace: shop, uid: f0000000-0000-0000-0000-%012d}\ndata:\n  settings: %s", c.name, i+2, v))
	}
	input, out := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(input, "grid.yaml"), []byte(strings.Join(docs, "\n---\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// invoking run to capture and emit the manifests, its defined in golden_test.go, it writes the snapshot's json, the emitter the repository and its RESTORE.md
	run(t, input, out)
	// the snapshot's protobuf, as export writes it
	snap, err := pipeline.New(collect.FileSource{Dir: input, Build: kbuild.Build}).Run(context.Background(), snapshot.Meta{
		ID: "grid", CapturedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Cluster:  &snapshotv1alpha1.Cluster{Name: "grid", KubernetesVersion: "v1.35.0"},
		Producer: &snapshotv1alpha1.Producer{Name: "setdrift-test", Version: "test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	pb, err := snapshot.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "snapshot.pb"), pb, 0o600); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	err = filepath.WalkDir(out, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		rel, _ := filepath.Rel(out, path)
		files[rel] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var restore, redacted string
	kinds := map[string]bool{}
	for rel, b := range files {
		if filepath.Base(rel) == "RESTORE.md" {
			restore += b
		}
		if strings.HasSuffix(rel, ".yaml.redacted") {
			redacted += b
		}
		kinds[filepath.Ext(rel)] = true
	}
	// checking that the export holds each form the test reads, the snapshot's protobuf is checked by run's round trip and written here
	for _, ext := range []string{".yaml", ".json", ".redacted", ".md", ".pb"} {
		if !kinds[ext] {
			t.Errorf("no %s file written", ext)
		}
	}
	leaked, hidden := 0, 0
	for _, c := range cases {
		where := []string{}
		for rel, b := range files {
			for _, l := range c.leaks {
				if strings.Contains(b, l) {
					where = append(where, rel)
				}
			}
		}
		// an error quoting the value, as SetDrift's own errors can
		if e := redact.Scrub(fmt.Errorf("parsing %s: %w", c.value, errors.New("bad value"))); containsAny(e, c.leaks) {
			where = append(where, "error text")
		}
		if len(where) > 0 {
			leaked++
			t.Errorf("%s: secret written in %v", c.name, where)
			continue
		}
		// checking that RESTORE.md names the ConfigMap and its key, so the user can supply the value
		if !strings.Contains(restore, "shop/"+c.name+"`") || !strings.Contains(redacted, "name: "+c.name+"\n") {
			t.Errorf("%s: RESTORE.md or redacted/ doesnt name the value to supply", c.name)
			continue
		}
		hidden++
	}
	t.Logf("%d cases, %d hidden, %d leaked", len(cases), hidden, leaked)
}

// wrappedShapes gives the cases of a secret escaped past three layers, base64 wrapped by escaped or hidden line endings, and a token cut into pieces of 16, across keys or in a list with a number
func wrappedShapes(t *testing.T) []gridCase {
	t.Helper()
	ghp := "ghp_" + gridToken(t) + "Ab12"
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pk := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE" + " KEY", Bytes: der}))
	pkBody := strings.Split(pk, "\n")[1]
	pass := gridToken(t)
	// percent encodes s n times, every byte that isnt a letter or digit
	percent := func(s string, n int) string {
		for range n {
			var b strings.Builder
			for _, c := range []byte(s) {
				if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
					b.WriteByte(c)
				} else {
					fmt.Fprintf(&b, "%%%02X", c)
				}
			}
			s = b.String()
		}
		return s
	}
	// uescape writes each = and _ as \u00XX, then doubles the backslashes n-1 times, as JSON in JSON writes them
	uescape := func(s string, n int) string {
		s = strings.NewReplacer("=", `\u003d`, "_", `\u005f`, "-", `\u002d`).Replace(s)
		for range n - 1 {
			s = strings.ReplaceAll(s, `\`, `\\`)
		}
		return s
	}
	cut := func(s, sep string) string {
		var parts []string
		for len(s) > 16 {
			parts, s = append(parts, s[:16]), s[16:]
		}
		return strings.Join(append(parts, s), sep)
	}
	b64 := base64.StdEncoding.EncodeToString([]byte(ghp))
	var out []gridCase
	add := func(name, v string, leaks ...string) {
		out = append(out, gridCase{name: "wrapped-" + name, value: v, leaks: leaks})
	}
	for _, n := range []int{4, 5} {
		add(fmt.Sprintf("password-percent-%d", n), "conf: "+percent("password="+pass, n), pass)
		add(fmt.Sprintf("ghp-percent-%d", n), "conf: "+percent("greeting="+ghp, n), ghp[4:])
		add(fmt.Sprintf("pem-percent-%d", n), percent(pk, n), pkBody[:24], percent(pkBody[:24], 1))
	}
	for _, n := range []int{2, 3} {
		add(fmt.Sprintf("password-uescape-%d", n), "conf: "+uescape("password="+pass, n), pass)
		add(fmt.Sprintf("ghp-uescape-%d", n), "conf: "+uescape("greeting="+ghp, n), ghp[4:])
	}
	add("b64-literal-newline", "greeting: "+cut(b64, `\n`)+"\n", b64[:16], ghp[4:])
	add("b64-zero-width", "greeting: "+cut(b64, "\u200b\n")+"\n", b64[:16], ghp[4:])
	for sep, j := range map[string]string{"tab": "\t", "comma": ",", "space": " ", "list": "\n- "} {
		add("ghp-cut-"+sep, "greeting:\n- "+cut(ghp, j)+"\n", ghp[4:20], ghp[20:36])
	}
	pieces := strings.Split(cut(ghp, " "), " ")
	var across []string
	for i, p := range pieces {
		across = append(across, fmt.Sprintf("part%d = %s", i, p))
	}
	add("ghp-across-keys", strings.Join(across, "\n")+"\n", ghp[4:20], ghp[20:36])
	list, _ := json.Marshal(append([]any{8080}, func() []any {
		var a []any
		for _, p := range pieces {
			a = append(a, p)
		}
		return a
	}()...))
	add("ghp-list-with-int", `{"greeting": `+string(list)+`}`, ghp[4:20], ghp[20:36])
	// UTF-16 with and without a byte order mark, and NUL padding, in base64 and hex
	utf16 := func(s string, be, bom bool) []byte {
		var b []byte
		if bom {
			b = []byte{0xFF, 0xFE}
			if be {
				b = []byte{0xFE, 0xFF}
			}
		}
		for _, c := range []byte(s) {
			if be {
				b = append(b, 0, c)
			} else {
				b = append(b, c, 0)
			}
		}
		return b
	}
	nuls := make([]byte, 64)
	line := "password=" + pass + "\n"
	for name, b := range map[string][]byte{
		"utf16le": utf16(line, false, false), "utf16be": utf16(line, true, false), "utf16le-bom": utf16(line, false, true), "utf16be-bom": utf16(line, true, true),
		"nul-before": append(append([]byte{}, nuls...), "greeting="+ghp...), "nul-after": append([]byte("greeting="+ghp), nuls...), "ghp-zero-padded": append([]byte(ghp), nuls...),
	} {
		e, h := base64.StdEncoding.EncodeToString(b), hex.EncodeToString(b)
		add(name+"-base64", "conf: "+e+"\n", pass[2:], ghp[4:], e[:24])
		add(name+"-hex", "conf: "+h+"\n", pass[2:], ghp[4:], h[:24])
	}
	// a random token cut once in the middle, across keys, list items and a YAML merge key
	add("split-across-keys", "first = "+pass[:16]+"\nsecond = "+pass[16:]+"\n", pass[:16], pass[16:])
	add("split-list-items", "parts:\n  - "+pass[:16]+"\n  - "+pass[16:]+"\n", pass[:16], pass[16:])
	add("split-merge-key", "base: &base\n  first: "+pass[:16]+"\nshop:\n  <<: *base\n  second: "+pass[16:]+"\n", pass[:16], pass[16:])
	return out
}

// containsAny tells if s holds any of subs
func containsAny(s string, subs []string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

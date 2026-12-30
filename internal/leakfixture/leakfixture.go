// Package leakfixture builds the objects the second security gap hunt found leaking a secret value, for the tests of every path that must drop it
// the CLI export, the agent's pipeline and the gatekeeper each test against the same objects, so a fix in one is checked in all
// every value is fake and made when the tests run, so no file holds one and secret scanners dont flag this package
package leakfixture

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"regexp"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// Case is one object that held a secret value, the gap hunt row it comes from and the values that must not survive
type Case struct {
	// Row is the gap hunt's row, like SEC-1
	Row string
	// Name says what the case is, for a test's output
	Name string
	// Object is the object as decoded JSON
	Object map[string]any
	// Values are the secret values in it
	Values []string
}

// fixture makes the values, random but the same each run
type fixture struct{ r *rand.Rand }

// pick gives back n characters of the alphabet
func (f *fixture) pick(alphabet string, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = alphabet[f.r.IntN(len(alphabet))]
	}
	return string(b)
}

const (
	mixed = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	lower = "abcdefghijklmnopqrstuvwxyz0123456789"
	url64 = mixed + "-_"
)

// value gives back a password-like value, Zq then a tag then random letters and digits, with an upper-case letter, a lower-case one and a digit
func (f *fixture) value(tag string) string { return "Zq" + tag + "x9K" + f.pick(mixed, 16) }

// GzipBase64 gives back s gzipped then in base64, as wrangler writes its applied annotation
func GzipBase64(s string) string {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

// mustJSON gives back v as JSON text
func mustJSON(v any) string {
	b, err := json.Marshal(v)
	// checking if it didnt marshal, a fixture is maps and strings, so only a bug in this package gets here
	if err != nil {
		panic("leakfixture: a fixture isn't JSON")
	}
	return string(b)
}

// meta gives back metadata for a name in namespace shop, with annotations when theres any
func meta(name string, ann map[string]any) map[string]any {
	m := map[string]any{"name": name, "namespace": "shop"}
	if len(ann) > 0 {
		m["annotations"] = ann
	}
	return m
}

// deployment gives back a Deployment named name with one container, its env and annotations
func deployment(name string, env []any, ann map[string]any) map[string]any {
	c := map[string]any{"name": "web", "image": "ghcr.io/acme/shop:1.4.2"}
	if env != nil {
		c["env"] = env
	}
	return map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": meta(name, ann),
		"spec": map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": name}},
			"template": map[string]any{"metadata": map[string]any{"labels": map[string]any{"app": name}},
				"spec": map[string]any{"containers": []any{c}}}}}
}

// envVar gives back an env var
func envVar(name, value string) map[string]any { return map[string]any{"name": name, "value": value} }

// Cases gives back every case, the same each run
func Cases() []Case {
	f := &fixture{r: rand.New(rand.NewPCG(29, 12))}
	var out []Case
	add := func(row, name string, obj map[string]any, values ...string) {
		out = append(out, Case{Row: row, Name: name, Object: obj, Values: values})
	}

	// SEC-1, wrangler's objectset.rio.cattle.io/applied, base64 of gzip of the object it applied
	v1, v2 := f.value("A1"), f.value("A2")
	secretCopy := mustJSON(map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": meta("db", nil), "stringData": map[string]any{"password": v1}})
	add("SEC-1", "wrangler copy on a Secret", map[string]any{"apiVersion": "v1", "kind": "Secret", "type": "Opaque",
		"metadata": meta("db", map[string]any{"objectset.rio.cattle.io/applied": GzipBase64(secretCopy)}),
		"data":     map[string]any{"password": base64.StdEncoding.EncodeToString([]byte(v2))}}, v1, v2)
	v3 := f.value("A3")
	full := deployment("api", []any{envVar("DB_PASSWORD", v3)}, nil)
	add("SEC-1", "wrangler copy of a Deployment", deployment("api", nil, map[string]any{"objectset.rio.cattle.io/applied": GzipBase64(mustJSON(full))}), v3)
	v4 := f.value("A4")
	add("SEC-1", "wrangler copy of part of a Deployment", deployment("w", nil,
		map[string]any{"objectset.rio.cattle.io/applied": GzipBase64(mustJSON(map[string]any{"env": []any{envVar("DB_PASSWORD", v4)}}))}), v4)
	v5 := f.value("A5")
	add("SEC-1", "a Secret copy in a ConfigMap annotation", map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": meta("settings", map[string]any{"objectset.rio.cattle.io/applied": GzipBase64(mustJSON(map[string]any{
			"apiVersion": "v1", "kind": "Secret", "metadata": meta("db", nil), "data": map[string]any{"password": base64.StdEncoding.EncodeToString([]byte(v5))}}))}),
		"data": map[string]any{"mode": "debug"}}, v5)

	// SEC-2, kapp's kapp.k14s.io/original, plain JSON of the manifest it applied
	v6, v7, v8 := f.value("B1"), f.value("B2"), f.value("B3")
	add("SEC-2", "kapp copy of a Deployment", deployment("kapp-full", nil,
		map[string]any{"kapp.k14s.io/original": mustJSON(deployment("kapp-full", []any{envVar("DB_PASSWORD", v6)}, nil))}), v6)
	add("SEC-2", "kapp copy of part of a Deployment", deployment("kapp-part", nil,
		map[string]any{"kapp.k14s.io/original": mustJSON(map[string]any{"spec": map[string]any{"env": []any{envVar("DB_PASSWORD", v7)}}})}), v7)
	add("SEC-2", "kapp copy on a Secret", map[string]any{"apiVersion": "v1", "kind": "Secret", "type": "Opaque",
		"metadata": meta("kapp-db", map[string]any{"kapp.k14s.io/original": mustJSON(map[string]any{"apiVersion": "v1", "kind": "Secret",
			"metadata": meta("kapp-db", nil), "stringData": map[string]any{"password": v8}})}),
		"stringData": map[string]any{"password": v8}}, v8)

	// SEC-3, webhook URLs that hold their token in the path
	discord, telegram, mattermost := f.pick(url64, 68), "AA"+f.pick(url64, 33), f.pick(lower, 26)
	discord2, discord3, generic := f.pick(url64, 68), f.pick(url64, 68), f.pick(mixed, 32)
	add("SEC-3", "webhook URLs in a custom resource", map[string]any{"apiVersion": "monitoring.acme.io/v1", "kind": "Notifier", "metadata": meta("n", nil),
		"spec": map[string]any{"targets": []any{
			map[string]any{"name": "discord", "url": "https://discord.com/api/webhooks/123456789012345678/" + discord},
			map[string]any{"name": "telegram", "url": "https://api.telegram.org/bot123456789:" + telegram + "/sendMessage"},
			map[string]any{"name": "mattermost", "url": "https://chat.acme.io/hooks/" + mattermost},
			map[string]any{"name": "share", "url": "https://files.acme.io/share/" + generic + "/download"},
		}}}, discord, telegram, mattermost, generic)
	add("SEC-3", "a Discord webhook in an AlertmanagerConfig", map[string]any{"apiVersion": "monitoring.coreos.com/v1alpha1", "kind": "AlertmanagerConfig",
		"metadata": meta("am", nil), "spec": map[string]any{"receivers": []any{map[string]any{"name": "r",
			"webhookConfigs": []any{map[string]any{"url": "https://discord.com/api/webhooks/123456789012345678/" + discord2}}}}}}, discord2)
	add("SEC-3", "a Discord webhook in an env var named for Slack", map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": meta("p", nil),
		"spec": map[string]any{"containers": []any{map[string]any{"name": "c", "image": "busybox",
			"env": []any{envVar("NOTIFY_URL", "https://discordapp.com/api/webhooks/123456789012345678/"+discord3)}}}}}, discord3)

	// SEC-4, key-like names in a .env file in a ConfigMap
	e1, e2, e3, e4 := f.value("E1"), f.value("E2"), f.value("E3"), f.value("E4")
	add("SEC-4", "vendor keys in a .env file", map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta("envs", nil),
		"data": map[string]any{"app.env": "STRIPE_KEY=" + e1 + "\nOPENAI_KEY=" + e2 + "\nSENDGRID_KEY=" + e3 + "\nHMAC=" + e4 + "\nLOG_LEVEL=debug\n"}}, e1, e2, e3, e4)

	// SEC-5, a MySQL client's -p<password> in a lifecycle command
	m1 := f.value("M1")
	add("SEC-5", "mysql -p in a postStart command", map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": meta("mysql", nil),
		"spec": map[string]any{"containers": []any{map[string]any{"name": "c", "image": "mysql:8",
			"lifecycle": map[string]any{"postStart": map[string]any{"exec": map[string]any{"command": []any{"sh", "-c", "mysql -uroot -p" + m1 + " shop < /init.sql"}}}}}}}}, m1)

	// SEC-6, the External Secrets fake provider's values
	// shorter than a value judged by how random it looks, as the gap hunt's was
	s1, s2 := "Zq"+f.pick(mixed, 15), "Zq"+f.pick(mixed, 15)
	add("SEC-6", "a fake SecretStore's values", map[string]any{"apiVersion": "external-secrets.io/v1", "kind": "SecretStore", "metadata": meta("vault", nil),
		"spec": map[string]any{"provider": map[string]any{"fake": map[string]any{"data": []any{
			map[string]any{"key": "db", "value": s1},
			map[string]any{"key": "app", "valueMap": map[string]any{"token": s2}},
		}}}}}, s1, s2)

	// SEC-7, a Secret key that is itself a value
	k1 := f.value("K1")
	add("SEC-7", "a Secret key that is a value", map[string]any{"apiVersion": "v1", "kind": "Secret", "type": "Opaque", "metadata": meta("keyleak", nil),
		"data": map[string]any{k1: "eA=="}}, k1)

	// more than one layer, base64 of gzip of base64 of gzip of JSON, under a name that says nothing
	l1 := f.value("L1")
	add("layers", "a value under four layers", map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": meta("layers", map[string]any{"acme.io/state": GzipBase64(GzipBase64(mustJSON(map[string]any{"db": map[string]any{"password": l1}})))}),
		"data":     map[string]any{"mode": "debug"}}, l1)

	// the third review, a copy of a Secret in forms the first fix didnt read: no apiVersion or no kind, YAML, other encodings and wrappers
	// each is in a ConfigMap annotation under a name that says nothing, or in a ConfigMap key named for no file type, and the copy holds its value under a key that says nothing either
	copyOf := func(tag string, shape func(v string) map[string]any) (string, string) {
		v := f.value(tag)
		return mustJSON(shape(v)), v
	}
	secretWith := func(v string) map[string]any {
		return map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": meta("db", nil), "stringData": map[string]any{"mode": v}}
	}
	annotated := func(name, value string) map[string]any {
		return map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta(name, map[string]any{"acme.io/state": value}),
			"data": map[string]any{"mode": "debug"}}
	}
	c1, r1 := copyOf("R1", func(v string) map[string]any {
		return map[string]any{"metadata": meta("db", nil), "type": "Opaque", "data": map[string]any{"mode": base64.StdEncoding.EncodeToString([]byte(v))}}
	})
	add("REV-M1", "a Secret copy with no kind", annotated("nokind", GzipBase64(c1)), r1)
	c2, r2 := copyOf("R2", func(v string) map[string]any {
		return map[string]any{"kind": "Secret", "metadata": meta("db", nil), "stringData": map[string]any{"mode": v}}
	})
	add("REV-M1", "a Secret copy with no apiVersion", annotated("noversion", GzipBase64(c2)), r2)
	r3, r4, r5 := f.value("R3"), f.value("R4"), f.value("R5")
	yamlCopy := func(v string) string {
		return "apiVersion: v1\nkind: Secret\nmetadata:\n  name: db\nstringData:\n  mode: " + v + "\n"
	}
	add("REV-M2", "a plain YAML Secret copy", annotated("yaml", yamlCopy(r3)), r3)
	add("REV-M2", "a YAML Secret copy, gzipped", annotated("yamlgz", GzipBase64(yamlCopy(r4))), r4)
	add("REV-M2", "a YAML Secret copy in a JSON string", annotated("yamljson", mustJSON([]any{yamlCopy(r5)})), r5)
	c6, r6 := copyOf("R6", secretWith)
	add("REV-L", "a Secret copy in spaced base64", annotated("spaced", spaced(GzipBase64(c6))), r6)
	c7, r7 := copyOf("R7", secretWith)
	add("REV-L", "a Secret copy in zlib", annotated("zlib", base64.StdEncoding.EncodeToString(Zlib(c7))), r7)
	c8, r8 := copyOf("R8", secretWith)
	add("REV-L", "a Secret copy in zstd", annotated("zstd", base64.StdEncoding.EncodeToString(Zstd(c8))), r8)
	c9, r9 := copyOf("R9", secretWith)
	add("REV-L", "a Secret copy in raw deflate", annotated("deflate", base64.StdEncoding.EncodeToString(Deflate(c9))), r9)
	c10, r10 := copyOf("RA", secretWith)
	add("REV-L", "a list of Secret copies", annotated("list", mustJSON([]any{GzipBase64(c10)})), r10)
	c11, r11 := copyOf("RB", func(v string) map[string]any {
		return map[string]any{"apiVersion": "v1", "kind": "List", "items": []any{secretWith(v)}}
	})
	add("REV-L", "a List holding a Secret", annotated("kindlist", GzipBase64(c11)), r11)
	c12, r12 := copyOf("RC", secretWith)
	add("REV-L", "a Secret copy in JSON text twice", annotated("twice", mustJSON(mustJSON(c12))), r12)
	c13, r13 := copyOf("RD", secretWith)
	add("REV-L", "a Secret copy in hex", annotated("hex", hex.EncodeToString([]byte(c13))), r13)
	c14, r14 := copyOf("RE", secretWith)
	r15 := f.value("RF")
	add("REV-L", "a Secret manifest in ConfigMap keys named for no file type", map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": meta("bundle", nil), "data": map[string]any{"applied": c14, "bundle": yamlCopy(r15)}}, r14, r15)
	return out
}

// spaced gives back s with a space or a tab every 16 characters, base64 a person or tool spaced out
func spaced(s string) string {
	var b strings.Builder
	for i, c := range s {
		if i > 0 && i%16 == 0 {
			b.WriteString([]string{" ", "\t"}[i/16%2])
		}
		b.WriteRune(c)
	}
	return b.String()
}

// Zlib gives back s compressed with zlib
func Zlib(s string) []byte {
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.Bytes()
}

// Deflate gives back s compressed with raw deflate, no header
func Deflate(s string) []byte {
	var b bytes.Buffer
	w, _ := flate.NewWriter(&b, flate.DefaultCompression)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.Bytes()
}

// Zstd gives back s compressed with zstd
func Zstd(s string) []byte {
	w, _ := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	defer w.Close()
	return w.EncodeAll([]byte(s), nil)
}

// YAML gives back a case's object as a manifest file, JSON being YAML
func (c Case) YAML() []byte { return []byte(mustJSON(c.Object) + "\n") }

// encodedRun matches a run that could be base64, standard or URL-safe
var encodedRun = regexp.MustCompile(`[A-Za-z0-9+/_-]{16,}={0,2}`)

// maxDepth is how many layers of base64, gzipped or not, Holds looks under
const maxDepth = 6

// Holds takes text and values and gives back the values found in it, as they are or under up to maxDepth layers of base64, each gzipped or not
func Holds(text string, values []string) []string {
	var found []string
	for _, v := range values {
		if holds(text, v, maxDepth) {
			found = append(found, v)
		}
	}
	return found
}

// holds tells if text holds v, as it is or decoded
func holds(text, v string, depth int) bool {
	if strings.Contains(text, v) {
		return true
	}
	if depth == 0 {
		return false
	}
	// checking if its JSON, if so each string in it is looked at on its own, invoking jsonStrings, its defined below
	if t := strings.TrimSpace(text); len(t) > 1 && (t[0] == '{' || t[0] == '[') {
		var doc any
		if json.Unmarshal([]byte(t), &doc) == nil {
			for _, e := range jsonStrings(doc) {
				if holds(e, v, depth) {
					return true
				}
			}
		}
	}
	// checking if its hex or spaced base64 whole, if so its decoded and looked at again, invoking unspaced, its defined below
	if w := unspaced(text); w != text || hexText.MatchString(w) {
		if b, err := hex.DecodeString(w); err == nil && holds(inflated(b), v, depth-1) {
			return true
		}
		if w != text && holds(w, v, depth) {
			return true
		}
	}
	// going through each run that could be base64, decoding it and looking again
	for _, run := range encodedRun.FindAllString(text, -1) {
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
			b, err := enc.DecodeString(run)
			if err != nil {
				b, err = enc.DecodeString(strings.TrimRight(run, "="))
			}
			if err != nil {
				continue
			}
			// invoking inflated to inflate it when its compressed, its defined below
			if holds(inflated(b), v, depth-1) {
				return true
			}
			break
		}
	}
	return false
}

// jsonStrings gives back every string in decoded JSON, keys too
func jsonStrings(v any) []string {
	var out []string
	switch n := v.(type) {
	case string:
		out = append(out, n)
	case map[string]any:
		for k, e := range n {
			out = append(out, k)
			out = append(out, jsonStrings(e)...)
		}
	case []any:
		for _, e := range n {
			out = append(out, jsonStrings(e)...)
		}
	}
	return out
}

// hexText matches text thats all hex, an even number of digits
var hexText = regexp.MustCompile(`^(?:[0-9a-fA-F]{2}){8,}$`)

// unspaced gives back text without its spaces, tabs and line breaks when its a spaced-out run, otherwise text as it is
func unspaced(text string) string {
	w := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, text)
	if w != text && encodedRun.FindString(w) == w {
		return w
	}
	return text
}

// inflated gives back b inflated when its gzip, zlib, zstd or raw deflate, otherwise as it is, up to 8 MiB
func inflated(b []byte) string {
	var r io.Reader
	switch {
	case len(b) > 2 && b[0] == 0x1f && b[1] == 0x8b:
		g, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return string(b)
		}
		r = g
	case len(b) > 4 && b[0] == 0x28 && b[1] == 0xb5 && b[2] == 0x2f && b[3] == 0xfd:
		z, err := zstd.NewReader(bytes.NewReader(b))
		if err != nil {
			return string(b)
		}
		defer z.Close()
		r = z
	case len(b) > 2 && b[0]&0x0f == 8 && (uint16(b[0])<<8|uint16(b[1]))%31 == 0:
		z, err := zlib.NewReader(bytes.NewReader(b))
		if err != nil {
			return string(b)
		}
		r = z
	default:
		r = flate.NewReader(bytes.NewReader(b))
		if g, err := io.ReadAll(io.LimitReader(r, 8<<20)); err == nil && len(g) > 0 {
			return string(g)
		}
		return string(b)
	}
	if g, err := io.ReadAll(io.LimitReader(r, 8<<20)); err == nil || len(g) > 0 {
		return string(g)
	}
	return string(b)
}

// String names a case for a test's output, never a value
func (c Case) String() string { return fmt.Sprintf("%s %s", c.Row, c.Name) }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
